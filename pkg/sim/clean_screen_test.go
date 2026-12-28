package sim

import (
	"bytes"
	"strings"
	"testing"
)

// screenDevice fakes the display settings of one device.
func screenDevice(size, density, night string, settings map[string]string) *fakeExec {
	physical := func(kind, v, override string) string {
		out := "Physical " + kind + ": " + v + "\r\n"
		if override != "" {
			out += "Override " + kind + ": " + override + "\r\n"
		}
		return out
	}
	set := func(dst *string, v string) {
		if *dst = v; v == "reset" {
			*dst = ""
		}
	}
	return &fakeExec{reply: func(c call) (string, error) {
		w := strings.Fields(c.args[len(c.args)-1])
		switch cmd := strings.Join(w, " "); {
		case cmd == "wm size":
			return physical("size", "1080x2400", size), nil
		case cmd == "wm density":
			return physical("density", "420", density), nil
		case cmd == "cmd uimode night":
			return "Night mode: " + night + "\r\n", nil
		case w[0] == "wm" && w[1] == "size":
			set(&size, w[2])
		case w[0] == "wm":
			set(&density, w[2])
		case w[0] == "cmd":
			night = w[3]
		case w[0] == "settings" && w[1] == "get":
			if v, ok := settings[w[3]]; ok {
				return v + "\r\n", nil
			}
			return "null\r\n", nil
		case w[0] == "settings" && w[1] == "put":
			settings[w[3]] = w[4]
		case w[0] == "settings":
			delete(settings, w[3])
		}
		return "", nil
	}}
}

func TestCleanScreenRestoresOriginals(t *testing.T) {
	for name, orig := range map[string][4]string{
		"defaults":  {"", "", "auto", ""},
		"overrides": {"800x1280", "213", "no", "0"},
	} {
		settings := map[string]string{}
		if orig[3] != "" {
			settings["sysui_demo_allowed"] = orig[3]
		}
		f := screenDevice(orig[0], orig[1], orig[2], settings)
		a := newTestAndroid(t, f)
		run := func(args ...string) string {
			var o, e bytes.Buffer
			if code := (&app{out: &o, err: &e, plat: a, getenv: a.Getenv}).run(append([]string{"clean-screen"}, args...)); code != 0 {
				t.Fatalf("%s %v: exit %d: %s", name, args, code, e.String())
			}
			return o.String()
		}
		now := func() string {
			v, err := a.currentScreen()
			if err != nil {
				t.Fatal(err)
			}
			return strings.Join(v, ",")
		}
		before := now()
		run("--size", "1080x2340", "--density", "400", "--theme", "dark")
		if got := now(); got != "1080x2340,400,yes,1" {
			t.Fatalf("%s applied: %s", name, got)
		}
		run("--theme", "light", "--clock", "0930") // a second run must not overwrite the saved originals
		run("--reset", "--json")
		if got := now(); got != before {
			t.Errorf("%s: restored %s, want %s", name, got, before)
		}
		if _, ok := settings[savedScreenKey]; ok {
			t.Errorf("%s: saved values left on device", name)
		}
		if err := a.ResetScreen(); err == nil {
			t.Errorf("%s: second reset should fail", name)
		}
	}
}

func TestCleanScreenRejectsBadInput(t *testing.T) {
	f := &fakeExec{}
	a := newTestAndroid(t, f)
	for _, args := range [][]string{{"--size", "10"}, {"--density", "-1"}, {"--theme", "blue"}, {"--clock", "2460"}, {"--reset", "--theme", "dark"}, {"--reset", "--json", "--theme", "dark"}, {"extra"}} {
		var o, e bytes.Buffer
		if code := (&app{out: &o, err: &e, plat: a, getenv: a.Getenv}).run(append([]string{"clean-screen"}, args...)); code == 0 {
			t.Errorf("%v accepted", args)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("device touched: %v", f.calls)
	}
}
