package winapi

import "unsafe"

var procGetFirmwareType = kernel32.NewProc("GetFirmwareType")

// Firmware 返回固件类型："UEFI" / "BIOS" / "UNKNOWN"。
// 注意：GetFirmwareType(BOOL) 的结果通过出参返回，不是函数返回值。
func Firmware() string {
	var ft uint32
	r, _, _ := procGetFirmwareType.Call(uintptr(unsafe.Pointer(&ft)))
	if r == 0 {
		return "UNKNOWN"
	}
	switch ft {
	case 1:
		return "BIOS"
	case 2:
		return "UEFI"
	}
	return "UNKNOWN"
}
