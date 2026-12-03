package winapi

import (
	"errors"
	"syscall"
	"unsafe"
)

var procGetSystemDirectoryW = kernel32.NewProc("GetSystemDirectoryW")

// SystemDirectory 返回 %SystemRoot%\System32 的绝对路径。
func SystemDirectory() (string, error) {
	n, _, _ := procGetSystemDirectoryW.Call(0, 0)
	if n == 0 {
		return "", errors.New("GetSystemDirectoryW 失败")
	}
	buf := make([]uint16, int(n)+1)
	got, _, _ := procGetSystemDirectoryW.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if got == 0 || got >= uintptr(len(buf)) {
		return "", errors.New("GetSystemDirectoryW 返回异常")
	}
	return syscall.UTF16ToString(buf[:int(got)]), nil
}
