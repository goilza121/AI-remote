//go:build !windows

package input

func nativeWinMoveMouse(px, py int)                       {}
func nativeWinMouseButton(px, py int, btn, action string) {}
func nativeWinMouseScroll(dx, dy int)                     {}
func nativeWinKey(key, action string)                     {}
func nativeWinSetClipboard(text string)                   {}
