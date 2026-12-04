package winapi

import (
	"syscall"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

var (
	kernel32                = syscall.NewLazyDLL("kernel32.dll")
	user32                  = syscall.NewLazyDLL("user32.dll")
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

// DecodeOEM 解码控制台程序（bcdedit、mountvol）的输出。
// 顺序：严格 OEM -> 严格 ANSI -> 宽松 OEM -> 宽松 ANSI -> 原样返回。
// 控制台程序按 OEM 代码页输出，因此不能让 UTF-8 猜测抢先（否则中文会被误解为 GBK 乱码）。
func DecodeOEM(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	for _, cp := range []uint32{oemCP(), acp()} {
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

// DecodeUTF8 解码声明为 UTF-8 的输出（Windows PowerShell/pwsh）。非法 UTF-8 时回退到 OEM/ANSI，避免直接丢弃内容。
func DecodeUTF8(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if utf8.Valid(b) {
		return string(b)
	}
	return DecodeOEM(b)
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
