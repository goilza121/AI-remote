//go:build windows

package input

import (
	"syscall"
	"unicode/utf16"
	"unsafe"
)

var (
	user32               = syscall.NewLazyDLL("user32.dll")
	kernel32             = syscall.NewLazyDLL("kernel32.dll")
	procSetCursorPos     = user32.NewProc("SetCursorPos")
	procMouseEvent       = user32.NewProc("mouse_event")
	procKeybdEvent       = user32.NewProc("keybd_event")
	procSendInput        = user32.NewProc("SendInput")
	procOpenClipboard    = user32.NewProc("OpenClipboard")
	procCloseClipboard   = user32.NewProc("CloseClipboard")
	procEmptyClipboard   = user32.NewProc("EmptyClipboard")
	procSetClipboardData = user32.NewProc("SetClipboardData")
	procGlobalAlloc      = kernel32.NewProc("GlobalAlloc")
	procGlobalLock       = kernel32.NewProc("GlobalLock")
	procGlobalUnlock     = kernel32.NewProc("GlobalUnlock")
)

const (
	mouseEventLeftDown   = 0x0002
	mouseEventLeftUp     = 0x0004
	mouseEventRightDown  = 0x0008
	mouseEventRightUp    = 0x0010
	mouseEventMiddleDown = 0x0020
	mouseEventMiddleUp   = 0x0040
	mouseEventWheel      = 0x0800
	mouseEventHWheel     = 0x01000
	wheelDelta           = 120

	inputKeyboard     = 1
	keyEventKeyUp     = 0x0002
	keyEventUnicode   = 0x0004
	cfUnicodeText     = 13
	gmemMoveable      = 0x0002
)

// KEYBDINPUT padded to full 40-byte Win32 INPUT union size on amd64 (type uint32 + pad 4B + union 32B)
type winKeyboardInput struct {
	inputType uint32
	_pad0     uint32
	wVk       uint16
	wScan     uint16
	dwFlags   uint32
	time      uint32
	_pad1     uint32
	dwExtra   uintptr
	_unionPad [8]byte
}

func nativeWinMoveMouse(px, py int) {
	_, _, _ = procSetCursorPos.Call(uintptr(px), uintptr(py))
}

func nativeWinMouseButton(px, py int, button, action string) {
	_, _, _ = procSetCursorPos.Call(uintptr(px), uintptr(py))

	var downFlag, upFlag uintptr
	switch button {
	case "right":
		downFlag, upFlag = mouseEventRightDown, mouseEventRightUp
	case "middle":
		downFlag, upFlag = mouseEventMiddleDown, mouseEventMiddleUp
	default:
		downFlag, upFlag = mouseEventLeftDown, mouseEventLeftUp
	}

	switch action {
	case "down":
		_, _, _ = procMouseEvent.Call(downFlag, 0, 0, 0, 0)
	case "up":
		_, _, _ = procMouseEvent.Call(upFlag, 0, 0, 0, 0)
	case "dblclick":
		_, _, _ = procMouseEvent.Call(downFlag, 0, 0, 0, 0)
		_, _, _ = procMouseEvent.Call(upFlag, 0, 0, 0, 0)
		_, _, _ = procMouseEvent.Call(downFlag, 0, 0, 0, 0)
		_, _, _ = procMouseEvent.Call(upFlag, 0, 0, 0, 0)
	default:
		_, _, _ = procMouseEvent.Call(downFlag, 0, 0, 0, 0)
		_, _, _ = procMouseEvent.Call(upFlag, 0, 0, 0, 0)
	}
}

func nativeWinMouseScroll(deltaX, deltaY int) {
	if deltaY != 0 {
		// Browser/Fyne deltaY > 0 means scroll down -> Win32 negative wheel movement
		amount := int32(-deltaY * wheelDelta)
		_, _, _ = procMouseEvent.Call(mouseEventWheel, 0, 0, uintptr(uint32(amount)), 0)
	}
	if deltaX != 0 {
		amount := int32(deltaX * wheelDelta)
		_, _, _ = procMouseEvent.Call(mouseEventHWheel, 0, 0, uintptr(uint32(amount)), 0)
	}
}

func nativeWinKey(key, action string) {
	if action == "up" {
		if vk := mapKeyToWinVK(key); vk != 0 {
			_, _, _ = procKeybdEvent.Call(uintptr(vk), 0, keyEventKeyUp, 0)
		} else if vk := mapASCIIHotkeyToVK(key); vk != 0 {
			_, _, _ = procKeybdEvent.Call(uintptr(vk), 0, keyEventKeyUp, 0)
		}
		return
	}

	// Special keys, modifiers (Ctrl/Alt/Shift/Win), and F1-F12
	if vk := mapKeyToWinVK(key); vk != 0 {
		_, _, _ = procKeybdEvent.Call(uintptr(vk), 0, 0, 0)
		if action != "down-hold" {
			_, _, _ = procKeybdEvent.Call(uintptr(vk), 0, keyEventKeyUp, 0)
		}
		return
	}

	// Modifier combo hotkey (e.g. Ctrl+C / Ctrl+V / Win+R sent with action="down-hold")
	if action == "down-hold" {
		if vk := mapASCIIHotkeyToVK(key); vk != 0 {
			_, _, _ = procKeybdEvent.Call(uintptr(vk), 0, 0, 0)
			return
		}
	}

	// Printable Unicode characters (supports both English & Thai characters directly!)
	runes := []rune(key)
	if len(runes) == 1 {
		u16s := utf16.Encode(runes)
		for _, codeUnit := range u16s {
			events := [2]winKeyboardInput{
				{
					inputType: inputKeyboard,
					wScan:     codeUnit,
					dwFlags:   keyEventUnicode,
				},
				{
					inputType: inputKeyboard,
					wScan:     codeUnit,
					dwFlags:   keyEventUnicode | keyEventKeyUp,
				},
			}
			_, _, _ = procSendInput.Call(
				2,
				uintptr(unsafe.Pointer(&events[0])),
				unsafe.Sizeof(events[0]),
			)
		}
	}
}

func nativeWinSetClipboard(text string) {
	u16 := utf16.Encode([]rune(text + "\x00"))
	byteLen := uintptr(len(u16) * 2)

	r, _, _ := procOpenClipboard.Call(0)
	if r == 0 {
		return
	}
	defer procCloseClipboard.Call()

	_, _, _ = procEmptyClipboard.Call()
	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, byteLen)
	if hMem == 0 {
		return
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		return
	}
	dst := unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), len(u16))
	copy(dst, u16)
	_, _, _ = procGlobalUnlock.Call(hMem)
	_, _, _ = procSetClipboardData.Call(cfUnicodeText, hMem)
}

func mapASCIIHotkeyToVK(key string) uint16 {
	if len(key) != 1 {
		return 0
	}
	c := key[0]
	if c >= 'a' && c <= 'z' {
		return uint16(c - 'a' + 'A') // 0x41..0x5A
	}
	if c >= 'A' && c <= 'Z' {
		return uint16(c)
	}
	if c >= '0' && c <= '9' {
		return uint16(c) // 0x30..0x39
	}
	return 0
}

func mapKeyToWinVK(key string) uint16 {
	switch key {
	case "Enter":
		return 0x0D // VK_RETURN
	case "Backspace":
		return 0x08 // VK_BACK
	case "Tab":
		return 0x09 // VK_TAB
	case "Escape":
		return 0x1B // VK_ESCAPE
	case " ", "Space":
		return 0x20 // VK_SPACE
	case "PageUp":
		return 0x21
	case "PageDown":
		return 0x22
	case "End":
		return 0x23
	case "Home":
		return 0x24
	case "ArrowLeft":
		return 0x25
	case "ArrowUp":
		return 0x26
	case "ArrowRight":
		return 0x27
	case "ArrowDown":
		return 0x28
	case "PrintScreen":
		return 0x2C // VK_SNAPSHOT
	case "Insert":
		return 0x2D // VK_INSERT
	case "Delete":
		return 0x2E // VK_DELETE
	case "CapsLock":
		return 0x14 // VK_CAPITAL
	case "Shift", "ShiftLeft":
		return 0xA0 // VK_LSHIFT
	case "ShiftRight":
		return 0xA1 // VK_RSHIFT
	case "Control", "Ctrl", "ControlLeft":
		return 0xA2 // VK_LCONTROL
	case "ControlRight":
		return 0xA3 // VK_RCONTROL
	case "Alt", "AltLeft":
		return 0xA4 // VK_LMENU
	case "AltRight":
		return 0xA5 // VK_RMENU
	case "Meta", "Super", "Win", "SuperLeft":
		return 0x5B // VK_LWIN
	case "SuperRight":
		return 0x5C // VK_RWIN
	case "F1":
		return 0x70
	case "F2":
		return 0x71
	case "F3":
		return 0x72
	case "F4":
		return 0x73
	case "F5":
		return 0x74
	case "F6":
		return 0x75
	case "F7":
		return 0x76
	case "F8":
		return 0x77
	case "F9":
		return 0x78
	case "F10":
		return 0x79
	case "F11":
		return 0x7A
	case "F12":
		return 0x7B
	default:
		return 0
	}
}
