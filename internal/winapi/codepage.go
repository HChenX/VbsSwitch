package winapi

import (
	"syscall"
	"unicode/utf16"
	"unsafe"
)

var (
	kernel32                = syscall.NewLazyDLL("kernel32.dll")
	procMultiByteToWideChar = kernel32.NewProc("MultiByteToWideChar")
	procGetOEMCP            = kernel32.NewProc("GetOEMCP")
	procGetACP              = kernel32.NewProc("GetACP")
)

const (
	cpUTF8 = 65001

	// MB_ERR_INVALID_CHARS：让 MultiByteToWideChar 对非法字节序列失败，而不是替换成 U+FFFD。
	mbErrInvalidChars = 0x00000008

	// 部分代码页不支持 MB_ERR_INVALID_CHARS，此时 API 返回 ERROR_INVALID_FLAGS。
	errorInvalidFlags = 1004
	errorInvalidParam = 87
)

// DecodeOEM 把子进程输出（控制台程序默认按 OEM 代码页输出）转成 Go 字符串。
//
// 顺序：严格 OEM -> 严格 UTF-8 -> 严格 ANSI -> 宽松 OEM/ANSI -> 原样返回。
// 优先 OEM 是因为 bcdedit、mountvol 等控制台程序按 OEM 代码页输出；
// UTF-8 仅用于 pwsh 这类原生 UTF-8 输出。全部严格解码失败时，才用替换字符兜底，避免直接返回非法字节。
func DecodeOEM(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	for _, cp := range []uint32{oemCP(), cpUTF8, acp()} {
		if s, ok := decodeStrict(cp, b); ok {
			return s
		}
	}
	for _, cp := range []uint32{oemCP(), acp()} {
		s, ok, _ := convert(cp, 0, b)
		if ok {
			return s
		}
	}
	return string(b)
}

func oemCP() uint32 {
	r, _, _ := procGetOEMCP.Call()
	if r == 0 {
		return cpUTF8
	}
	return uint32(r)
}

func acp() uint32 {
	r, _, _ := procGetACP.Call()
	if r == 0 {
		return cpUTF8
	}
	return uint32(r)
}

func decodeStrict(cp uint32, b []byte) (string, bool) {
	s, ok, unsupportedFlag := convert(cp, mbErrInvalidChars, b)
	if ok {
		return s, true
	}
	if unsupportedFlag {
		s, ok, _ := convert(cp, 0, b)
		return s, ok
	}
	return "", false
}

// convert 用指定代码页解码；第三个返回值表示「该代码页不支持 MB_ERR_INVALID_CHARS」。
func convert(cp, flags uint32, b []byte) (string, bool, bool) {
	if len(b) == 0 {
		return "", true, false
	}
	n, _, errno := procMultiByteToWideChar.Call(
		uintptr(cp), uintptr(flags),
		uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)),
		0, 0)
	if n == 0 {
		return "", false, flags != 0 && flagUnsupported(errno)
	}
	buf := make([]uint16, int(n))
	got, _, errno := procMultiByteToWideChar.Call(
		uintptr(cp), uintptr(flags),
		uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)),
		uintptr(unsafe.Pointer(&buf[0])), n)
	if got == 0 {
		return "", false, flags != 0 && flagUnsupported(errno)
	}
	return string(utf16.Decode(buf[:int(got)])), true, false
}

func flagUnsupported(errno error) bool {
	e, ok := errno.(syscall.Errno)
	if !ok {
		return false
	}
	return uintptr(e) == errorInvalidFlags || uintptr(e) == errorInvalidParam
}
