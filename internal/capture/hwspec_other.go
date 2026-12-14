//go:build !windows

package capture

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
)

func readOSHardwareInfo() (cpuModel string, totalRAMBytes uint64) {
	if runtime.GOOS == "linux" {
		if data, err := os.ReadFile("/proc/cpuinfo"); err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				if strings.HasPrefix(line, "model name") {
					if parts := strings.SplitN(line, ":", 2); len(parts) == 2 {
						cpuModel = strings.TrimSpace(parts[1])
						break
					}
				}
			}
		}
		if data, err := os.ReadFile("/proc/meminfo"); err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				if strings.HasPrefix(line, "MemTotal:") {
					fields := strings.Fields(line)
					if len(fields) >= 2 {
						if kb, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
							totalRAMBytes = kb * 1024
						}
					}
					break
				}
			}
		}
		return cpuModel, totalRAMBytes
	}

	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("sysctl", "-n", "machdep.cpu.brand_string").Output(); err == nil {
			cpuModel = strings.TrimSpace(string(out))
		}
		if out, err := exec.Command("sysctl", "-n", "hw.memsize").Output(); err == nil {
			if b, pErr := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64); pErr == nil {
				totalRAMBytes = b
			}
		}
	}

	return cpuModel, totalRAMBytes
}
