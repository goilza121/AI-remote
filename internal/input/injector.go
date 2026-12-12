package input

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	"github.com/goilza121/AI-remote/internal/capture"
	"github.com/goilza121/AI-remote/internal/protocol"
)

// Injector dispatches remote mouse, keyboard, and clipboard events to the native OS and virtual desktop state.
type Injector struct {
	captureEngine *capture.Engine
	hasXdotool    bool
	clipboardBuf  string
}

// NewInjector constructs an OS input injector tied to the capture engine.
func NewInjector(capEng *capture.Engine) *Injector {
	_, err := exec.LookPath("xdotool")
	return &Injector{
		captureEngine: capEng,
		hasXdotool:    err == nil,
	}
}

// MoveMouse moves the cursor to normalized [0..1] display coordinates.
func (inj *Injector) MoveMouse(ev protocol.MouseMoveEvent) {
	inj.captureEngine.Virtual().RecordVirtualMouse(ev.X, ev.Y, "", "move")
	displays, mode := inj.captureEngine.Displays()
	if mode != "native" || len(displays) == 0 {
		return
	}
	idx := ev.DisplayIndex
	if idx < 0 || idx >= len(displays) {
		idx = 0
	}
	px := int(ev.X * float64(displays[idx].Width))
	py := int(ev.Y * float64(displays[idx].Height))

	if runtime.GOOS == "linux" && inj.hasXdotool && os.Getenv("DISPLAY") != "" {
		_ = exec.Command("xdotool", "mousemove", strconv.Itoa(px), strconv.Itoa(py)).Run()
	} else if runtime.GOOS == "windows" {
		ps := fmt.Sprintf(`Add-Type -AssemblyName System.Windows.Forms; [System.Windows.Forms.Cursor]::Position = New-Object System.Drawing.Point(%d,%d)`, px, py)
		_ = exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", ps).Start()
	}
}

// MouseButton injects mouse click, press, or release events.
func (inj *Injector) MouseButton(ev protocol.MouseButtonEvent) {
	inj.captureEngine.Virtual().RecordVirtualMouse(ev.X, ev.Y, ev.Button, ev.Action)
	_, mode := inj.captureEngine.Displays()
	if mode != "native" {
		return
	}
	if runtime.GOOS == "linux" && inj.hasXdotool && os.Getenv("DISPLAY") != "" {
		btn := "1"
		switch ev.Button {
		case "middle":
			btn = "2"
		case "right":
			btn = "3"
		}
		switch ev.Action {
		case "down":
			_ = exec.Command("xdotool", "mousedown", btn).Run()
		case "up":
			_ = exec.Command("xdotool", "mouseup", btn).Run()
		case "dblclick":
			_ = exec.Command("xdotool", "click", "--repeat", "2", btn).Run()
		default:
			_ = exec.Command("xdotool", "click", btn).Run()
		}
	}
}

// MouseScroll injects mouse wheel movement.
func (inj *Injector) MouseScroll(ev protocol.MouseScrollEvent) {
	_, mode := inj.captureEngine.Displays()
	if mode != "native" {
		return
	}
	if runtime.GOOS == "linux" && inj.hasXdotool && os.Getenv("DISPLAY") != "" {
		btn := "5"
		if ev.DeltaY < 0 {
			btn = "4"
		}
		_ = exec.Command("xdotool", "click", btn).Run()
	}
}

// Key injects keyboard input events.
func (inj *Injector) Key(ev protocol.KeyEvent) {
	inj.captureEngine.Virtual().RecordVirtualKey(ev.Key, ev.Action)
	_, mode := inj.captureEngine.Displays()
	if mode != "native" {
		return
	}
	if runtime.GOOS == "linux" && inj.hasXdotool && os.Getenv("DISPLAY") != "" && ev.Action != "up" {
		xkey := mapBrowserKeyToX11(ev.Key)
		if xkey != "" {
			_ = exec.Command("xdotool", "key", xkey).Run()
		} else if len([]rune(ev.Key)) == 1 {
			_ = exec.Command("xdotool", "type", "--delay", "0", ev.Key).Run()
		}
	}
}

// SetClipboard writes text to the host clipboard (and in-memory sync buffer).
func (inj *Injector) SetClipboard(text string) {
	inj.clipboardBuf = text
	if runtime.GOOS == "linux" && os.Getenv("DISPLAY") != "" {
		if path, err := exec.LookPath("xclip"); err == nil {
			cmd := exec.Command(path, "-selection", "clipboard")
			cmd.Stdin = strings.NewReader(text)
			_ = cmd.Run()
		}
	} else if runtime.GOOS == "darwin" {
		cmd := exec.Command("pbcopy")
		cmd.Stdin = strings.NewReader(text)
		_ = cmd.Run()
	} else if runtime.GOOS == "windows" {
		cmd := exec.Command("clip")
		cmd.Stdin = strings.NewReader(text)
		_ = cmd.Run()
	}
}

// GetClipboard returns the last synchronized clipboard string.
func (inj *Injector) GetClipboard() string {
	return inj.clipboardBuf
}

func mapBrowserKeyToX11(key string) string {
	switch key {
	case "Enter":
		return "Return"
	case "Backspace":
		return "BackSpace"
	case "Tab":
		return "Tab"
	case "Escape":
		return "Escape"
	case "ArrowUp":
		return "Up"
	case "ArrowDown":
		return "Down"
	case "ArrowLeft":
		return "Left"
	case "ArrowRight":
		return "Right"
	case "Delete":
		return "Delete"
	case "Home":
		return "Home"
	case "End":
		return "End"
	case "PageUp":
		return "Page_Up"
	case "PageDown":
		return "Page_Down"
	case " ":
		return "space"
	default:
		return ""
	}
}
