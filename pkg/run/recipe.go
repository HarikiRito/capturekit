// Package run replays a recipe: it drives an app step by step and writes annotated screenshots.
package run

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// Recipe is the JSON file `capture run` replays. All coordinates are in screen units (see `capture sim ui`).
type Recipe struct {
	Name     string    `json:"name"`
	Platform string    `json:"platform"`
	App      App       `json:"app"`
	CropTop  int       `json:"cropTop"`
	Services []Service `json:"services"`
	Steps    []Step    `json:"steps"`

	dir     string            // relative paths and commands resolve here
	secrets map[string]string // expanded value -> ${NAME}
}

// App is the app under capture. Path installs it first; Fresh wipes its data before that.
type App struct {
	ID    string `json:"id"`
	Path  string `json:"path"`
	Fresh bool   `json:"fresh"`
}

// Service is a process that runs for the whole replay, e.g. a mock backend.
type Service struct {
	Name  string   `json:"name"`
	Run   []string `json:"run"`
	Ready string   `json:"ready"`
}

// Step is one article step: actions, then an optional screenshot named after ID.
type Step struct {
	ID    string   `json:"id"`
	Title string   `json:"title"`
	Do    []Action `json:"do"`
	Shot  *Shot    `json:"shot"`
}

// Action sets exactly one of its verbs; Until, Optional and Timeout modify it.
type Action struct {
	Launch   bool     `json:"launch,omitempty"`
	Stop     bool     `json:"stop,omitempty"`
	Tap      *Target  `json:"tap,omitempty"`
	Type     *Typing  `json:"type,omitempty"`
	Key      string   `json:"key,omitempty"`
	Swipe    string   `json:"swipe,omitempty"`
	Wait     *Target  `json:"wait,omitempty"`
	WaitGone *Target  `json:"waitGone,omitempty"`
	Sleep    string   `json:"sleep,omitempty"`
	Exec     []string `json:"exec,omitempty"`

	Until    *Target `json:"until,omitempty"` // repeat the tap until this shows
	Optional bool    `json:"optional,omitempty"`
	Timeout  string  `json:"timeout,omitempty"`
}

// Typing enters Value into the field Into.
type Typing struct {
	Into  Target `json:"into"`
	Value string `json:"value"`
}

// Target names one thing on screen; exactly one field is set.
type Target struct {
	Text  string `json:"text,omitempty"`  // element whose text or label is exactly this
	Row   string `json:"row,omitempty"`   // smallest tappable element around that text
	Below string `json:"below,omitempty"` // nearest tappable element under that text
	Point []int  `json:"point,omitempty"` // x,y
	Rect  []int  `json:"rect,omitempty"`  // x,y,w,h
}

// Shot is a screenshot with boxes.
type Shot struct {
	Boxes []Box `json:"boxes"`
}

// Box marks a target, or everything from From to To.
type Box struct {
	Target
	From     *Target `json:"from,omitempty"`
	To       *Target `json:"to,omitempty"`
	Pad      *int    `json:"pad,omitempty"`
	Label    string  `json:"label"`
	LabelPos string  `json:"labelPos,omitempty"`
	Color    string  `json:"color,omitempty"`
}

const (
	defaultTimeout = 15 * time.Second
	defaultPad     = 4
)

// Load reads a recipe, fills ${NAME} from getenv and reports every problem at once.
func Load(path string, getenv func(string) string) (*Recipe, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var r Recipe
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: unexpected data after the recipe", path)
	}
	if r.dir, err = filepath.Abs(filepath.Dir(path)); err != nil {
		return nil, err
	}
	if errs := append(r.expand(getenv), r.validate()...); len(errs) > 0 {
		return nil, errors.New(strings.Join(errs, "\n"))
	}
	return &r, nil
}

var envRE = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// expand fills ${NAME} in the fields that may hold paths or secrets.
func (r *Recipe) expand(getenv func(string) string) []string {
	r.secrets = map[string]string{}
	missing := map[string]bool{}
	fill := func(s *string) {
		*s = envRE.ReplaceAllStringFunc(*s, func(m string) string {
			v := getenv(m[2 : len(m)-1])
			if v == "" {
				missing[m] = true
				return m
			}
			r.secrets[v] = m
			return v
		})
	}
	fill(&r.App.Path)
	for i := range r.Services {
		fill(&r.Services[i].Ready)
		for j := range r.Services[i].Run {
			fill(&r.Services[i].Run[j])
		}
	}
	for i := range r.Steps {
		for j := range r.Steps[i].Do {
			a := &r.Steps[i].Do[j]
			if a.Type != nil {
				fill(&a.Type.Value)
			}
			for k := range a.Exec {
				fill(&a.Exec[k])
			}
		}
	}
	var errs []string
	for m := range missing {
		errs = append(errs, m+" is not set in the environment")
	}
	sort.Strings(errs)
	return errs
}

// redact puts ${NAME} back wherever an expanded value shows up, longest value first.
func (r *Recipe) redact(s string) string {
	vals := make([]string, 0, len(r.secrets))
	for v := range r.secrets {
		vals = append(vals, v)
	}
	sort.Slice(vals, func(i, j int) bool { return len(vals[i]) > len(vals[j]) })
	for _, v := range vals {
		s = strings.ReplaceAll(s, v, r.secrets[v])
	}
	return s
}

var (
	idRE      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	labelPos  = []string{"", "auto", "above", "below", "inside-top", "inside-bottom", "left", "right"}
	swipeDirs = []string{"up", "down", "left", "right"}
)

func (r *Recipe) validate() []string {
	var errs []string
	add := func(format string, a ...any) { errs = append(errs, fmt.Sprintf(format, a...)) }
	if !idRE.MatchString(r.Name) {
		add("name must be lowercase letters, digits and dashes, got %q", r.Name)
	}
	if r.Platform != "ios" && r.Platform != "android" {
		add("platform must be ios or android, got %q", r.Platform)
	}
	if r.App.ID == "" {
		add("app.id is required")
	}
	if r.App.Fresh && r.App.Path == "" {
		add("app.fresh needs app.path: on iOS a wipe uninstalls the app")
	}
	if r.CropTop < 0 {
		add("cropTop must be >= 0")
	}
	seen := map[string]bool{}
	for i, s := range r.Services {
		if !idRE.MatchString(s.Name) || seen[s.Name] {
			add("services[%d]: name must be unique lowercase letters, digits and dashes, got %q", i, s.Name)
		}
		seen[s.Name] = true
		if len(s.Run) == 0 || s.Run[0] == "" {
			add("services[%d]: run is required", i)
		}
		if u, err := url.Parse(s.Ready); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			add("services[%d]: ready must be an http(s) URL", i)
		}
	}
	if len(r.Steps) == 0 {
		add("steps is empty")
	}
	seen = map[string]bool{}
	for i, s := range r.Steps {
		if !idRE.MatchString(s.ID) || seen[s.ID] {
			add("steps[%d]: id must be unique lowercase letters, digits and dashes, got %q", i, s.ID)
		}
		seen[s.ID] = true
		for j, a := range s.Do {
			for _, e := range a.validate() {
				add("%s: do[%d]: %s", s.ID, j, e)
			}
		}
		if s.Shot == nil {
			continue
		}
		for j, b := range s.Shot.Boxes {
			for _, e := range b.validate() {
				add("%s: boxes[%d]: %s", s.ID, j, e)
			}
		}
	}
	return errs
}

func (a Action) validate() []string {
	var errs []string
	verbs := 0
	for _, set := range []bool{a.Launch, a.Stop, a.Tap != nil, a.Type != nil, a.Key != "", a.Swipe != "",
		a.Wait != nil, a.WaitGone != nil, a.Sleep != "", len(a.Exec) > 0} {
		if set {
			verbs++
		}
	}
	if verbs != 1 {
		errs = append(errs, fmt.Sprintf("needs exactly one action, has %d", verbs))
	}
	for name, t := range map[string]*Target{"tap": a.Tap, "wait": a.Wait, "waitGone": a.WaitGone, "until": a.Until} {
		if t != nil {
			errs = append(errs, prefix(name, t.validate())...)
		}
	}
	for _, t := range []*Target{a.Wait, a.WaitGone, a.Until} {
		if t != nil && t.fixed() {
			errs = append(errs, "wait and until need text, row or below, not coordinates")
		}
	}
	if a.Type != nil {
		errs = append(errs, prefix("type.into", a.Type.Into.validate())...)
		if a.Type.Value == "" {
			errs = append(errs, "type.value is required")
		}
	}
	if a.Swipe != "" && !slices.Contains(swipeDirs, a.Swipe) {
		errs = append(errs, "swipe must be up, down, left or right")
	}
	if (a.Optional || a.Until != nil) && a.Tap == nil {
		errs = append(errs, "optional and until only work with tap")
	}
	for _, d := range []string{a.Sleep, a.Timeout} {
		if v, err := time.ParseDuration(d); d != "" && (err != nil || v <= 0) {
			errs = append(errs, fmt.Sprintf("%q is not a duration like 2s or 500ms", d))
		}
	}
	return errs
}

func (a Action) timeout() time.Duration {
	if d, err := time.ParseDuration(a.Timeout); err == nil {
		return d
	}
	return defaultTimeout
}

func (b Box) validate() []string {
	var errs []string
	switch {
	case (b.From == nil) != (b.To == nil):
		errs = append(errs, "from and to go together")
	case b.From != nil:
		errs = append(prefix("from", b.From.validate()), prefix("to", b.To.validate())...)
		if b.count() > 0 {
			errs = append(errs, "from/to excludes a target")
		}
	default:
		errs = b.Target.validate()
	}
	for _, t := range b.targets() {
		if t.Point != nil {
			errs = append(errs, "a box needs rect, not point")
		}
	}
	if b.Pad != nil && *b.Pad < 0 {
		errs = append(errs, "pad must be >= 0")
	}
	if !slices.Contains(labelPos, b.LabelPos) {
		errs = append(errs, fmt.Sprintf("unknown labelPos %q", b.LabelPos))
	}
	return errs
}

// targets returns the one or two targets the box spans.
func (b Box) targets() []Target {
	if b.From != nil && b.To != nil {
		return []Target{*b.From, *b.To}
	}
	return []Target{b.Target}
}

func (t Target) count() int {
	n := 0
	for _, set := range []bool{t.Text != "", t.Row != "", t.Below != "", t.Point != nil, t.Rect != nil} {
		if set {
			n++
		}
	}
	return n
}

// fixed reports whether t is plain coordinates.
func (t Target) fixed() bool { return t.Point != nil || t.Rect != nil }

func (t Target) validate() []string {
	if t.count() != 1 {
		return []string{"needs exactly one of text, row, below, point, rect"}
	}
	if t.Point != nil && len(t.Point) != 2 {
		return []string{"point must be [x,y]"}
	}
	if t.Rect != nil && (len(t.Rect) != 4 || t.Rect[2] <= 0 || t.Rect[3] <= 0) {
		return []string{"rect must be [x,y,w,h] with w,h > 0"}
	}
	return nil
}

func prefix(p string, errs []string) []string {
	out := make([]string, len(errs))
	for i, e := range errs {
		out[i] = p + ": " + e
	}
	return out
}
