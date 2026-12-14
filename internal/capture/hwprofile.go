package capture

import (
	"fmt"
	"math"
	"runtime"
	"time"

	"github.com/goilza121/AI-remote/internal/protocol"
)

const (
	minCoresFor60FPS = 4
	minRAMGBFor60FPS = 5.5  // 6 GB / 8 GB machines report ~5.7 - 7.8 GB usable physical RAM
	maxBenchMs60FPS  = 34.0 // raw single-frame capture must stay fast enough for parallel + delta 60 FPS pipeline
)

// EvaluateHardwareSpec inspects the Host machine's CPU, physical RAM, and live capture speed
// to automatically decide whether this machine runs at 60 FPS or caps at 30 FPS.
func EvaluateHardwareSpec(cpuModel string, cores int, totalRAMBytes uint64, benchFrameMs float64) protocol.HardwareSpec {
	if cores <= 0 {
		cores = runtime.NumCPU()
	}
	if cpuModel == "" {
		cpuModel = fmt.Sprintf("%s/%s Processor", runtime.GOOS, runtime.GOARCH)
	}

	ramGB := float64(totalRAMBytes) / (1024 * 1024 * 1024)
	ramGB = math.Round(ramGB*10) / 10
	benchFrameMs = math.Round(benchFrameMs*10) / 10

	// If OS couldn't report physical RAM (0), rely on CPU cores + live capture benchmark
	ramPass := ramGB >= minRAMGBFor60FPS || totalRAMBytes == 0
	coresPass := cores >= minCoresFor60FPS
	benchPass := benchFrameMs <= 0 || benchFrameMs <= maxBenchMs60FPS

	capable60 := coresPass && ramPass && benchPass

	spec := protocol.HardwareSpec{
		CPUModel:         cpuModel,
		CPUCores:         cores,
		TotalRAMGB:       ramGB,
		BenchmarkFrameMs: benchFrameMs,
		Capable60FPS:     capable60,
	}

	if capable60 {
		spec.RecommendedFPS = 60
		spec.MaxAllowedFPS = 60
		if ramGB > 0 {
			spec.TierSummary = fmt.Sprintf("สเปกรองรับ 60 FPS (%d Cores / RAM %.1f GB)", cores, ramGB)
		} else {
			spec.TierSummary = fmt.Sprintf("สเปกรองรับ 60 FPS (%d Cores)", cores)
		}
	} else {
		spec.RecommendedFPS = 30
		spec.MaxAllowedFPS = 30
		if ramGB > 0 {
			spec.TierSummary = fmt.Sprintf("โหมดเสถียร 30 FPS (%d Cores / RAM %.1f GB)", cores, ramGB)
		} else {
			spec.TierSummary = fmt.Sprintf("โหมดเสถียร 30 FPS (%d Cores)", cores)
		}
	}

	return spec
}

// DetectHardwareProfile runs once and caches the Host's hardware spec and capture benchmark.
func (e *Engine) HardwareProfile() protocol.HardwareSpec {
	e.hwOnce.Do(func() {
		cpuModel, ramBytes := readOSHardwareInfo()
		cores := runtime.NumCPU()

		// Run a quick 2-frame warm-up + capture benchmark
		_, _ = e.CaptureRawRGBA(0, 1280)
		t0 := time.Now()
		const samples = 2
		for i := 0; i < samples; i++ {
			_, _ = e.CaptureRawRGBA(0, 1280)
		}
		avgMs := float64(time.Since(t0).Microseconds()) / 1000.0 / float64(samples)

		e.hwSpec = EvaluateHardwareSpec(cpuModel, cores, ramBytes, avgMs)
	})
	return e.hwSpec
}
