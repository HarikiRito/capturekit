package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func savePNG(t *testing.T, path string, w, h int) {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// echo prints its arguments; "fail" makes it exit 1.
func echo(args []string, stdout, stderr io.Writer) int {
	if args[0] == "fail" {
		fmt.Fprintln(stderr, "no such button")
		return 1
	}
	fmt.Fprintln(stdout, strings.Join(args[1:], " "))
	return 0
}

// waiting is a recipe that runs until it is cancelled, then takes a moment to clean up.
func waiting(stopped *bool) func(string) (Replay, error) {
	return func(path string) (Replay, error) {
		if path != "ok.json" {
			return nil, errors.New("bad recipe")
		}
		return func(ctx context.Context, _, _ string, progress func(string)) (any, error) {
			progress("ok 01-login")
			<-ctx.Done()
			time.Sleep(20 * time.Millisecond)
			*stopped = true
			return nil, ctx.Err()
		}, nil
	}
}

func connect(t *testing.T, cfg Config) func(tool string, args any) (string, []*sdk.ImageContent, bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	s := newServer(ctx, cfg)
	ct, st := sdk.NewInMemoryTransports()
	if _, err := s.build().Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	c, err := sdk.NewClient(&sdk.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); s.wait(); _ = c.Close() })
	return func(tool string, args any) (string, []*sdk.ImageContent, bool) {
		t.Helper()
		res, err := c.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		var txt []string
		var imgs []*sdk.ImageContent
		for _, c := range res.Content {
			switch c := c.(type) {
			case *sdk.TextContent:
				txt = append(txt, c.Text)
			case *sdk.ImageContent:
				imgs = append(imgs, c)
			}
		}
		return strings.Join(txt, "\n"), imgs, res.IsError
	}
}

type m = map[string]any

func TestCommands(t *testing.T) {
	shot := filepath.Join(t.TempDir(), "a b.png")
	savePNG(t, shot, 1320, 2868)
	js, _ := json.Marshal(m{"success": true, "data": m{"path": shot}})
	do := connect(t, Config{Sim: echo, Browser: echo, Annotate: echo, Guides: map[string]string{"overview": "start here"}})
	for _, tc := range []struct {
		tool   string
		args   m
		want   string
		images int
		failed bool
	}{
		{"guide", m{"topic": "overview"}, "start here", 0, false},
		{"guide", m{"topic": "x"}, "unknown topic", 0, true},
		{"sim", m{"args": []string{"tap", "tapped"}}, "tapped", 0, false},
		{"sim", m{"args": []string{"tap"}}, "ok", 0, false},
		{"sim", m{"args": []string{"fail"}}, "no such button\nexit code 1", 0, true},
		{"sim", m{"args": []string{"screenshot", "saved " + shot}}, "multiply coordinates read from it by 1.913", 1, false},
		{"sim", m{"args": []string{"ui", "saved " + shot}}, "saved", 0, false},
		{"browser", m{"args": []string{"screenshot", string(js)}}, "1320x2868", 1, false},
		{"annotate", m{"args": []string{"x", "ok " + shot + "\nok " + shot}}, shot, 2, false},
		{"annotate", m{"args": []string{"check", "ok ffmpeg /bin/ffmpeg"}}, "ffmpeg", 0, false},
		{"annotate", m{"args": []string{"x", "ok /nope.png"}}, "cannot show /nope.png", 0, false},
		{"run_status", m{"id": "run-9"}, "unknown run", 0, true},
	} {
		got, imgs, failed := do(tc.tool, tc.args)
		if !strings.Contains(got, tc.want) || len(imgs) != tc.images || failed != tc.failed {
			t.Errorf("%s %v: %q, %d images, failed %v", tc.tool, tc.args, got, len(imgs), failed)
		}
		for _, i := range imgs {
			c, err := jpeg.DecodeConfig(bytes.NewReader(i.Data))
			if err != nil || c.Width != 690 || c.Height != 1500 {
				t.Errorf("%s: %dx%d %v", tc.tool, c.Width, c.Height, err)
			}
		}
	}
}

func TestReplay(t *testing.T) {
	var stopped bool
	out := t.TempDir()
	savePNG(t, filepath.Join(out, "01-login.png"), 40, 20)
	do := connect(t, Config{Sim: echo, LoadRecipe: waiting(&stopped)})
	if got, _, failed := do("run_start", m{"recipe": "bad.json", "out": out}); !failed || !strings.Contains(got, "bad recipe") {
		t.Errorf("bad recipe: %q", got)
	}
	if got, _, failed := do("run_start", m{"recipe": "ok.json", "out": out}); failed || !strings.Contains(got, "run-1") {
		t.Fatalf("start: %q", got)
	}
	if got, _, failed := do("sim", m{"args": []string{"tap"}}); !failed || !strings.Contains(got, "run-1 is using the device") {
		t.Errorf("sim during a replay: %q", got)
	}
	if got, _, failed := do("run_start", m{"recipe": "ok.json", "out": out}); !failed || !strings.Contains(got, "in use") {
		t.Errorf("second start: %q", got)
	}
	got, imgs, failed := do("run_status", m{"id": "run-1", "wait_seconds": 1, "images": []string{"01-login"}})
	if failed || !strings.Contains(got, "running\nok 01-login") || len(imgs) != 1 {
		t.Errorf("status: %q, %d images", got, len(imgs))
	}
	if got, _, failed := do("run_stop", m{"id": "run-1"}); failed || !strings.Contains(got, "canceled") || !stopped {
		t.Errorf("stop: %q, stopped %v", got, stopped)
	}
	if got, _, failed := do("sim", m{"args": []string{"tap"}}); failed {
		t.Errorf("sim after the replay: %q", got)
	}
}

func TestReplayResult(t *testing.T) {
	do := connect(t, Config{LoadRecipe: func(string) (Replay, error) {
		return func(_ context.Context, out, only string, _ func(string)) (any, error) {
			if only != "" {
				return m{"ok": false}, errors.New("step 02 broke")
			}
			return m{"ok": true, "out": out}, nil
		}, nil
	}})
	do("run_start", m{"recipe": "r", "out": "rel"})
	abs, _ := filepath.Abs("rel")
	if got, _, failed := do("run_status", m{"id": "run-1", "wait_seconds": 5}); failed || !strings.Contains(got, "run-1: done, all steps ok") || !strings.Contains(got, `"out": "`+abs) {
		t.Errorf("done: %q", got)
	}
	do("run_start", m{"recipe": "r", "out": "rel", "only": "02"})
	if got, _, failed := do("run_status", m{"id": "run-2", "wait_seconds": 5}); !failed || !strings.Contains(got, "failed: step 02 broke") {
		t.Errorf("failed: %q", got)
	}
}

// TestServe talks raw JSON lines as an older client does: only protocol messages come out, and leaving stops the replay.
func TestServe(t *testing.T) {
	var stopped bool
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	served := make(chan error, 1)
	go func() {
		served <- Serve(t.Context(), inR, outW, Config{LoadRecipe: waiting(&stopped)})
		_ = outW.Close()
	}()
	answers := bufio.NewScanner(outR)
	send := func(msg string) { _, _ = io.WriteString(inW, msg+"\n") }
	recv := func(want string) {
		t.Helper()
		if !answers.Scan() || !json.Valid(answers.Bytes()) || !strings.Contains(answers.Text(), want) {
			t.Fatalf("got %q, want %s", answers.Text(), want)
		}
	}
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	recv(`"protocolVersion":"2025-06-18"`)
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"run_start","arguments":{"recipe":"ok.json","out":"x"}}}`)
	recv("run-1")
	_ = inW.Close()
	for answers.Scan() {
		t.Errorf("unexpected output %q", answers.Text())
	}
	if err := <-served; err != nil || !stopped {
		t.Fatalf("err %v, stopped %v", err, stopped)
	}
}
