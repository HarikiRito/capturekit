// Package mcp serves the capture commands to coding agents over the Model Context Protocol.
package mcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Tool is another package's Run function; mcp never imports those packages.
type Tool func(args []string, stdout, stderr io.Writer) int

// Replay runs a loaded recipe until it ends or ctx is cancelled. The result is encoded as JSON for the agent.
type Replay func(ctx context.Context, out, only string, progress func(string)) (any, error)

// Config is what the server offers.
type Config struct {
	Sim, Browser, Annotate Tool
	LoadRecipe             func(path string) (Replay, error)
	Guides                 map[string]string // topic to text
}

// drainTime is how long commands still running when the agent disconnects may take to answer.
const drainTime = 5 * time.Second

type server struct {
	cfg    Config
	device chan struct{} // holds one token while a sim command or a replay uses the device

	ctx  context.Context // ends every replay
	mu   sync.Mutex
	runs []*replay
}

type argsIn struct {
	Args []string `json:"args" jsonschema:"command line arguments, one per item, without the leading 'capture <tool>'"`
}

type guideIn struct {
	Topic string `json:"topic" jsonschema:"overview, setup, sim, browser, annotate or run"`
}

const about = `Capture and annotate screenshots of mobile apps and web pages, by hand or by replaying a recipe.
Call guide with topic "overview" first, then with the tool's name before using that tool.
The guides describe a command line: "capture sim tap 10 20" is the sim tool with args ["tap","10","20"].`

// Serve answers MCP requests from in on out until the agent disconnects or ctx ends. Replays are stopped before it returns.
func Serve(ctx context.Context, in io.ReadCloser, out io.WriteCloser, cfg Config) error {
	gone, disconnect := context.WithCancel(ctx)
	defer disconnect()
	s := newServer(gone, cfg)
	// Buffered: Serve does not wait forever for a command that hangs after the agent has left.
	ended := make(chan error, 1)
	go func() {
		ended <- s.build().Run(ctx, &sdk.IOTransport{Reader: &notifyEOF{in, disconnect}, Writer: out})
	}()
	var err error
	select {
	case err = <-ended:
	case <-gone.Done():
		select {
		case err = <-ended:
		case <-time.After(drainTime):
		}
	}
	disconnect()
	s.wait()
	if ctx.Err() != nil || errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// notifyEOF reports the end of the input at once, even while commands are still running.
type notifyEOF struct {
	io.ReadCloser
	ended func()
}

func (r *notifyEOF) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if err != nil {
		r.ended()
	}
	return n, err
}

func newServer(ctx context.Context, cfg Config) *server {
	return &server{cfg: cfg, device: make(chan struct{}, 1), ctx: ctx}
}

func (s *server) build() *sdk.Server {
	srv := sdk.NewServer(&sdk.Implementation{Name: "capturekit", Version: version()}, &sdk.ServerOptions{Instructions: about})
	readOnly := &sdk.ToolAnnotations{ReadOnlyHint: true}
	sdk.AddTool(srv, &sdk.Tool{Name: "guide", Annotations: readOnly,
		Description: "Instructions for the other tools. Topics: overview (start here), setup (missing dependencies), sim, browser, annotate, run (recipes)."}, s.guide)
	sdk.AddTool(srv, &sdk.Tool{Name: "sim",
		Description: `Drive an iOS simulator or Android emulator/device: boot, install, launch, ui, tap, type, swipe, screenshot. ` +
			`Example args: ["--platform","ios","screenshot","/abs/home.png"]. Screenshots are returned as images. Read guide "sim" first.`}, s.sim)
	sdk.AddTool(srv, &sdk.Tool{Name: "browser",
		Description: `Drive a web page through agent-browser: open, snapshot, click, fill, screenshot. ` +
			`Example args: ["open","https://example.com"]. Screenshots are returned as images. Read guide "browser" first.`}, s.browser)
	sdk.AddTool(srv, &sdk.Tool{Name: "annotate",
		Description: `Draw boxes and labels on screenshots; returns the annotated images. ` +
			`Example args: ["--in","a.png","--box","10,20,300,80","--label","Tap Sign in","--out","b.png"]. ` +
			`Boxes are in pixels of the full-size file. Read guide "annotate" first.`}, s.annotate)
	sdk.AddTool(srv, &sdk.Tool{Name: "run_start",
		Description: `Start replaying a recipe (every step of an article, driven and annotated) and return a run id at once; follow it with run_status. ` +
			`SECURITY: a recipe can run any command on this machine, so allowing this call allows everything in that recipe. Read guide "run" for the format.`}, s.runStart)
	sdk.AddTool(srv, &sdk.Tool{Name: "run_status", Annotations: readOnly,
		Description: "Progress of a replay and, once it has ended, its result. Can wait for the end and return step images."}, s.runStatus)
	sdk.AddTool(srv, &sdk.Tool{Name: "run_stop", Description: "Stop a replay and the services it started."}, s.runStop)
	return srv
}

func (s *server) guide(_ context.Context, _ *sdk.CallToolRequest, in guideIn) (*sdk.CallToolResult, any, error) {
	g, ok := s.cfg.Guides[in.Topic]
	if !ok {
		return nil, nil, fmt.Errorf("unknown topic %q (overview|setup|sim|browser|annotate|run)", in.Topic)
	}
	return text(g), nil, nil
}

func (s *server) sim(ctx context.Context, _ *sdk.CallToolRequest, in argsIn) (*sdk.CallToolResult, any, error) {
	if id := s.active(); id != "" {
		return nil, nil, fmt.Errorf("%s is using the device; wait for it with run_status or end it with run_stop", id)
	}
	select {
	case s.device <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	defer func() { <-s.device }()
	return call(s.cfg.Sim, in.Args, slices.Contains(in.Args, "screenshot")), nil, nil
}

func (s *server) browser(_ context.Context, _ *sdk.CallToolRequest, in argsIn) (*sdk.CallToolResult, any, error) {
	return call(s.cfg.Browser, in.Args, slices.Contains(in.Args, "screenshot")), nil, nil
}

func (s *server) annotate(_ context.Context, _ *sdk.CallToolRequest, in argsIn) (*sdk.CallToolResult, any, error) {
	return call(s.cfg.Annotate, in.Args, true), nil, nil
}

// call runs a command and returns its output, plus the images it says it wrote.
func call(t Tool, args []string, images bool) *sdk.CallToolResult {
	var out, errb bytes.Buffer
	code := t(args, &out, &errb)
	msg := strings.TrimSpace(out.String() + "\n" + errb.String())
	if code != 0 {
		msg = strings.TrimSpace(fmt.Sprintf("%s\nexit code %d", msg, code))
	} else if msg == "" {
		msg = "ok"
	}
	res := text(msg)
	res.IsError = code != 0
	if images {
		for _, p := range written(out.String()) {
			res.Content = append(res.Content, imageContent(p)...)
		}
	}
	return res
}

func text(s string) *sdk.CallToolResult {
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: s}}}
}

func version() string {
	if bi, ok := debug.ReadBuildInfo(); ok {
		return bi.Main.Version
	}
	return ""
}
