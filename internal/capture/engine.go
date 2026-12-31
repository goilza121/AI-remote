package capture

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/goilza121/AI-remote/internal/protocol"
	"github.com/kbinani/screenshot"
)

// VirtualState tracks interactive simulated desktop state when running on a headless VM or test container.
type VirtualState struct {
	mu          sync.Mutex
	CursorX     int
	CursorY     int
	LastClickX  int
	LastClickY  int
	LastButton  string
	ClickCount  int
	TypedBuffer string
	LastKey     string
	ActiveWin   int
}

// Engine captures real OS displays (Windows/Linux/macOS) or falls back cleanly to an interactive Virtual Desktop on headless hosts.
type Engine struct {
	mu       sync.RWMutex
	hostname string
	deviceID string
	virtual  *VirtualState
	forceSim bool
	hwOnce   sync.Once
	hwSpec   protocol.HardwareSpec
	capMu    sync.Mutex
	rawBuf   *image.RGBA
	scaleBuf *image.RGBA
}

// NewEngine creates a screen capture engine.
func NewEngine(deviceID string, hostname string, forceVirtual bool) *Engine {
	return &Engine{
		hostname: hostname,
		deviceID: deviceID,
		forceSim: forceVirtual,
		virtual: &VirtualState{
			CursorX:   640,
			CursorY:   360,
			ActiveWin: 0,
		},
	}
}

// Virtual returns the virtual state tracker so input events also reflect visually in headless/test mode.
func (e *Engine) Virtual() *VirtualState {
	return e.virtual
}

// RecordVirtualMouse updates cursor position and clicks on the virtual canvas.
func (vs *VirtualState) RecordVirtualMouse(normX, normY float64, button, action string) {
	vs.mu.Lock()
	defer vs.mu.Unlock()
	const w, h = 1280, 720
	x := int(normX * float64(w))
	y := int(normY * float64(h))
	if x < 0 {
		x = 0
	} else if x >= w {
		x = w - 1
	}
	if y < 0 {
		y = 0
	} else if y >= h {
		y = h - 1
	}
	vs.CursorX = x
	vs.CursorY = y
	if action == "down" || action == "click" || action == "dblclick" {
		vs.LastClickX = x
		vs.LastClickY = y
		vs.LastButton = button
		vs.ClickCount++
		// Toggle active virtual card if clicked inside left/right panel regions
		if x > 660 {
			vs.ActiveWin = 1
		} else {
			vs.ActiveWin = 0
		}
	}
}

// RecordVirtualKey records keyboard activity on the virtual canvas.
func (vs *VirtualState) RecordVirtualKey(key, action string) {
	if action == "up" {
		return
	}
	vs.mu.Lock()
	defer vs.mu.Unlock()
	vs.LastKey = key
	switch key {
	case "Backspace":
		if len(vs.TypedBuffer) > 0 {
			runes := []rune(vs.TypedBuffer)
			vs.TypedBuffer = string(runes[:len(runes)-1])
		}
	case "Enter":
		vs.TypedBuffer += "\n"
	case "Space", " ":
		vs.TypedBuffer += " "
	default:
		if len([]rune(key)) == 1 {
			vs.TypedBuffer += key
		}
	}
	if len(vs.TypedBuffer) > 220 {
		runes := []rune(vs.TypedBuffer)
		if len(runes) > 180 {
			vs.TypedBuffer = string(runes[len(runes)-180:])
		}
	}
}

// Displays enumerates active displays or returns a 1280x720 virtual display in headless environments.
func (e *Engine) Displays() ([]protocol.DisplayInfo, string) {
	if !e.forceSim && hasDisplayEnvironment() {
		n := safeNumActiveDisplays()
		if n > 0 {
			out := make([]protocol.DisplayInfo, 0, n)
			for i := 0; i < n; i++ {
				b := screenshot.GetDisplayBounds(i)
				out = append(out, protocol.DisplayInfo{
					Index:  i,
					Name:   fmt.Sprintf("Display %d (%dx%d)", i+1, b.Dx(), b.Dy()),
					Width:  b.Dx(),
					Height: b.Dy(),
				})
			}
			return out, "native"
		}
	}

	return []protocol.DisplayInfo{
		{
			Index:  0,
			Name:   "Virtual Desktop 1 (1280x720)",
			Width:  1280,
			Height: 720,
		},
	}, "virtual"
}

func hasDisplayEnvironment() bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return true
	}
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

func safeNumActiveDisplays() (n int) {
	defer func() {
		if recover() != nil {
			n = 0
		}
	}()
	return screenshot.NumActiveDisplays()
}

// CaptureRawRGBA captures a raw RGBA frame (reusing internal buffers) and scales it if maxWidth > 0.
func (e *Engine) CaptureRawRGBA(displayIdx int, maxWidth int) (*image.RGBA, error) {
	e.capMu.Lock()
	defer e.capMu.Unlock()

	var img *image.RGBA
	if !e.forceSim && hasDisplayEnvironment() {
		captured, err := safeCaptureDisplay(displayIdx, e.rawBuf)
		if err == nil && captured != nil {
			e.rawBuf = captured
			img = captured
		}
	}

	if img == nil {
		img = e.renderVirtualDesktop(1280, 720)
	}

	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if maxWidth > 0 && w > maxWidth && maxWidth >= 320 {
		newW := maxWidth
		newH := (h * maxWidth) / w
		e.scaleBuf = resizeBilinearReuse(img, e.scaleBuf, newW, newH)
		return e.scaleBuf, nil
	}
	return img, nil
}

// CaptureJPEG captures a display frame, scales it if maxWidth > 0, and encodes it as a standalone full JPEG.
func (e *Engine) CaptureJPEG(displayIdx int, quality int, maxWidth int) ([]byte, int, int, error) {
	if quality < 25 {
		quality = 25
	} else if quality > 95 {
		quality = 95
	}

	rawImg, err := e.CaptureRawRGBA(displayIdx, maxWidth)
	if err != nil {
		return nil, 0, 0, err
	}
	b := rawImg.Bounds()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, rawImg, &jpeg.Options{Quality: quality}); err != nil {
		return nil, 0, 0, err
	}
	return buf.Bytes(), b.Dx(), b.Dy(), nil
}

func safeCaptureDisplay(idx int, reuse *image.RGBA) (img *image.RGBA, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("display capture panic: %v", r)
		}
	}()
	return fastOSCaptureDisplay(idx, reuse)
}

// resizeBilinearReuse performs fast fixed-point (8-bit weight) multi-core bilinear downscaling
// so desktop text and thin UI strokes stay crisp without nearest-neighbor stair-stepping.
func resizeBilinearReuse(src *image.RGBA, dst *image.RGBA, dstW, dstH int) *image.RGBA {
	if dst == nil || dst.Bounds().Dx() != dstW || dst.Bounds().Dy() != dstH {
		dst = image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	}
	srcB := src.Bounds()
	srcW, srcH := srcB.Dx(), srcB.Dy()
	if srcW <= 1 || srcH <= 1 || dstW <= 0 || dstH <= 0 {
		return dst
	}

	// Precompute X source indices and 8-bit interpolation weights once per frame
	x0Arr := make([]int, dstW)
	x1Arr := make([]int, dstW)
	wxArr := make([]uint32, dstW)
	xScaleFP := uint64((srcW-1)<<16) / uint64(maxInt(dstW-1, 1))
	for x := 0; x < dstW; x++ {
		fp := uint64(x) * xScaleFP
		ix := int(fp >> 16)
		wx := uint32((fp >> 8) & 0xFF)
		ix1 := ix + 1
		if ix1 >= srcW {
			ix1 = srcW - 1
		}
		x0Arr[x] = ix * 4
		x1Arr[x] = ix1 * 4
		wxArr[x] = wx
	}

	yScaleFP := uint64((srcH-1)<<16) / uint64(maxInt(dstH-1, 1))
	srcPix := src.Pix
	dstPix := dst.Pix
	srcStride := src.Stride
	dstStride := dst.Stride

	workers := runtime.NumCPU()
	if workers > 4 {
		workers = 4
	} else if workers < 1 {
		workers = 1
	}

	resizeRows := func(yStart, yEnd int) {
		for y := yStart; y < yEnd; y++ {
			yfp := uint64(y) * yScaleFP
			iy := int(yfp >> 16)
			wy := uint32((yfp >> 8) & 0xFF)
			invWy := 256 - wy
			iy1 := iy + 1
			if iy1 >= srcH {
				iy1 = srcH - 1
			}
			row0 := iy * srcStride
			row1 := iy1 * srcStride
			dstRow := y * dstStride

			for x := 0; x < dstW; x++ {
				wx := wxArr[x]
				invWx := 256 - wx
				w00 := invWx * invWy
				w10 := wx * invWy
				w01 := invWx * wy
				w11 := wx * wy

				i00 := row0 + x0Arr[x]
				i10 := row0 + x1Arr[x]
				i01 := row1 + x0Arr[x]
				i11 := row1 + x1Arr[x]

				di := dstRow + x*4
				dstPix[di] = uint8((uint32(srcPix[i00])*w00 + uint32(srcPix[i10])*w10 + uint32(srcPix[i01])*w01 + uint32(srcPix[i11])*w11) >> 16)
				dstPix[di+1] = uint8((uint32(srcPix[i00+1])*w00 + uint32(srcPix[i10+1])*w10 + uint32(srcPix[i01+1])*w01 + uint32(srcPix[i11+1])*w11) >> 16)
				dstPix[di+2] = uint8((uint32(srcPix[i00+2])*w00 + uint32(srcPix[i10+2])*w10 + uint32(srcPix[i01+2])*w01 + uint32(srcPix[i11+2])*w11) >> 16)
				dstPix[di+3] = 255
			}
		}
	}

	if workers == 1 || dstH < 120 {
		resizeRows(0, dstH)
		return dst
	}

	var wg sync.WaitGroup
	rowsPerWorker := (dstH + workers - 1) / workers
	for k := 0; k < workers; k++ {
		y0 := k * rowsPerWorker
		if y0 >= dstH {
			break
		}
		y1 := y0 + rowsPerWorker
		if y1 > dstH {
			y1 = dstH
		}
		wg.Add(1)
		go func(a, b int) {
			defer wg.Done()
			resizeRows(a, b)
		}(y0, y1)
	}
	wg.Wait()
	return dst
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// renderVirtualDesktop draws a crisp, responsive interactive desktop surface when no X11/Wayland/Win32 monitor is attached.
func (e *Engine) renderVirtualDesktop(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))

	// Deep slate desktop wallpaper
	fillRect(img, 0, 0, w, h, color.RGBA{17, 24, 34, 255})
	// Subtle top bar
	fillRect(img, 0, 0, w, 38, color.RGBA{11, 16, 23, 255})
	fillRect(img, 0, 38, w, 1, color.RGBA{45, 62, 82, 255})

	e.virtual.mu.Lock()
	cx, cy := e.virtual.CursorX, e.virtual.CursorY
	clickX, clickY := e.virtual.LastClickX, e.virtual.LastClickY
	clicks := e.virtual.ClickCount
	btn := e.virtual.LastButton
	typed := e.virtual.TypedBuffer
	lastKey := e.virtual.LastKey
	activeWin := e.virtual.ActiveWin
	e.virtual.mu.Unlock()

	nowStr := time.Now().Format("15:04:05")
	drawText8x8(img, 18, 12, fmt.Sprintf("AI-REMOTE HOST DESKTOP  |  %s (%s/%s)", e.hostname, runtime.GOOS, runtime.GOARCH), color.RGBA{226, 236, 245, 255})
	drawText8x8(img, w-210, 12, "TIME "+nowStr, color.RGBA{125, 211, 252, 255})

	// Window 1: Remote Diagnostic & Input Pad
	win1Border := color.RGBA{56, 78, 104, 255}
	if activeWin == 0 {
		win1Border = color.RGBA{14, 165, 233, 255}
	}
	drawWindow(img, 48, 72, 570, 560, "REMOTE INPUT & KEYBOARD SANDBOX", win1Border)
	drawText8x8(img, 72, 122, "DEVICE ID : "+e.deviceID, color.RGBA{148, 163, 184, 255})
	drawText8x8(img, 72, 144, fmt.Sprintf("CURSOR    : X=%d, Y=%d", cx, cy), color.RGBA{203, 213, 225, 255})
	drawText8x8(img, 72, 166, fmt.Sprintf("CLICKS    : %d (LAST: %s @ %d,%d)", clicks, btn, clickX, clickY), color.RGBA{56, 189, 248, 255})
	drawText8x8(img, 72, 188, fmt.Sprintf("LAST KEY  : %s", lastKey), color.RGBA{52, 211, 153, 255})

	// Interactive text editor area inside Window 1
	fillRect(img, 68, 218, 530, 385, color.RGBA{12, 18, 26, 255})
	drawBorder(img, 68, 218, 530, 385, color.RGBA{41, 55, 74, 255})
	drawText8x8(img, 84, 234, "TYPE FROM CONTROLLER KEYBOARD TO TEST LIVE INPUT:", color.RGBA{100, 116, 139, 255})

	lines := wrapLines(typed, 56)
	for i, ln := range lines {
		if i >= 12 {
			break
		}
		drawText8x8(img, 84, 264+i*22, ln, color.RGBA{241, 245, 249, 255})
	}
	// Blinking caret
	if (time.Now().UnixMilli()/500)%2 == 0 {
		caretLine := len(lines) - 1
		if caretLine < 0 {
			caretLine = 0
		}
		caretCol := 0
		if len(lines) > 0 {
			caretCol = len(lines[caretLine])
		}
		fillRect(img, 84+caretCol*9, 262+caretLine*22, 8, 14, color.RGBA{56, 189, 248, 255})
	}

	// Window 2: System Telemetry & Interactive Target Grid
	win2Border := color.RGBA{56, 78, 104, 255}
	if activeWin == 1 {
		win2Border = color.RGBA{16, 185, 129, 255}
	}
	drawWindow(img, 654, 72, 578, 560, "HOST TELEMETRY & CLICK TARGETS", win2Border)
	drawText8x8(img, 678, 122, "MODE      : HEADLESS VIRTUAL FRAMEBUFFER READY", color.RGBA{52, 211, 153, 255})
	drawText8x8(img, 678, 144, fmt.Sprintf("GOROUTINES: %d   CPUS: %d", runtime.NumGoroutine(), runtime.NumCPU()), color.RGBA{203, 213, 225, 255})
	drawText8x8(img, 678, 166, "CLICK ANY TILE BELOW FROM CONTROLLER:", color.RGBA{148, 163, 184, 255})

	// Interactive 3x2 clickable tiles
	labels := []string{"NETWORK OK", "RELAY READY", "AUDIO SYNC", "FILE ENGINE", "CLIPBOARD", "TERMINAL"}
	for idx, lbl := range labels {
		col := idx % 3
		row := idx / 3
		tx := 678 + col*180
		ty := 204 + row*130
		tw, th := 164, 110

		insideClick := clickX >= tx && clickX <= tx+tw && clickY >= ty && clickY <= ty+th && clicks > 0
		bg := color.RGBA{24, 35, 49, 255}
		bdr := color.RGBA{51, 69, 92, 255}
		if insideClick {
			bg = color.RGBA{16, 82, 112, 255}
			bdr = color.RGBA{56, 189, 248, 255}
		}
		fillRect(img, tx, ty, tw, th, bg)
		drawBorder(img, tx, ty, tw, th, bdr)
		drawText8x8(img, tx+16, ty+46, lbl, color.RGBA{226, 232, 240, 255})
	}

	// Animated live frame pulse bar at bottom of Window 2 so video stream motion is immediately obvious
	barW := 528
	barX, barY := 678, 520
	fillRect(img, barX, barY, barW, 24, color.RGBA{12, 18, 26, 255})
	pos := int((time.Now().UnixMilli() / 12) % int64(barW-64))
	fillRect(img, barX+pos, barY+3, 64, 18, color.RGBA{14, 165, 233, 255})
	drawBorder(img, barX, barY, barW, 24, color.RGBA{45, 62, 82, 255})
	drawText8x8(img, barX, barY+36, "LIVE STREAM HEARTBEAT (LOW-LATENCY BINARY WS)", color.RGBA{148, 163, 184, 255})

	// Bottom dock
	fillRect(img, 0, h-42, w, 42, color.RGBA{11, 16, 23, 255})
	fillRect(img, 0, h-42, w, 1, color.RGBA{45, 62, 82, 255})
	drawText8x8(img, 20, h-25, "AI-REMOTE UNIFIED HOST + CONTROLLER  |  READY FOR LAN & WAN CONNECTIONS", color.RGBA{148, 163, 184, 255})

	// Click ripple indicator
	if clicks > 0 {
		drawCircleOutline(img, clickX, clickY, 14, color.RGBA{56, 189, 248, 255})
	}
	// Draw crisp mouse pointer
	drawCursor(img, cx, cy)

	return img
}

func drawWindow(img *image.RGBA, x, y, w, h int, title string, borderCol color.RGBA) {
	fillRect(img, x, y, w, h, color.RGBA{21, 30, 42, 255})
	fillRect(img, x, y, w, 34, color.RGBA{28, 40, 56, 255})
	drawBorder(img, x, y, w, h, borderCol)
	drawText8x8(img, x+16, y+11, title, color.RGBA{241, 245, 249, 255})
}

func fillRect(img *image.RGBA, x, y, w, h int, c color.RGBA) {
	r := image.Rect(x, y, x+w, y+h).Intersect(img.Bounds())
	if r.Empty() {
		return
	}
	draw.Draw(img, r, &image.Uniform{C: c}, image.Point{}, draw.Src)
}

func drawBorder(img *image.RGBA, x, y, w, h int, c color.RGBA) {
	fillRect(img, x, y, w, 2, c)
	fillRect(img, x, y+h-2, w, 2, c)
	fillRect(img, x, y, 2, h, c)
	fillRect(img, x+w-2, y, 2, h, c)
}

func drawCircleOutline(img *image.RGBA, cx, cy, radius int, c color.RGBA) {
	for dy := -radius; dy <= radius; dy++ {
		for dx := -radius; dx <= radius; dx++ {
			d2 := dx*dx + dy*dy
			if d2 >= (radius-2)*(radius-2) && d2 <= radius*radius {
				px, py := cx+dx, cy+dy
				if image.Pt(px, py).In(img.Bounds()) {
					img.SetRGBA(px, py, c)
				}
			}
		}
	}
}

func drawCursor(img *image.RGBA, x, y int) {
	outline := color.RGBA{15, 23, 42, 255}
	fill := color.RGBA{255, 255, 255, 255}
	for dy := 0; dy < 18; dy++ {
		width := (dy * 2) / 3
		if dy > 12 {
			width = 18 - dy
		}
		for dx := 0; dx <= width; dx++ {
			px, py := x+dx, y+dy
			if !image.Pt(px, py).In(img.Bounds()) {
				continue
			}
			if dx == 0 || dx == width || dy == 17 {
				img.SetRGBA(px, py, outline)
			} else {
				img.SetRGBA(px, py, fill)
			}
		}
	}
}

func wrapLines(s string, maxCols int) []string {
	if s == "" {
		return nil
	}
	var lines []string
	var cur []rune
	for _, r := range s {
		if r == '\n' {
			lines = append(lines, string(cur))
			cur = nil
			continue
		}
		cur = append(cur, r)
		if len(cur) >= maxCols {
			lines = append(lines, string(cur))
			cur = nil
		}
	}
	lines = append(lines, string(cur))
	return lines
}
