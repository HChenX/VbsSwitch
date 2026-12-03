package winapi

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

// SystemExecutable 返回 System32 下指定系统程序的绝对路径。
// 外部命令一律用绝对路径执行，避免受当前目录/PATH 影响。
func SystemExecutable(name string) (string, error) {
	dir, err := SystemDirectory()
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, name)
	st, err := os.Stat(p)
	if err != nil {
		return "", fmt.Errorf("系统程序 %s 不可用: %w", p, err)
	}
	if st.IsDir() {
		return "", fmt.Errorf("系统程序路径是目录: %s", p)
	}
	return p, nil
}
