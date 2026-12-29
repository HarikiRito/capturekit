package run

// Instructions returns the agent-readable command reference.
func Instructions() string {
	return `capture run - replay a recipe: drive an app step by step, save one annotated screenshot per step

  capture run <recipe.json> --out <folder>     folder must be new or empty; nothing is overwritten
    --only <step-id>   save only that step's image, then stop (earlier steps still run, without images)
    --font <f.ttf>     label font (default: DejaVu Sans Bold or Arial Bold, whichever exists)
    --json             print the result to stdout as well
  capture run <recipe.json> --dry-run          check the recipe only; no device needed
Exit 0 ok, 1 failure (stderr says which step and why), 2 usage. Progress goes to stderr.

Needs what sim and annotate need. Pick the device first: capture sim [--platform ios] boot | connect.
SECURITY: services and exec run any command with your rights. Only run recipes you trust.

Recipe
  {
    "name": "demo-app",
    "platform": "ios",                          ios | android
    "app": {"id": "com.example.app",
            "path": "${APP_PATH}",              optional: install first
            "fresh": true},                     optional: WIPES the app's data before installing
                                                (the iOS Keychain survives: clear pre-filled fields yourself)
    "cropTop": 62,                              optional: cut off the status bar
    "services": [{"name": "mock", "run": ["bun", "server.mjs"], "ready": "http://127.0.0.1:8080"}],
    "steps": [
      {"id": "01-login", "title": "Sign in",
       "do": [{"launch": true},
              {"type": {"into": {"text": "Enter your email"}, "value": "demo@example.com"}},
              {"tap": {"text": "LOGIN"}},
              {"wait": {"text": "Welcome"}}],
       "shot": {"boxes": [{"row": "Site", "label": "Choose a site", "labelPos": "below"}]}}
    ]
  }
  Unknown fields are errors. Relative paths and commands resolve from the recipe's folder.
  Every coordinate (cropTop, pad, point, rect) is in screen units as printed by "capture sim ui", not
  screenshot pixels, so a recipe also works on a phone with another pixel density.

Actions (one per entry)
  {"launch": true} {"stop": true}
  {"tap": TARGET}                               waits until the target is there and has stopped moving
  {"tap": TARGET, "optional": true, "timeout": "3s"}   for dialogs that only sometimes appear
  {"tap": TARGET, "until": TARGET}              taps again every 3s until the second target shows; for taps that
                                                a system dialog may swallow (iOS sheets can be missing from ui)
  {"type": {"into": TARGET, "value": "text"}}   taps the field, then types
  {"key": "40"} {"swipe": "up"}                 as in capture sim
  {"wait": TARGET} {"waitGone": TARGET}         until it appears / disappears
  {"sleep": "2s"}                               only when there is nothing to wait for
  {"exec": ["curl", "-sf", "http://127.0.0.1:8080/pause"]}   argument list, no shell; must exit 0
  "timeout" works on tap, type, wait and waitGone; default 15s.

Targets (exactly one field)
  {"text": "LOGIN"}        element whose text or label is exactly this, case-sensitive
  {"row": "Site"}          smallest tappable element around that text, e.g. a settings row
  {"below": "Password:"}   nearest tappable element under that text, e.g. a field with a label
  {"point": [220, 300]}    tap only
  {"rect": [10, 20, 80, 40]}   x,y,w,h; for things that are not in "capture sim ui"
  Several matches are an error: use row, below or coordinates.

Boxes
  A target, or "from" and "to" for everything between two targets, plus
  "label", "labelPos" and "color" (as in capture annotate) and "pad" (default 4).
  Positions are read before and after the screenshot; it is retaken if something moved.

${NAME}
  Filled from the environment in app.path, services, type.value and exec. Never write secrets in a recipe.
  Progress, errors and result.json show ${NAME}, not the value. NOT covered: screenshots, and whatever a
  service or command prints into logs/.

Services
  Started in order, ready when the URL gives any HTTP answer, always stopped at the end (also on failure or
  Ctrl-C). It is an error if something already answers there, or if a service exits during the run.

Output folder
  <step-id>.png          annotated image
  raw/<step-id>.png      plain screenshot, plus the annotate manifest <step-id>.json
  result.json            {recipe, platform, app, captureVersion, ok, startedAt, ms, error,
                          steps: [{id, title, status: ok|failed|not-run, image, ms, error}]}
  logs/                  output of services and exec
  failure.png/.txt       the screen and its elements when a step failed; the run stops there
`
}
