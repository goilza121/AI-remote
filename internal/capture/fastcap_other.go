//go:build !windows

package capture

import (
	"fmt"
	"image"

	"github.com/kbinani/screenshot"
)

func fastOSCaptureDisplay(idx int, dst *image.RGBA) (*image.RGBA, error) {
	n := screenshot.NumActiveDisplays()
	if n <= 0 {
		return nil, fmt.Errorf("no physical display available")
	}
	if idx < 0 || idx >= n {
		idx = 0
	}
	bounds := screenshot.GetDisplayBounds(idx)
	return screenshot.CaptureRect(bounds)
}
