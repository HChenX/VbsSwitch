package winapi

import (
	"syscall"
	"unsafe"
)

var (
	procGetStdHandle       = kernel32.NewProc("GetStdHandle")
	procGetConsoleMode     = kernel32.NewProc("GetConsoleMode")
	procSetConsoleMode     = kernel32.NewProc("SetConsoleMode")
	procGetConsoleCP       = kernel32.NewProc("GetConsoleCP")
	procGetConsoleOutputCP = kernel32.NewProc("GetConsoleOutputCP")
	procSetConsoleCP       = kernel32.NewProc("SetConsoleCP")
	procSetConsoleOutputCP = kernel32.NewProc("SetConsoleOutputCP")
)

const (
	enableProcessedOutput           = 0x0001
	enableWrapAtEOL                 = 0x0002
	enableVirtualTerminalProcessing = 0x0004
)

type consoleState struct {
	inCP  uint32
	outCP uint32
	vtOn  bool
}

var savedConsole *consoleState

// EnableConsole 在 stdout 指向控制台时把控制台代码页切到 UTF-8 并开启 VT 转义。
// 返回值表示 ANSI 颜色是否可用。调用方应在退出前调用 RestoreConsole。
func EnableConsole() bool {
	if !StdoutIsConsole() {
		return false
	}
	if savedConsole != nil {
		return savedConsole.vtOn
	}
	st := &consoleState{}
	if r, _, _ := procGetConsoleCP.Call(); r != 0 {
		st.inCP = uint32(r)
	}
	if r, _, _ := procGetConsoleOutputCP.Call(); r != 0 {
		st.outCP = uint32(r)
	}
	procSetConsoleCP.Call(65001)
	procSetConsoleOutputCP.Call(65001)

	h := stdoutHandle()
	if h != 0 && h != syscall.InvalidHandle {
		var mode uint32
		r, _, _ := procGetConsoleMode.Call(uintptr(h), uintptr(unsafe.Pointer(&mode)))
		if r != 0 {
			const flags = enableProcessedOutput | enableWrapAtEOL | enableVirtualTerminalProcessing
			if r2, _, _ := procSetConsoleMode.Call(uintptr(h), uintptr(mode|flags)); r2 != 0 {
				st.vtOn = true
			}
		}
	}
	savedConsole = st
	return st.vtOn
}

// RestoreConsole 恢复 EnableConsole 之前的控制台代码页。
func RestoreConsole() {
	if savedConsole == nil {
		return
	}
	procSetConsoleCP.Call(uintptr(savedConsole.inCP))
	procSetConsoleOutputCP.Call(uintptr(savedConsole.outCP))
	savedConsole = nil
}

// StdoutIsConsole 判断 stdout 是否指向真实控制台（重定向到文件时为 false）。
func StdoutIsConsole() bool {
	h := stdoutHandle()
	if h == 0 || h == syscall.InvalidHandle {
		return false
	}
	var mode uint32
	r, _, _ := procGetConsoleMode.Call(uintptr(h), uintptr(unsafe.Pointer(&mode)))
	return r != 0
}

func stdoutHandle() syscall.Handle {
	const stdOutputHandle = ^uintptr(10) // (DWORD)-11
	h, _, _ := procGetStdHandle.Call(stdOutputHandle)
	return syscall.Handle(h)
}
