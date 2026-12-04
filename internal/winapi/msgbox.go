package winapi

import (
	"syscall"
	"unsafe"
)

var procMessageBoxW = user32.NewProc("MessageBoxW")

// MessageBox 的按钮与图标常量（WinUser.h）。
const (
	MBOK              = 0x00000000
	MBIconWarning     = 0x00000030
	MBIconInformation = 0x00000040
	MBSetForeground   = 0x00010000
	MBTopMost         = 0x00040000
)

// MessageBox 显示一个模态消息框。hwnd 为 0 表示没有父窗口。
// 返回用户点击的按钮 ID；调用失败时返回 0。
func MessageBox(title, text string, flags uint32) int {
	t, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return 0
	}
	b, err := syscall.UTF16PtrFromString(text)
	if err != nil {
		return 0
	}
	r, _, _ := procMessageBoxW.Call(0, uintptr(unsafe.Pointer(b)), uintptr(unsafe.Pointer(t)), uintptr(flags))
	return int(r)
}
