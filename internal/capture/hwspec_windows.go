//go:build windows

package capture

import (
	"os"
	"strings"
	"syscall"
	"unsafe"
)

var (
	modKernel32              = syscall.NewLazyDLL("kernel32.dll")
	procGlobalMemoryStatusEx = modKernel32.NewProc("GlobalMemoryStatusEx")

	modAdvapi32           = syscall.NewLazyDLL("advapi32.dll")
	procRegOpenKeyExW     = modAdvapi32.NewProc("RegOpenKeyExW")
	procRegQueryValueExW  = modAdvapi32.NewProc("RegQueryValueExW")
	procRegCloseKey       = modAdvapi32.NewProc("RegCloseKey")
)

const (
	hkeyLocalMachine = uintptr(0x80000002)
	keyQueryValue    = 0x0001
)

type memoryStatusEx struct {
	dwLength                uint32
	dwMemoryLoad            uint32
	ullTotalPhys            uint64
	ullAvailPhys            uint64
	ullTotalPageFile        uint64
	ullAvailPageFile        uint64
	ullTotalVirtual         uint64
	ullAvailVirtual         uint64
	ullAvailExtendedVirtual uint64
}

func readOSHardwareInfo() (cpuModel string, totalRAMBytes uint64) {
	// 1. Read exact physical RAM directly from Win32 GlobalMemoryStatusEx (zero subprocesses)
	var mem memoryStatusEx
	mem.dwLength = uint32(unsafe.Sizeof(mem))
	r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&mem)))
	if r != 0 {
		totalRAMBytes = mem.ullTotalPhys
	}

	// 2. Read CPU Brand Name directly from HKLM\HARDWARE\DESCRIPTION\System\CentralProcessor\0
	subKey, _ := syscall.UTF16PtrFromString(`HARDWARE\DESCRIPTION\System\CentralProcessor\0`)
	var hKey uintptr
	ret, _, _ := procRegOpenKeyExW.Call(
		hkeyLocalMachine,
		uintptr(unsafe.Pointer(subKey)),
		0,
		keyQueryValue,
		uintptr(unsafe.Pointer(&hKey)),
	)
	if ret == 0 && hKey != 0 {
		defer procRegCloseKey.Call(hKey)
		valName, _ := syscall.UTF16PtrFromString("ProcessorNameString")
		buf := make([]uint16, 128)
		bufBytes := uint32(len(buf) * 2)
		qRet, _, _ := procRegQueryValueExW.Call(
			hKey,
			uintptr(unsafe.Pointer(valName)),
			0,
			0,
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&bufBytes)),
		)
		if qRet == 0 {
			cpuModel = strings.TrimSpace(syscall.UTF16ToString(buf))
		}
	}

	if cpuModel == "" {
		cpuModel = strings.TrimSpace(os.Getenv("PROCESSOR_IDENTIFIER"))
	}
	return cpuModel, totalRAMBytes
}
