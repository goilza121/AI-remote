package terminal

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/goilza121/AI-remote/internal/protocol"
)

// Execute runs a shell command on the host with a 15-second safety timeout and returns stdout/stderr.
func Execute(req protocol.TermExecRequest) protocol.TermOutputResponse {
	cwd := strings.TrimSpace(req.Cwd)
	if cwd == "" {
		if home, err := os.UserHomeDir(); err == nil {
			cwd = home
		} else {
			cwd, _ = os.Getwd()
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", req.Command)
	} else {
		shell := "/bin/bash"
		if _, err := os.Stat(shell); err != nil {
			shell = "/bin/sh"
		}
		cmd = exec.CommandContext(ctx, shell, "-c", req.Command)
	}
	cmd.Dir = cwd
	hideConsoleWindow(cmd)

	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out

	err := cmd.Run()
	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = 1
			out.WriteString("\n" + err.Error())
		}
	}

	output := out.String()
	if len(output) > 64*1024 {
		output = output[:64*1024] + "\n... [output truncated at 64KB]"
	}

	return protocol.TermOutputResponse{
		Command:  req.Command,
		Output:   output,
		ExitCode: exitCode,
		Cwd:      cwd,
	}
}
