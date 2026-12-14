package capture_test

import (
	"encoding/binary"
	"image"
	"image/color"
	"testing"

	"github.com/goilza121/AI-remote/internal/capture"
)

func TestEvaluateHardwareSpec_60vs30FPS(t *testing.T) {
	const gb = 1024 * 1024 * 1024

	// 1. Capable machine: 8 Cores, 16 GB RAM, 8.5 ms capture -> must select 60 FPS
	highSpec := capture.EvaluateHardwareSpec("AMD Ryzen 7", 8, 16*gb, 8.5)
	if !highSpec.Capable60FPS || highSpec.RecommendedFPS != 60 || highSpec.MaxAllowedFPS != 60 {
		t.Fatalf("expected 60 FPS on 8-core 16GB machine, got %+v", highSpec)
	}

	// 2. Low-core machine: 2 Cores, 8 GB RAM -> must cap at 30 FPS
	lowCPU := capture.EvaluateHardwareSpec("Intel Dual-Core", 2, 8*gb, 10.0)
	if lowCPU.Capable60FPS || lowCPU.RecommendedFPS != 30 || lowCPU.MaxAllowedFPS != 30 {
		t.Fatalf("expected 30 FPS on 2-core machine, got %+v", lowCPU)
	}

	// 3. Low-RAM machine: 4 Cores, 4 GB RAM -> must cap at 30 FPS
	lowRAM := capture.EvaluateHardwareSpec("Intel i3", 4, 4*gb, 10.0)
	if lowRAM.Capable60FPS || lowRAM.RecommendedFPS != 30 || lowRAM.MaxAllowedFPS != 30 {
		t.Fatalf("expected 30 FPS on 4GB RAM machine, got %+v", lowRAM)
	}

	// 4. Slow capture benchmark (> 34 ms/frame): 8 Cores, 16 GB RAM, 48 ms capture -> must cap at 30 FPS
	slowGPU := capture.EvaluateHardwareSpec("Legacy Display Adapter", 8, 16*gb, 48.0)
	if slowGPU.Capable60FPS || slowGPU.RecommendedFPS != 30 || slowGPU.MaxAllowedFPS != 30 {
		t.Fatalf("expected 30 FPS when capture benchmark is too slow (48ms), got %+v", slowGPU)
	}
}

func TestDeltaTracker_KeyframeAndDirtyPatch(t *testing.T) {
	dt := capture.NewDeltaTracker()

	frame1 := image.NewRGBA(image.Rect(0, 0, 640, 360))
	for i := 0; i < len(frame1.Pix); i += 4 {
		frame1.Pix[i] = 20
		frame1.Pix[i+1] = 30
		frame1.Pix[i+2] = 40
		frame1.Pix[i+3] = 255
	}

	// First frame must be a Full Keyframe (0xA1)
	job1 := dt.PrepareJob(frame1, 70)
	if job1 == nil || job1.IsDelta {
		t.Fatalf("expected initial full keyframe job, got %+v", job1)
	}
	pkt1, err := job1.Encode()
	if err != nil || pkt1[0] != capture.FrameMagicFull {
		t.Fatalf("expected 0xA1 full packet, err=%v", err)
	}

	// Identical frame immediately afterwards must be skipped (nil job = zero CPU wasted)
	jobStatic := dt.PrepareJob(frame1, 70)
	if jobStatic != nil {
		t.Fatalf("expected nil job on static unchanged screen, got %+v", jobStatic)
	}

	// Small cursor movement at (200, 150) -> must emit compact 0xA2 Delta Patch!
	frame2 := image.NewRGBA(image.Rect(0, 0, 640, 360))
	copy(frame2.Pix, frame1.Pix)
	frame2.SetRGBA(205, 155, color.RGBA{R: 255, G: 255, B: 255, A: 255})

	job2 := dt.PrepareJob(frame2, 70)
	if job2 == nil || !job2.IsDelta {
		t.Fatalf("expected delta patch job for small cursor change, got %+v", job2)
	}
	pkt2, err := job2.Encode()
	if err != nil || pkt2[0] != capture.FrameMagicDelta {
		t.Fatalf("expected 0xA2 delta packet, err=%v", err)
	}

	rw := int(binary.BigEndian.Uint16(pkt2[9:11]))
	rh := int(binary.BigEndian.Uint16(pkt2[11:13]))
	if rw > 64 || rh > 64 {
		t.Fatalf("expected tight dirty patch <= 64x64, got %dx%d", rw, rh)
	}
}
