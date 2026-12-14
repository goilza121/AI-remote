//go:build windows

package capture

import (
	"fmt"
	"image"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/kbinani/screenshot"
)

var (
	modUser32            = syscall.NewLazyDLL("user32.dll")
	modGdi32             = syscall.NewLazyDLL("gdi32.dll")
	procGetDC            = modUser32.NewProc("GetDC")
	procReleaseDC        = modUser32.NewProc("ReleaseDC")
	procCreateCompatDC   = modGdi32.NewProc("CreateCompatibleDC")
	procDeleteDC         = modGdi32.NewProc("DeleteDC")
	procCreateDIBSection = modGdi32.NewProc("CreateDIBSection")
	procSelectObject     = modGdi32.NewProc("SelectObject")
	procDeleteObject     = modGdi32.NewProc("DeleteObject")
	procBitBlt           = modGdi32.NewProc("BitBlt")
)

const (
	biRGB          = 0
	dibRGBColors   = 0
	srccopy        = 0x00CC0020
	captureBltFlag = 0x40000000
)

type bitmapInfoHeader struct {
	biSize          uint32
	biWidth         int32
	biHeight        int32 // negative for top-down DIB
	biPlanes        uint16
	biBitCount      uint16
	biCompression   uint32
	biSizeImage     uint32
	biXPelsPerMeter int32
	biYPelsPerMeter int32
	biClrUsed       uint32
	biClrImportant  uint32
}

type persistentWinDIB struct {
	mu      sync.Mutex
	w, h    int
	hdcMem  uintptr
	hBitmap uintptr
	oldObj  uintptr
	dibPtr  uintptr
}

var winDIBState persistentWinDIB

func (p *persistentWinDIB) ensureSize(hdcScreen uintptr, w, h int) error {
	if p.hdcMem != 0 && p.hBitmap != 0 && p.w == w && p.h == h && p.dibPtr != 0 {
		return nil
	}
	p.releaseLocked()

	hdcMem, _, _ := procCreateCompatDC.Call(hdcScreen)
	if hdcMem == 0 {
		return fmt.Errorf("CreateCompatibleDC failed")
	}

	bmi := bitmapInfoHeader{
		biSize:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		biWidth:       int32(w),
		biHeight:      -int32(h), // top-down
		biPlanes:      1,
		biBitCount:    32,
		biCompression: biRGB,
	}

	var bitsPtr uintptr
	hBmp, _, _ := procCreateDIBSection.Call(
		hdcMem,
		uintptr(unsafe.Pointer(&bmi)),
		dibRGBColors,
		uintptr(unsafe.Pointer(&bitsPtr)),
		0,
		0,
	)
	if hBmp == 0 || bitsPtr == 0 {
		procDeleteDC.Call(hdcMem)
		return fmt.Errorf("CreateDIBSection failed")
	}

	old, _, _ := procSelectObject.Call(hdcMem, hBmp)
	p.w = w
	p.h = h
	p.hdcMem = hdcMem
	p.hBitmap = hBmp
	p.oldObj = old
	p.dibPtr = bitsPtr
	return nil
}

func (p *persistentWinDIB) releaseLocked() {
	if p.hdcMem != 0 && p.oldObj != 0 {
		procSelectObject.Call(p.hdcMem, p.oldObj)
	}
	if p.hBitmap != 0 {
		procDeleteObject.Call(p.hBitmap)
	}
	if p.hdcMem != 0 {
		procDeleteDC.Call(p.hdcMem)
	}
	p.hdcMem, p.hBitmap, p.oldObj, p.dibPtr = 0, 0, 0, 0
	p.w, p.h = 0, 0
}

// fastOSCaptureDisplay reuses a persistent Win32 DIBSection + multi-core BGRA->RGBA swizzle for 60 FPS capture.
func fastOSCaptureDisplay(idx int, dst *image.RGBA) (*image.RGBA, error) {
	n := screenshot.NumActiveDisplays()
	if n <= 0 {
		return nil, fmt.Errorf("no physical display available")
	}
	if idx < 0 || idx >= n {
		idx = 0
	}
	bounds := screenshot.GetDisplayBounds(idx)
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("empty display bounds")
	}

	winDIBState.mu.Lock()
	defer winDIBState.mu.Unlock()

	hdcScreen, _, _ := procGetDC.Call(0)
	if hdcScreen == 0 {
		return screenshot.CaptureRect(bounds)
	}
	defer procReleaseDC.Call(0, hdcScreen)

	if err := winDIBState.ensureSize(hdcScreen, w, h); err != nil {
		return screenshot.CaptureRect(bounds)
	}

	ret, _, _ := procBitBlt.Call(
		winDIBState.hdcMem,
		0, 0,
		uintptr(w), uintptr(h),
		hdcScreen,
		uintptr(bounds.Min.X), uintptr(bounds.Min.Y),
		srccopy,
	)
	if ret == 0 {
		return screenshot.CaptureRect(bounds)
	}

	byteLen := w * h * 4
	if dst == nil || dst.Bounds().Dx() != w || dst.Bounds().Dy() != h || len(dst.Pix) < byteLen {
		dst = image.NewRGBA(image.Rect(0, 0, w, h))
	}

	srcSlice := unsafe.Slice((*byte)(unsafe.Pointer(winDIBState.dibPtr)), byteLen)
	dstPix := dst.Pix[:byteLen]

	// Parallel BGRA -> RGBA conversion across up to 4 CPU cores
	workers := runtime.NumCPU()
	if workers > 4 {
		workers = 4
	} else if workers < 1 {
		workers = 1
	}

	if workers == 1 || byteLen < 256*1024 {
		swizzleBGRAToRGBA(srcSlice, dstPix)
	} else {
		var wg sync.WaitGroup
		chunkPixels := ((w * h) + workers - 1) / workers
		for k := 0; k < workers; k++ {
			startByte := k * chunkPixels * 4
			if startByte >= byteLen {
				break
			}
			endByte := (k + 1) * chunkPixels * 4
			if endByte > byteLen {
				endByte = byteLen
			}
			wg.Add(1)
			go func(s, d []byte) {
				defer wg.Done()
				swizzleBGRAToRGBA(s, d)
			}(srcSlice[startByte:endByte], dstPix[startByte:endByte])
		}
		wg.Wait()
	}

	return dst, nil
}

func swizzleBGRAToRGBA(src, dst []byte) {
	n := len(src) &^ 3
	for i := 0; i < n; i += 4 {
		b := src[i]
		g := src[i+1]
		r := src[i+2]
		dst[i] = r
		dst[i+1] = g
		dst[i+2] = b
		dst[i+3] = 255
	}
}
