//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const createNoWindowFlag = 0x08000000

// terminateOtherInstances ensures no stale background/tray v0.3.0 ai-remote*.exe process keeps holding port 7080.
func terminateOtherInstances(port int) {
	myPID := os.Getpid()
	filter := fmt.Sprintf("PID ne %d", myPID)

	names := map[string]bool{
		"ai-remote.exe":               true,
		"ai-remote-windows-amd64.exe": true,
	}
	if exe, err := os.Executable(); err == nil {
		names[filepath.Base(exe)] = true
	}

	for imgName := range names {
		cmd := exec.Command("taskkill", "/F", "/FI", filter, "/IM", imgName)
		cmd.SysProcAttr = &syscall.SysProcAttr{
			HideWindow:    true,
			CreationFlags: createNoWindowFlag,
		}
		_ = cmd.Run()
	}

	// Also inspect who is LISTENING on the target port (in case user renamed the downloaded .exe e.g. "ai-remote-windows-amd64 (1).exe")
	ns := exec.Command("netstat", "-ano", "-p", "TCP")
	ns.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindowFlag,
	}
	out, err := ns.Output()
	if err != nil {
		return
	}
	portSuffix := fmt.Sprintf(":%d", port)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		// Proto LocalAddr ForeignAddr State PID
		if len(fields) >= 5 && strings.EqualFold(fields[3], "LISTENING") && strings.HasSuffix(fields[1], portSuffix) {
			pid, pErr := strconv.Atoi(fields[4])
			if pErr == nil && pid > 4 && pid != myPID && isAIRemoteProcess(pid) {
				killCmd := exec.Command("taskkill", "/F", "/PID", strconv.Itoa(pid))
				killCmd.SysProcAttr = &syscall.SysProcAttr{
					HideWindow:    true,
					CreationFlags: createNoWindowFlag,
				}
				_ = killCmd.Run()
			}
		}
	}
}

// isAIRemoteProcess verifies via tasklist that a PID actually belongs to an AI-Remote executable
// so we never accidentally terminate an unrelated server or application listening on port 7080.
func isAIRemoteProcess(pid int) bool {
	cmd := exec.Command("tasklist", "/FI", fmt.Sprintf("PID eq %d", pid), "/FO", "CSV", "/NH")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindowFlag,
	}
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	line := strings.ToLower(strings.TrimSpace(string(out)))
	// Expected CSV format: "ai-remote-windows-amd64 (1).exe","1234",...
	if idx := strings.Index(line, ","); idx > 0 {
		img := strings.Trim(line[:idx], "\" ")
		return strings.Contains(img, "ai-remote")
	}
	return false
}
