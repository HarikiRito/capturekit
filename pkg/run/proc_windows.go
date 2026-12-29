package run

import "os/exec"

func ownGroup(*exec.Cmd) {}

// signalGroup can only kill the process itself: Windows has no SIGTERM or process groups here.
func signalGroup(cmd *exec.Cmd, _ bool) { _ = cmd.Process.Kill() }
