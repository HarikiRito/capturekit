package run

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	poll, untilGap = time.Millisecond, 5*time.Millisecond
	if addr := os.Getenv("RUN_TEST_SERVE"); addr != "" { // the test binary doubles as a service
		srv := &http.Server{Addr: addr, ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/die" {
				os.Exit(3)
			}
			w.WriteHeader(http.StatusNotFound)
		})}
		_ = srv.ListenAndServe()
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// settings is a screen like the Capture app's: each row is an unlabeled button with its label as a sibling.
var settings = []node{
	{Desc: "App", Right: 440, Bottom: 956},
	{Clickable: true, Left: 16, Top: 547, Right: 424, Bottom: 591},
	{Desc: "Site", Left: 32, Top: 559, Right: 61, Bottom: 579},
	{Desc: "Select ...", Left: 345, Top: 559, Right: 408, Bottom: 579},
	{Clickable: true, Left: 16, Top: 591, Right: 424, Bottom: 635},
	{Desc: "Device", Left: 32, Top: 603, Right: 84, Bottom: 623},
	{Desc: "Select ...", Left: 345, Top: 603, Right: 408, Bottom: 623},
	{Desc: "START", Left: 193, Top: 807, Right: 247, Bottom: 827},
	{Desc: "START", Clickable: true, Left: 46, Top: 792, Right: 394, Bottom: 842},
}

func TestFind(t *testing.T) {
	for _, tc := range []struct {
		target Target
		want   rect
		err    string
	}{
		{Target{Text: "Site"}, rect{32, 559, 61, 579}, ""},
		{Target{Text: "START"}, rect{46, 792, 394, 842}, ""}, // button wins over its own label
		{Target{Row: "Site"}, rect{16, 547, 424, 591}, ""},
		{Target{Below: "Site"}, rect{16, 591, 424, 635}, ""},
		{Target{Rect: []int{1, 2, 3, 4}}, rect{1, 2, 4, 6}, ""},
		{Target{Text: "Select ..."}, rect{}, "matches 2"},
		{Target{Row: "Select ..."}, rect{}, "matches 2"},
		{Target{Text: "site"}, rect{}, "not on screen"},
		{Target{Row: "App"}, rect{}, "not on screen"},
		{Target{Below: "START"}, rect{}, "not on screen"},
	} {
		got, err := find(settings, tc.target)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: err %v, want %q", tc.target, err, tc.err)
			}
		} else if err != nil || got != tc.want {
			t.Errorf("%s: %v %v, want %v", tc.target, got, err, tc.want)
		}
	}
}

func TestPixels(t *testing.T) {
	f := frame{screenW: 440, screenH: 956, imageW: 1320, imageH: 2868, cropTop: 62}
	for _, tc := range []struct {
		r    rect
		pad  int
		want []int
	}{
		{rect{16, 547, 424, 591}, 4, []int{36, 1629, 1248, 156}},
		{rect{0, 60, 440, 100}, 4, []int{0, 186, 1320, 126}}, // clamped to the sides and the crop line
	} {
		if got, err := f.pixels(tc.r, tc.pad); err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%v: %v %v, want %v", tc.r, got, err, tc.want)
		}
	}
	if _, err := f.pixels(rect{0, 10, 100, 40}, 4); err == nil {
		t.Error("box above the crop line must fail")
	}
}

func write(t *testing.T, recipe string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "recipe.json")
	if err := os.WriteFile(p, []byte(recipe), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func noEnv(string) string { return "" }

func TestLoadReportsEverything(t *testing.T) {
	_, err := Load(write(t, `{"name":"Bad Name","platform":"tv","app":{"fresh":true},
		"services":[{"name":"s","run":[],"ready":"nope"}],
		"steps":[{"id":"a","do":[{"tap":{"text":"x"},"key":"1"},{"wait":{"point":[1,2]}},{"sleep":"soon"},{"tap":{}},
			{"type":{"into":{"text":"f"},"value":"${NOPE}"}},{"swipe":"in"},{"launch":true,"optional":true}],
			"shot":{"boxes":[{"text":"a","from":{"text":"b"},"to":{"text":"c"}},{"from":{"text":"b"}},{"point":[1,2]},{"text":"a","labelPos":"middle"}]}},
			{"id":"a"}]}`), noEnv)
	if err == nil {
		t.Fatal("want errors")
	}
	for _, w := range []string{"${NOPE} is not set", `name must be`, "platform must be", "app.id is required", "app.fresh needs app.path",
		"services[0]: run is required", "services[0]: ready must be", "do[0]: needs exactly one action, has 2", "do[1]: wait and until need text",
		`do[2]: "soon" is not a duration`, "do[3]: tap: needs exactly one of", "do[5]: swipe must be", "do[6]: optional and until only",
		"boxes[0]: from/to excludes", "boxes[1]: from and to go together", "boxes[2]: a box needs rect", `boxes[3]: unknown labelPos "middle"`, "steps[1]: id must be unique"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("missing %q in:\n%v", w, err)
		}
	}
	if _, err := Load(write(t, `{"name":"a","typo":1}`), noEnv); err == nil || !strings.Contains(err.Error(), "typo") {
		t.Errorf("unknown field: %v", err)
	}
}

// fakeSim plays a device: screens[i] is shown after i taps.
type fakeSim struct {
	screens [][]node
	taps    int
	calls   []string
	fail    string // subcommand that fails
}

func (f *fakeSim) run(args []string, stdout, stderr io.Writer) int {
	args = args[2:] // --platform x
	f.calls = append(f.calls, strings.Join(args, " "))
	if args[0] == f.fail {
		fmt.Fprintln(stderr, "broken:", strings.Join(args, " "))
		return 1
	}
	switch args[0] {
	case "ui":
		_ = json.NewEncoder(stdout).Encode(f.screens[min(f.taps, len(f.screens)-1)])
	case "tap":
		f.taps++
	case "screen-size":
		fmt.Fprint(stdout, `{"width":440,"height":956}`)
	case "screenshot":
		var b bytes.Buffer
		_ = png.Encode(&b, image.NewGray(image.Rect(0, 0, 880, 1912)))
		_ = os.WriteFile(args[1], b.Bytes(), 0o600)
	}
	return 0
}

func execute(t *testing.T, recipe string, sim *fakeSim, o Options) (*Result, string, error) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	r, err := Load(write(t, recipe), func(k string) string { return map[string]string{"PW": "hunter22"}[k] })
	if err != nil {
		t.Fatal(err)
	}
	var manifests bytes.Buffer
	annotate := func(args []string, _, _ io.Writer) int {
		b, _ := os.ReadFile(args[1])
		manifests.Write(b)
		return 0
	}
	if o.Out == "" {
		o.Out = filepath.Join(t.TempDir(), "out")
	}
	o.Font = os.Args[0] // any existing file
	res, err := Execute(context.Background(), r, sim.run, annotate, o)
	return res, manifests.String(), err
}

const twoSteps = `{"name":"a","platform":"ios","app":{"id":"x"},"steps":[
	{"id":"one","do":[{"launch":true},{"tap":{"row":"Site"}}],"shot":{"boxes":[{"from":{"row":"Site"},"to":{"row":"Device"},"label":"L"}]}},
	{"id":"two","do":[{"tap":{"text":"Nope"},"optional":true,"timeout":"5ms"},{"tap":{"text":"START"}}],"shot":{"boxes":[]}}]}`

func TestExecute(t *testing.T) {
	sim := &fakeSim{screens: [][]node{settings}}
	out := filepath.Join(t.TempDir(), "out")
	res, manifest, err := execute(t, twoSteps, sim, Options{Out: out})
	if err != nil || !res.OK || res.Steps[0].Image != "one.png" || res.Steps[1].Status != "ok" {
		t.Fatalf("%+v %v", res, err)
	}
	for _, w := range []string{"tap --no-verify 220 569", "tap --no-verify 220 817"} {
		if !slices.Contains(sim.calls, w) {
			t.Errorf("missing call %q in %v", w, sim.calls)
		}
	}
	var jobs []struct{ Boxes []struct{ Box []int } }
	if err := json.NewDecoder(strings.NewReader(manifest)).Decode(&jobs); err != nil {
		t.Fatal(err)
	}
	if got := jobs[0].Boxes[0].Box; !slices.Equal(got, []int{24, 1086, 832, 192}) { // points x2, padded by 4
		t.Errorf("box %v", got)
	}
	if _, _, err := execute(t, twoSteps, sim, Options{Out: out}); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Errorf("second run into the same folder: %v", err)
	}
}

func TestOnly(t *testing.T) {
	res, _, err := execute(t, twoSteps, &fakeSim{screens: [][]node{settings}}, Options{Only: "one"})
	if err != nil || res.Steps[0].Image == "" || res.Steps[1].Status != "not-run" {
		t.Errorf("%+v %v", res, err)
	}
	if _, _, err := execute(t, twoSteps, &fakeSim{}, Options{Only: "three"}); err == nil {
		t.Error("unknown step must fail")
	}
}

func TestFailureKeepsScreenAndHidesSecrets(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	res, _, err := execute(t, `{"name":"a","platform":"ios","app":{"id":"x"},"steps":[
		{"id":"one","do":[{"type":{"into":{"row":"Site"},"value":"${PW}"}}]},{"id":"two"}]}`,
		&fakeSim{screens: [][]node{settings}, fail: "type"}, Options{Out: out})
	if err == nil || res.OK || res.Steps[0].Status != "failed" || res.Steps[1].Status != "not-run" {
		t.Fatalf("%+v %v", res, err)
	}
	if !strings.Contains(err.Error(), "${PW}") {
		t.Errorf("error should name the variable: %v", err)
	}
	for _, f := range []string{"result.json", "failure.txt", "failure.png"} {
		b, ferr := os.ReadFile(filepath.Join(out, f))
		if ferr != nil || bytes.Contains(b, []byte("hunter22")) {
			t.Errorf("%s: %v, or it holds the secret", f, ferr)
		}
	}
	if strings.Contains(err.Error(), "hunter22") {
		t.Error("error holds the secret")
	}
}

func TestWaits(t *testing.T) {
	gone := &fakeSim{screens: [][]node{settings, {}}}
	if _, _, err := execute(t, `{"name":"a","platform":"ios","app":{"id":"x"},"steps":[{"id":"one","do":[
		{"tap":{"text":"START"}},{"waitGone":{"text":"START"}}]}]}`, gone, Options{}); err != nil {
		t.Error(err)
	}
	swallowed := &fakeSim{screens: [][]node{settings, settings, {{Desc: "Menu", Right: 9, Bottom: 9}}}}
	if _, _, err := execute(t, `{"name":"a","platform":"ios","app":{"id":"x"},"steps":[{"id":"one","do":[
		{"tap":{"row":"Site"},"until":{"text":"Menu"}}]}]}`, swallowed, Options{}); err != nil || swallowed.taps != 2 {
		t.Errorf("until: %d taps, %v", swallowed.taps, err)
	}
	for do, want := range map[string]string{
		`{"wait":{"text":"Nope"},"timeout":"5ms"}`:                          "not on screen",
		`{"waitGone":{"text":"START"},"timeout":"5ms"}`:                     "still on screen",
		`{"waitGone":{"text":"Select ..."},"timeout":"5ms"}`:                "still on screen", // ambiguous is not gone
		`{"tap":{"text":"START"},"until":{"text":"Nope"},"timeout":"20ms"}`: `tapped "START", but`,
		`{"exec":["false"]}`: "exec false",
	} {
		_, _, err := execute(t, `{"name":"a","platform":"ios","app":{"id":"x"},"steps":[{"id":"one","do":[`+do+`]}]}`,
			&fakeSim{screens: [][]node{settings}}, Options{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", do, err, want)
		}
	}
}

// serviceRecipe starts this test binary as a small web server; do is the only step's actions.
func serviceRecipe(t *testing.T, do string) (recipe, url string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	t.Setenv("RUN_TEST_SERVE", addr)
	run, _ := json.Marshal([]string{os.Args[0]})
	url = "http://" + addr
	return fmt.Sprintf(`{"name":"a","platform":"ios","app":{"id":"x"},"services":[{"name":"mock","run":%s,"ready":%q}],
		"steps":[{"id":"one","do":[%s]}]}`, run, url, do), url
}

func TestServiceStopsEvenOnFailure(t *testing.T) {
	recipe, url := serviceRecipe(t, `{"wait":{"text":"Nope"},"timeout":"5ms"}`)
	if _, _, err := execute(t, recipe, &fakeSim{screens: [][]node{settings}}, Options{}); err == nil || !strings.Contains(err.Error(), "not on screen") {
		t.Errorf("%v", err)
	}
	if answers(context.Background(), url) {
		t.Error("service still running")
	}
}

func TestServiceDeathIsReported(t *testing.T) {
	recipe, url := serviceRecipe(t, `{"wait":{"text":"Nope"},"timeout":"10s"}`)
	go func() {
		for !answers(context.Background(), url) {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		if resp, err := http.Get(url + "/die"); err == nil {
			_ = resp.Body.Close()
		}
	}()
	start := time.Now()
	_, _, err := execute(t, recipe, &fakeSim{screens: [][]node{settings}}, Options{})
	if err == nil || !strings.Contains(err.Error(), "service mock stopped") || time.Since(start) > 8*time.Second {
		t.Errorf("after %s: %v", time.Since(start), err)
	}
}

func TestServicePortTaken(t *testing.T) {
	recipe, url := serviceRecipe(t, `{"launch":true}`)
	srv := &http.Server{Addr: strings.TrimPrefix(url, "http://"), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.ListenAndServe() }()
	defer func() { _ = srv.Close() }()
	for !answers(context.Background(), url) {
		time.Sleep(5 * time.Millisecond)
	}
	if _, _, err := execute(t, recipe, &fakeSim{screens: [][]node{settings}}, Options{}); err == nil || !strings.Contains(err.Error(), "already answers") {
		t.Errorf("%v", err)
	}
}

func TestCommandLine(t *testing.T) {
	cmd := New(nil, nil)
	good := write(t, twoSteps)
	for _, tc := range []struct {
		args []string
		want int
	}{
		{nil, 0}, {[]string{"help"}, 0}, {[]string{good, "--dry-run"}, 0}, {[]string{"--dry-run", good}, 0},
		{[]string{good}, 2}, {[]string{good, "extra", "--out", "x"}, 2}, {[]string{good, "--bogus"}, 2},
		{[]string{filepath.Join(t.TempDir(), "none.json"), "--dry-run"}, 1},
	} {
		var out, errb bytes.Buffer
		if got := cmd(tc.args, &out, &errb); got != tc.want {
			t.Errorf("%v: exit %d, want %d: %s", tc.args, got, tc.want, errb.String())
		}
	}
}
