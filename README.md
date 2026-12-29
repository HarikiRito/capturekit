# capturekit

One binary, `capture`, bundling independent packages for knowledge-base screenshot work.

## Build

    go build -o bin/capture ./cmd/capture

## Development

Requires golangci-lint v2.

- `make check` - gofmt check + lint + tests (run before pushing)
- `make lint` / `make test` / `make fmt`

## MCP server

`capture mcp` offers the same commands to any MCP-capable coding agent, with screenshots returned as images:

    go install github.com/HarikiRito/capturekit/cmd/capture@latest
    claude mcp add capturekit -- capture mcp

Other agents: command `capture`, args `["mcp"]`. Tools: `guide`, `sim`, `browser`, `annotate`, `run_start`, `run_status`, `run_stop`.
ffmpeg, AXe, Xcode, adb and agent-browser are separate installs; the agent reads how in `guide` topic `setup`.

It talks over stdin/stdout only and has no login: do not expose it on a network. Allowing `run_start` allows every command in that recipe.

## Packages

- `capture sim [--platform android|ios] ...` - drive a simulator/emulator and take screenshots (iOS: simulator via simctl + AXe, real iPhone via phone-harness; `CAPTURE_SIM_PLATFORM` sets the default platform). Default `--driver auto`: phone-harness if installed, else adb; reads (ui/screenshot/screen-size) retry once on adb, actions never fall back. `--driver adb|phoneharness` (or `CAPTURE_SIM_DRIVER`) forces one. iOS `auto` = AXe for a simulator, phone-harness after `connect <name> --device` (iPhone Mirroring, macOS 15+, iOS 18+ iPhone; no UI tree: coordinates only; no install/launch lifecycle/shell/back); `--driver axe|phoneharness`
- `capture browser ...` - drive a browser and take screenshots
- `capture annotate ...` - draw a red box + label on screenshots (ffmpeg)
- `capture run <recipe.json> --out <folder>` - replay a recipe: start its services, drive the app, save one annotated screenshot per step plus `result.json`. Box positions come from the on-screen elements. Recipes can run commands: only run ones you trust
- `capture setup` / `capture agent-guide` - `pkg/guide`: dependency setup and overview texts for coding agents

- `capture mcp` - `pkg/mcp`: the MCP server above

Each tool package lives in `pkg/<name>` and exposes `Run(args, stdout, stderr) int` and `Instructions() string`.
Packages must not import each other; only `cmd/capture/main.go` knows all of them (it hands `sim` and `annotate` to `run`, and all of them to `mcp`).
New platform support should only touch `pkg/sim`.

## For coding agents

Run `capture agent-guide` (overview, standard flow), then `capture setup` (install missing dependencies, verify with each `check`).
Before using a package run `capture <pkg> instructions` for the full command reference, flags, schemas and exit codes.

Snippet for a consuming repo's AGENTS.md / CLAUDE.md:

    Use the capture CLI for screenshots.
    Run `capture agent-guide` first.
    Run `capture setup` to install deps.
    Run `capture <pkg> instructions` before using a package.
