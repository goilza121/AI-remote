//go:build !windows

package terminal

import "os/exec"

func hideConsoleWindow(cmd *exec.Cmd) {}
