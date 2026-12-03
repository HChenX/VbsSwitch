package winapi

import (
	"fmt"
	"unsafe"
)

var procGetFirmwareType = kernel32.NewProc("GetFirmwareType")

// Firmware 返回固件类型："UEFI" / "BIOS"。
// 注意：GetFirmwareType(BOOL) 的结果通过出参返回，不是函数返回值。
// 读取失败或类型未知时返回错误，调用方不得把它静默当成“非 UEFI”。
func Firmware() (string, error) {
	var ft uint32
	r, _, errno := procGetFirmwareType.Call(uintptr(unsafe.Pointer(&ft)))
	if r == 0 {
		return "", fmt.Errorf("GetFirmwareType 调用失败: %v", errno)
	}
	switch ft {
	case 1:
		return "BIOS", nil
	case 2:
		return "UEFI", nil
	}
	return "", fmt.Errorf("无法识别固件类型: %d", ft)
}
