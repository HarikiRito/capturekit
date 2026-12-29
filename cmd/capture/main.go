// Command capture bundles the sim, browser, annotate and run tools, also as an MCP server.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/HarikiRito/capturekit/pkg/annotate"
	"github.com/HarikiRito/capturekit/pkg/browser"
	"github.com/HarikiRito/capturekit/pkg/guide"
	"github.com/HarikiRito/capturekit/pkg/mcp"
	capturerun "github.com/HarikiRito/capturekit/pkg/run"
	"github.com/HarikiRito/capturekit/pkg/sim"
)

type pkg struct {
	run          func(args []string, stdout, stderr io.Writer) int
	instructions func() string
}

var pkgs = map[string]pkg{
	"sim":      {sim.Run, sim.Instructions},
	"browser":  {browser.Run, browser.Instructions},
	"annotate": {annotate.Run, annotate.Instructions},
	"run":      {capturerun.New(sim.Run, annotate.Run), capturerun.Instructions},
}

const usage = `usage: capture <command> [args]

start with: capture agent-guide

commands:
  agent-guide  overview and standard flow for coding agents
  setup        how to install missing dependencies
  mcp          MCP server on stdin/stdout, for coding agents: claude mcp add capturekit -- capture mcp

packages:
  sim       drive a simulator/emulator and take screenshots
  browser   drive a browser and take screenshots
  annotate  draw red box + label on screenshots
  run       replay a recipe: all steps of an article in one command

run "capture <package> instructions" for the full command reference
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if args[0] == "setup" || args[0] == "agent-guide" {
		return guide.Run(args[:1], stdout, stderr)
	}
	if args[0] == "mcp" {
		if len(args) > 1 {
			fmt.Fprint(stderr, usage)
			return 2
		}
		return serveMCP(stderr)
	}
	p, ok := pkgs[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "unknown package %q\n\n%s", args[0], usage)
		return 2
	}
	if len(args) > 1 && args[1] == "instructions" {
		fmt.Fprint(stdout, p.instructions())
		return 0
	}
	return p.run(args[1:], stdout, stderr)
}

func serveMCP(stderr io.Writer) int {
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		fmt.Fprintln(stderr, "capture mcp:", err)
		return 1
	}
	// Only the server may use the real stdin and stdout: a command that read or wrote them would break the protocol.
	in, out := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = devNull, os.Stderr

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := mcp.Serve(ctx, in, out, mcpConfig()); err != nil {
		fmt.Fprintln(stderr, "capture mcp:", err)
		return 1
	}
	return 0
}

func mcpConfig() mcp.Config {
	return mcp.Config{
		Sim: sim.Run, Browser: browser.Run, Annotate: annotate.Run,
		LoadRecipe: func(path string) (mcp.Replay, error) {
			r, err := capturerun.Load(path, os.Getenv)
			if err != nil {
				return nil, err
			}
			return func(ctx context.Context, out, only string, progress func(string)) (any, error) {
				return capturerun.Execute(ctx, r, sim.Run, annotate.Run, capturerun.Options{Out: out, Only: only, Progress: progress})
			}, nil
		},
		Guides: map[string]string{
			"overview": guide.Instructions(), "setup": guide.Setup(), "sim": sim.Instructions(),
			"browser": browser.Instructions(), "annotate": annotate.Instructions(), "run": capturerun.Instructions(),
		},
	}
}
