package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image/png"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Tool is another package's Run function; run never imports those packages.
type Tool func(args []string, stdout, stderr io.Writer) int

// Options configures Execute.
type Options struct {
	Out      string // new or empty folder
	Only     string // save only this step's image; earlier steps still run
	Font     string
	Progress func(string)
}

// StepResult is one step in result.json. Status is ok, failed or not-run.
type StepResult struct {
	ID     string `json:"id"`
	Title  string `json:"title,omitempty"`
	Status string `json:"status"`
	Image  string `json:"image,omitempty"` // relative to the output folder
	MS     int64  `json:"ms"`
	Error  string `json:"error,omitempty"`
}

// Result is what result.json holds.
type Result struct {
	Recipe    string       `json:"recipe"`
	Platform  string       `json:"platform"`
	App       string       `json:"app"`
	Version   string       `json:"captureVersion"`
	OK        bool         `json:"ok"`
	StartedAt time.Time    `json:"startedAt"`
	MS        int64        `json:"ms"`
	Error     string       `json:"error,omitempty"`
	Steps     []StepResult `json:"steps"`
}

type runner struct {
	r             *Recipe
	o             Options
	sim, annotate Tool
	services      []*service
}

// poll is the gap between two looks at the screen.
var poll = 300 * time.Millisecond

// untilGap is how long a tap gets to take effect before it is repeated.
var untilGap = 3 * time.Second

// New returns the `capture run` command, driving screens with sim and drawing with annotate.
func New(sim, annotate Tool) func(args []string, stdout, stderr io.Writer) int {
	return func(args []string, stdout, stderr io.Writer) int {
		if len(args) == 0 || args[0] == "help" {
			fmt.Fprint(stdout, Instructions())
			return 0
		}
		fs := flag.NewFlagSet("capture run", flag.ContinueOnError)
		fs.SetOutput(stderr)
		o := Options{Progress: func(s string) { fmt.Fprintln(stderr, s) }}
		fs.StringVar(&o.Out, "out", "", "new or empty output folder (required unless --dry-run)")
		fs.StringVar(&o.Only, "only", "", "save only this step's image, then stop; earlier steps still run")
		fs.StringVar(&o.Font, "font", defaultFont(), "ttf font file for labels")
		dry := fs.Bool("dry-run", false, "check the recipe and stop")
		asJSON := fs.Bool("json", false, "print result.json to stdout")
		path := ""
		if !strings.HasPrefix(args[0], "-") {
			path, args = args[0], args[1:]
		}
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		if path == "" && fs.NArg() == 1 {
			path = fs.Arg(0)
		} else if fs.NArg() > 0 {
			path = ""
		}
		if path == "" || (o.Out == "" && !*dry) {
			fmt.Fprintln(stderr, "usage: capture run <recipe.json> --out <folder> [--only step-id] [--font f.ttf] [--json] | --dry-run")
			return 2
		}
		r, err := Load(path, os.Getenv)
		if err != nil {
			fmt.Fprintln(stderr, "capture run:", err)
			return 1
		}
		if *dry {
			fmt.Fprintf(stdout, "ok %s: %d steps\n", r.Name, len(r.Steps))
			return 0
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		res, err := Execute(ctx, r, sim, annotate, o)
		if *asJSON && res != nil {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(res)
		}
		if err != nil {
			fmt.Fprintln(stderr, "capture run:", err)
			return 1
		}
		if !*asJSON {
			fmt.Fprintln(stdout, "ok", filepath.Join(o.Out, "result.json"))
		}
		return 0
	}
}

// Execute replays r and writes the images and result.json to o.Out. Services are always stopped before it returns.
// The result is nil only when nothing was started.
func Execute(ctx context.Context, r *Recipe, sim, annotate Tool, o Options) (*Result, error) {
	if o.Progress == nil {
		o.Progress = func(string) {}
	}
	if o.Only != "" && !slices.ContainsFunc(r.Steps, func(s Step) bool { return s.ID == o.Only && s.Shot != nil }) {
		return nil, fmt.Errorf("no step %q with a shot", o.Only)
	}
	if _, err := os.Stat(o.Font); err != nil {
		return nil, fmt.Errorf("font: %w (pass --font)", err)
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return nil, err
	}
	if err := prepareOut(o.Out); err != nil {
		return nil, err
	}
	res := &Result{Recipe: r.Name, Platform: r.Platform, App: r.App.ID, Version: version(), StartedAt: time.Now()}
	for _, s := range r.Steps {
		res.Steps = append(res.Steps, StepResult{ID: s.ID, Title: s.Title, Status: "not-run"})
	}
	x := &runner{r: r, o: o, sim: sim, annotate: annotate}
	err := x.replay(ctx, res)
	if err != nil {
		err = errors.New(r.redact(err.Error()))
		res.Error = err.Error()
	}
	res.OK, res.MS = err == nil, time.Since(res.StartedAt).Milliseconds()
	b, jerr := json.MarshalIndent(res, "", "  ")
	if jerr == nil {
		jerr = os.WriteFile(filepath.Join(o.Out, "result.json"), append(b, '\n'), 0o644)
	}
	return res, errors.Join(err, jerr)
}

// prepareOut creates the folder and refuses one with content, so no earlier image is overwritten.
func prepareOut(out string) error {
	entries, err := os.ReadDir(out)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("output folder %s is not empty", out)
	}
	for _, d := range []string{"raw", "logs"} {
		if err := os.MkdirAll(filepath.Join(out, d), 0o755); err != nil {
			return err
		}
	}
	return nil
}

func (x *runner) replay(ctx context.Context, res *Result) error {
	defer func() {
		for _, s := range slices.Backward(x.services) {
			s.stop()
		}
	}()
	for _, s := range x.r.Services {
		x.o.Progress("start " + s.Name)
		svc, err := startService(ctx, s, x.r.dir, filepath.Join(x.o.Out, "logs"))
		if err != nil {
			return err
		}
		x.services = append(x.services, svc)
	}
	if err := x.install(); err != nil {
		return err
	}
	for i, s := range x.r.Steps {
		start := time.Now()
		sr := &res.Steps[i]
		err := x.step(ctx, s, sr)
		sr.MS = time.Since(start).Milliseconds()
		if err != nil {
			sr.Status, sr.Error = "failed", x.r.redact(err.Error())
			x.o.Progress("FAILED " + s.ID)
			x.saveFailure()
			return fmt.Errorf("step %s: %w", s.ID, err)
		}
		sr.Status = "ok"
		x.o.Progress("ok " + s.ID)
		if s.ID == x.o.Only {
			break
		}
	}
	return nil
}

func (x *runner) install() error {
	if x.r.App.Path == "" {
		return nil
	}
	path := x.r.App.Path
	if !filepath.IsAbs(path) {
		path = filepath.Join(x.r.dir, path)
	}
	if _, err := os.Stat(path); err != nil { // checked before the wipe
		return fmt.Errorf("app.path: %w", err)
	}
	if x.r.App.Fresh {
		// Fails when the app is not installed yet; a real problem shows up in install.
		if _, err := x.call("clear", x.r.App.ID); err != nil {
			x.o.Progress("clear: " + x.r.redact(err.Error()))
		}
	}
	_, err := x.call("install", path)
	return err
}

func (x *runner) step(ctx context.Context, s Step, sr *StepResult) error {
	for i, a := range s.Do {
		if err := x.healthy(ctx); err != nil {
			return err
		}
		if err := x.act(ctx, a); err != nil {
			return fmt.Errorf("do[%d]: %w", i, errors.Join(err, x.healthy(ctx)))
		}
	}
	if err := x.healthy(ctx); err != nil {
		return err
	}
	if s.Shot == nil || (x.o.Only != "" && x.o.Only != s.ID) {
		return nil
	}
	if err := x.shoot(ctx, s); err != nil {
		return fmt.Errorf("shot: %w", err)
	}
	sr.Image = s.ID + ".png"
	return nil
}

// healthy fails once the run is cancelled or a service has died.
func (x *runner) healthy(ctx context.Context) error {
	err := ctx.Err()
	for _, s := range x.services {
		err = errors.Join(err, s.alive())
	}
	return err
}

func (x *runner) act(ctx context.Context, a Action) error {
	var err error
	switch {
	case a.Launch:
		_, err = x.call("launch", x.r.App.ID)
	case a.Stop:
		_, err = x.call("stop", x.r.App.ID)
	case a.Tap != nil:
		err = x.tapUntil(ctx, *a.Tap, a.Until, a.timeout())
		if a.Optional && errors.Is(err, errNotFound) {
			err = nil
		}
	case a.Type != nil:
		if err = x.tap(ctx, a.Type.Into, a.timeout()); err == nil {
			err = pause(ctx, time.Second) // focus and keyboard animation
		}
		if err == nil {
			_, err = x.call("type", "--", a.Type.Value)
		}
	case a.Key != "":
		_, err = x.call("key", a.Key)
	case a.Swipe != "":
		_, err = x.call("swipe", a.Swipe)
	case a.Wait != nil:
		_, err = x.settled(ctx, *a.Wait, a.timeout())
	case a.WaitGone != nil:
		err = x.waitGone(ctx, *a.WaitGone, a.timeout())
	case a.Sleep != "":
		d, _ := time.ParseDuration(a.Sleep) // validated on load
		err = pause(ctx, d)
	default:
		err = x.exec(ctx, a.Exec)
	}
	return err
}

func (x *runner) tap(ctx context.Context, t Target, timeout time.Duration) error {
	r, err := x.settled(ctx, t, timeout)
	if err != nil {
		return err
	}
	cx, cy := r.center()
	_, err = x.call("tap", "--no-verify", strconv.Itoa(cx), strconv.Itoa(cy))
	return err
}

// tapUntil taps t; with until it taps again whenever that has not shown up within untilGap.
func (x *runner) tapUntil(ctx context.Context, t Target, until *Target, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if err := x.tap(ctx, t, timeout); err != nil || until == nil {
			return err
		}
		_, err := x.settled(ctx, *until, untilGap)
		if err == nil || ctx.Err() != nil {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("tapped %s, but: %w", t, err)
		}
	}
}

// settled waits until t is on screen and has stopped moving.
func (x *runner) settled(ctx context.Context, t Target, timeout time.Duration) (rect, error) {
	if t.fixed() {
		return find(nil, t)
	}
	deadline := time.Now().Add(timeout)
	var last rect
	for {
		nodes, err := x.ui()
		var r rect
		if err == nil {
			r, err = find(nodes, t)
		}
		if err == nil && r == last {
			return r, nil
		}
		last = r
		if time.Now().After(deadline) {
			if err == nil {
				err = fmt.Errorf("%s keeps moving", t)
			}
			return r, fmt.Errorf("gave up after %s: %w", timeout, err)
		}
		if err := errors.Join(x.healthy(ctx), pause(ctx, poll)); err != nil {
			return r, err
		}
	}
}

func (x *runner) waitGone(ctx context.Context, t Target, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		nodes, err := x.ui()
		if err == nil {
			_, err = find(nodes, t)
			if errors.Is(err, errNotFound) {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return errors.Join(fmt.Errorf("%s still on screen after %s", t, timeout), err)
		}
		if err := errors.Join(x.healthy(ctx), pause(ctx, poll)); err != nil {
			return err
		}
	}
}

func (x *runner) exec(ctx context.Context, argv []string) error {
	log, err := os.OpenFile(filepath.Join(x.o.Out, "logs", "exec.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	fmt.Fprintf(log, "\n$ %s\n", x.r.redact(strings.Join(argv, " ")))
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = x.r.dir, log, log
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("exec %s: %w, see logs/exec.log", argv[0], err)
	}
	return nil
}

// shoot saves the raw screenshot, then the annotated and cropped one.
func (x *runner) shoot(ctx context.Context, s Step) error {
	raw := filepath.Join(x.o.Out, "raw", s.ID+".png")
	rects, err := x.capture(ctx, raw, s.Shot.Boxes)
	if err != nil {
		return err
	}
	f, err := x.frame(raw)
	if err != nil {
		return err
	}
	type box struct {
		Box      []int  `json:"box"`
		Label    string `json:"label"`
		LabelPos string `json:"labelPos"`
		Color    string `json:"color"`
	}
	boxes := make([]box, len(rects))
	for i, b := range s.Shot.Boxes {
		pad := defaultPad
		if b.Pad != nil {
			pad = *b.Pad
		}
		px, err := f.pixels(rects[i], pad)
		if err != nil {
			return fmt.Errorf("boxes[%d]: %w", i, err)
		}
		boxes[i] = box{px, b.Label, b.LabelPos, b.Color}
	}
	manifest := filepath.Join(x.o.Out, "raw", s.ID+".json")
	b, err := json.MarshalIndent([]map[string]any{{"image": s.ID + ".png", "out": "../" + s.ID + ".png",
		"cropTop": f.px(f.cropTop), "boxes": boxes}}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(manifest, b, 0o644); err != nil {
		return err
	}
	_, err = output(x.annotate, "--manifest", manifest, "--font", x.o.Font)
	return err
}

// capture takes a screenshot during which no box moved, and returns where the boxes are.
func (x *runner) capture(ctx context.Context, path string, boxes []Box) ([]rect, error) {
	var before []rect
	for deadline := time.Now().Add(defaultTimeout); ; {
		if before == nil {
			var err error
			if before, err = x.locate(boxes); err != nil {
				return nil, err
			}
		}
		if _, err := x.call("screenshot", path); err != nil {
			return nil, err
		}
		after, err := x.locate(boxes)
		if err != nil {
			return nil, err
		}
		if slices.Equal(before, after) {
			return after, nil
		}
		if time.Now().After(deadline) {
			return nil, errors.New("the screen keeps moving")
		}
		before = after
		if err := pause(ctx, poll); err != nil {
			return nil, err
		}
	}
}

// locate returns the area of every box; it only reads the screen when a box needs it.
func (x *runner) locate(boxes []Box) ([]rect, error) {
	var nodes []node
	out := make([]rect, len(boxes))
	for i, b := range boxes {
		for j, t := range b.targets() {
			if nodes == nil && !t.fixed() {
				var err error
				if nodes, err = x.ui(); err != nil {
					return nil, err
				}
			}
			r, err := find(nodes, t)
			if err != nil {
				return nil, fmt.Errorf("boxes[%d]: %w", i, err)
			}
			if j == 0 {
				out[i] = r
			} else {
				out[i] = out[i].union(r)
			}
		}
	}
	return out, nil
}

func (x *runner) frame(raw string) (frame, error) {
	b, err := os.ReadFile(raw)
	if err != nil {
		return frame{}, err
	}
	img, err := png.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return frame{}, fmt.Errorf("screenshot: %w", err)
	}
	out, err := x.call("screen-size", "--json")
	if err != nil {
		return frame{}, err
	}
	var size struct{ Width, Height int }
	if err := json.Unmarshal(out, &size); err != nil || size.Width <= 0 || size.Height <= 0 {
		return frame{}, fmt.Errorf("bad screen size %q", out)
	}
	if x.r.CropTop >= size.Height {
		return frame{}, fmt.Errorf("cropTop %d is taller than the screen (%d)", x.r.CropTop, size.Height)
	}
	return frame{size.Width, size.Height, img.Width, img.Height, x.r.CropTop}, nil
}

func (x *runner) ui() ([]node, error) {
	out, err := x.call("ui", "--json")
	if err != nil {
		return nil, err
	}
	nodes := []node{}
	return nodes, json.Unmarshal(out, &nodes)
}

// saveFailure keeps the screen as it was when a step failed; best effort, the step's own error matters more.
func (x *runner) saveFailure() {
	_, err := x.call("screenshot", filepath.Join(x.o.Out, "failure.png"))
	out, uiErr := x.call("ui")
	if uiErr == nil {
		uiErr = os.WriteFile(filepath.Join(x.o.Out, "failure.txt"), []byte(x.r.redact(string(out))), 0o644)
	}
	if err := errors.Join(err, uiErr); err != nil {
		x.o.Progress("could not save the failing screen: " + x.r.redact(err.Error()))
	}
}

// call runs one `capture sim` command on the recipe's platform.
func (x *runner) call(args ...string) ([]byte, error) {
	return output(x.sim, append([]string{"--platform", x.r.Platform}, args...)...)
}

func output(t Tool, args ...string) ([]byte, error) {
	var out, errb bytes.Buffer
	if code := t(args, &out, &errb); code != 0 {
		return nil, errors.New(strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

// defaultFont is the first known bold font on this machine.
func defaultFont() string {
	fonts := []string{"/usr/share/fonts/truetype/dejavu/DejaVuSans-Bold.ttf",
		"/System/Library/Fonts/Supplemental/Arial Bold.ttf", `C:\Windows\Fonts\arialbd.ttf`}
	for _, f := range fonts {
		if _, err := os.Stat(f); err == nil {
			return f
		}
	}
	return fonts[0]
}

func version() string {
	if bi, ok := debug.ReadBuildInfo(); ok {
		return bi.Main.Version
	}
	return ""
}
