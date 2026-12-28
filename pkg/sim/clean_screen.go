package sim

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// savedScreenKey is the device setting holding the original display values as "size,density,night,demoAllowed".
// It lives on the device so a reset works from any host, state file or adb server.
const savedScreenKey = "capturekit_saved_screen"

// CleanScreenOpts configures Platform.CleanScreen; zero values leave that setting alone.
type CleanScreenOpts struct {
	Size    string // WxH
	Density int
	Theme   string // dark|light
	Clock   string // hhmm
}

var (
	sizeRE  = regexp.MustCompile(`^[1-9]\d*x[1-9]\d*$`)
	clockRE = regexp.MustCompile(`^([01]\d|2[0-3])[0-5]\d$`)
)

func (a *app) cleanScreen(args []string) error {
	f := a.flags("clean-screen")
	var o CleanScreenOpts
	f.fs.StringVar(&o.Size, "size", "", "screen size WxH in pixels")
	f.fs.IntVar(&o.Density, "density", 0, "screen density in dpi")
	f.fs.StringVar(&o.Theme, "theme", "", "dark|light")
	f.fs.StringVar(&o.Clock, "clock", "1000", "status bar time, hhmm")
	reset := f.fs.Bool("reset", false, "restore the values from before the first clean-screen")
	if err := f.parse(args); err != nil {
		return err
	}
	if len(f.pos) > 0 || (*reset && o != CleanScreenOpts{Clock: "1000"}) {
		return errUsage
	}
	if *reset {
		if err := a.plat.ResetScreen(); err != nil {
			return err
		}
		return a.ok(f, "screen restored", nil)
	}
	switch {
	case o.Size != "" && !sizeRE.MatchString(o.Size):
		return fmt.Errorf("--size must be WxH, got %q", o.Size)
	case o.Density < 0:
		return errors.New("--density must be > 0")
	case o.Theme != "" && o.Theme != "dark" && o.Theme != "light":
		return fmt.Errorf("--theme must be dark or light, got %q", o.Theme)
	case !clockRE.MatchString(o.Clock):
		return fmt.Errorf("--clock must be hhmm, got %q", o.Clock)
	}
	if err := a.plat.CleanScreen(o); err != nil {
		return err
	}
	return a.ok(f, "clean screen on (undo: capture sim clean-screen --reset)", nil)
}

func (a *Android) shells(cmds ...string) error {
	for _, c := range cmds {
		if _, err := a.Shell(c); err != nil {
			return err
		}
	}
	return nil
}

// CleanScreen saves the current display values once, then applies o and a fixed status bar (SystemUI demo mode).
func (a *Android) CleanScreen(o CleanScreenOpts) error {
	saved, err := a.savedScreen()
	if err != nil {
		return err
	}
	if saved == nil {
		if saved, err = a.currentScreen(); err != nil {
			return err
		}
		if err := a.shells("settings put global " + savedScreenKey + " " + strings.Join(saved, ",")); err != nil {
			return err
		}
	}
	var cmds []string
	if o.Size != "" {
		cmds = append(cmds, "wm size "+o.Size)
	}
	if o.Density > 0 {
		cmds = append(cmds, "wm density "+strconv.Itoa(o.Density))
	}
	if o.Theme != "" {
		cmds = append(cmds, "cmd uimode night "+map[string]string{"dark": "yes", "light": "no"}[o.Theme])
	}
	if err := a.shells(append(cmds, "settings put global sysui_demo_allowed 1")...); err != nil {
		return err
	}
	if len(cmds) > 0 {
		a.Sleep(2500 * time.Millisecond) // the status bar restarts and would drop demo mode
	}
	return a.shells(demo("enter"), demo("clock -e hhmm "+o.Clock), demo("battery -e level 100 -e plugged false"),
		demo("notifications -e visible false"), demo("network -e wifi show -e level 4 -e fully true"))
}

// ResetScreen leaves demo mode and restores the values saved by CleanScreen.
func (a *Android) ResetScreen() error {
	s, err := a.savedScreen()
	if err != nil {
		return err
	}
	if s == nil {
		return errors.New("nothing to restore: clean-screen was not used on this device")
	}
	allowed := "settings put global sysui_demo_allowed " + s[3]
	if s[3] == "null" {
		allowed = "settings delete global sysui_demo_allowed"
	}
	return a.shells(demo("exit"), "wm size "+s[0], "wm density "+s[1], "cmd uimode night "+s[2], allowed,
		"settings delete global "+savedScreenKey)
}

func demo(command string) string {
	return "am broadcast -a com.android.systemui.demo -e command " + command
}

// savedScreen returns nil when nothing is saved.
func (a *Android) savedScreen() ([]string, error) {
	out, err := a.Shell("settings get global " + savedScreenKey)
	if err != nil {
		return nil, err
	}
	out = strings.TrimSpace(out)
	if out == "null" || out == "" {
		return nil, nil
	}
	s := strings.Split(out, ",")
	if len(s) != 4 {
		return nil, fmt.Errorf("device setting %s is damaged: %q", savedScreenKey, out)
	}
	return s, nil
}

// currentScreen reads size, density, night mode and demo permission in savedScreenKey order.
func (a *Android) currentScreen() ([]string, error) {
	var vals []string
	for _, cmd := range []string{"wm size", "wm density", "cmd uimode night", "settings get global sysui_demo_allowed"} {
		out, err := a.Shell(cmd)
		if err != nil {
			return nil, err
		}
		v := strings.TrimSpace(out)
		if strings.HasPrefix(cmd, "wm ") {
			// "Physical size: ..." plus "Override size: ..." when overridden
			if _, after, ok := strings.Cut(v, "Override "); ok {
				v = after
			} else {
				v = ": reset"
			}
		}
		v = strings.TrimSpace(v[strings.LastIndex(v, ":")+1:])
		if v == "" || strings.ContainsAny(v, ", \n") {
			return nil, fmt.Errorf("cannot read current value of %q: %q", cmd, out)
		}
		vals = append(vals, v)
	}
	return vals, nil
}
