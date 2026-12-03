package winapi

import (
	"sync"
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
	inCP       uint32
	outCP      uint32
	mode       uint32
	modeHandle syscall.Handle
	modeValid  bool
	cpChanged  bool
	vtOn       bool
}

var (
	consoleMu    sync.Mutex
	savedConsole *consoleState
)

// EnableConsole 在 stdout 或 stderr 指向控制台时把控制台代码页切到 UTF-8，
// 并在 stdout 指向控制台时开启 VT 转义。返回值表示 ANSI 颜色是否可用。
// 调用方应在退出前调用 RestoreConsole。
func EnableConsole() bool {
	return enableConsole(stdHandle(stdOutHandle), stdHandle(stdErrHandle))
}

// enableConsole 是 EnableConsole 的可测试实现：out/err 为已解析的真实句柄。
func enableConsole(stdout, stderr syscall.Handle) bool {
	stdoutConsole := isConsole(stdout)
	stderrConsole := isConsole(stderr)
	if !stdoutConsole && !stderrConsole {
		return false
	}
	consoleMu.Lock()
	defer consoleMu.Unlock()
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
	if st.inCP != cpUTF8 || st.outCP != cpUTF8 {
		st.cpChanged = true
		procSetConsoleCP.Call(cpUTF8)
		procSetConsoleOutputCP.Call(cpUTF8)
	}

	if stdoutConsole {
		h := stdout
		var mode uint32
		if r, _, _ := procGetConsoleMode.Call(uintptr(h), uintptr(unsafe.Pointer(&mode))); r != 0 {
			st.mode = mode
			st.modeHandle = h
			st.modeValid = true
			const flags = enableProcessedOutput | enableWrapAtEOL | enableVirtualTerminalProcessing
			if r2, _, _ := procSetConsoleMode.Call(uintptr(h), uintptr(mode|flags)); r2 != 0 {
				st.vtOn = true
			}
		}
	}
	savedConsole = st
	return st.vtOn
}

// RestoreConsole 恢复 EnableConsole 之前的控制台代码页与输出模式。可重复调用。
func RestoreConsole() {
	consoleMu.Lock()
	defer consoleMu.Unlock()
	if savedConsole == nil {
		return
	}
	if savedConsole.modeValid {
		procSetConsoleMode.Call(uintptr(savedConsole.modeHandle), uintptr(savedConsole.mode))
	}
	if savedConsole.cpChanged {
		procSetConsoleCP.Call(uintptr(savedConsole.inCP))
		procSetConsoleOutputCP.Call(uintptr(savedConsole.outCP))
	}
	savedConsole = nil
}

func isConsole(h syscall.Handle) bool {
	if h == 0 || h == syscall.InvalidHandle {
		return false
	}
	var mode uint32
	r, _, _ := procGetConsoleMode.Call(uintptr(h), uintptr(unsafe.Pointer(&mode)))
	return r != 0
}

const (
	stdOutHandle = ^uintptr(10) // (DWORD)-11
	stdErrHandle = ^uintptr(11) // (DWORD)-12
)

func stdHandle(which uintptr) syscall.Handle {
	h, _, _ := procGetStdHandle.Call(which)
	return syscall.Handle(h)
}
