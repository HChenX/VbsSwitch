package winapi

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	advapi32             = syscall.NewLazyDLL("advapi32.dll")
	procRegOpenKeyExW    = advapi32.NewProc("RegOpenKeyExW")
	procRegCreateKeyExW  = advapi32.NewProc("RegCreateKeyExW")
	procRegQueryValueExW = advapi32.NewProc("RegQueryValueExW")
	procRegSetValueExW   = advapi32.NewProc("RegSetValueExW")
	procRegDeleteValueW  = advapi32.NewProc("RegDeleteValueW")
	procRegDeleteKeyW    = advapi32.NewProc("RegDeleteKeyW")
	procRegCloseKey      = advapi32.NewProc("RegCloseKey")
	procRegEnumValueW    = advapi32.NewProc("RegEnumValueW")
)

// 注册表常量（winreg.h）
const (
	HKEY_LOCAL_MACHINE = 0x80000002

	KEY_READ  = 0x20019
	KEY_WRITE = 0x20006

	REG_SZ        = 1
	REG_EXPAND_SZ = 2
	REG_DWORD     = 4

	ERROR_SUCCESS             = 0
	ERROR_FILE_NOT_FOUND      = 2
	ERROR_MORE_DATA           = 234
	ERROR_NO_MORE_ITEMS       = 259
	ERROR_INSUFFICIENT_BUFFER = 122
)

// Value 表示一个注册表值是否存在及其原始数据。
type Value struct {
	Exists bool
	Type   uint32
	Data   []byte
}

// Dword 在值是 REG_DWORD 时返回其数值。
func (v Value) Dword() (uint32, bool) {
	if !v.Exists || v.Type != REG_DWORD || len(v.Data) < 4 {
		return 0, false
	}
	return uint32(v.Data[0]) | uint32(v.Data[1])<<8 | uint32(v.Data[2])<<16 | uint32(v.Data[3])<<24, true
}

// Str 在值是字符串类型时返回其内容。
func (v Value) Str() (string, bool) {
	if !v.Exists || (v.Type != REG_SZ && v.Type != REG_EXPAND_SZ) || len(v.Data) < 2 {
		return "", false
	}
	var u []uint16
	for i := 0; i+1 < len(v.Data); i += 2 {
		c := uint16(v.Data[i]) | uint16(v.Data[i+1])<<8
		if c == 0 {
			break
		}
		u = append(u, c)
	}
	return syscall.UTF16ToString(u), true
}

func openKey(path string, access uint32, create bool) (uintptr, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var h uintptr
	if create {
		var disp uint32
		ret, _, _ := procRegCreateKeyExW.Call(
			HKEY_LOCAL_MACHINE, uintptr(unsafe.Pointer(p)), 0, 0, 0,
			uintptr(access), 0, uintptr(unsafe.Pointer(&h)), uintptr(unsafe.Pointer(&disp)))
		if ret != ERROR_SUCCESS {
			return 0, fmt.Errorf("RegCreateKeyEx(%s) = %d", path, ret)
		}
		return h, nil
	}
	ret, _, _ := procRegOpenKeyExW.Call(
		HKEY_LOCAL_MACHINE, uintptr(unsafe.Pointer(p)), 0, uintptr(access), uintptr(unsafe.Pointer(&h)))
	if ret == ERROR_FILE_NOT_FOUND {
		return 0, errNotFound
	}
	if ret != ERROR_SUCCESS {
		return 0, fmt.Errorf("RegOpenKeyEx(%s) = %d", path, ret)
	}
	return h, nil
}

type notFoundError struct{}

func (notFoundError) Error() string { return "registry: not found" }

var errNotFound error = notFoundError{}

// IsNotFound 判断错误是否是「键不存在」。
func IsNotFound(err error) bool { return err == errNotFound }

// HKLMKeyExists 判断 HKLM 下的路径是否存在。
func HKLMKeyExists(path string) (bool, error) {
	h, err := openKey(path, KEY_READ, false)
	if err != nil {
		if IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	procRegCloseKey.Call(h)
	return true, nil
}

// HKLMRead 读取 HKLM 下的一个值。键或值不存在时返回 Exists=false 而不是错误。
func HKLMRead(path, name string) (Value, error) {
	h, err := openKey(path, KEY_READ, false)
	if err != nil {
		if IsNotFound(err) {
			return Value{}, nil
		}
		return Value{}, err
	}
	defer procRegCloseKey.Call(h)

	np, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return Value{}, err
	}
	var typ uint32
	size := uint32(512)
	buf := make([]byte, size)
	for {
		ret, _, _ := procRegQueryValueExW.Call(
			h, uintptr(unsafe.Pointer(np)), 0,
			uintptr(unsafe.Pointer(&typ)),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
		switch ret {
		case ERROR_SUCCESS:
			return Value{Exists: true, Type: typ, Data: buf[:size]}, nil
		case ERROR_FILE_NOT_FOUND:
			return Value{}, nil
		case ERROR_MORE_DATA, ERROR_INSUFFICIENT_BUFFER:
			if size <= uint32(len(buf)) {
				size = uint32(len(buf)) * 2
			}
			buf = make([]byte, size)
		default:
			return Value{}, fmt.Errorf("RegQueryValueEx(%s\\%s) = %d", path, name, ret)
		}
	}
}

// HKLMWriteDword 写 REG_DWORD，键不存在时创建。
func HKLMWriteDword(path, name string, v uint32) error {
	h, err := openKey(path, KEY_WRITE, true)
	if err != nil {
		return err
	}
	defer procRegCloseKey.Call(h)
	np, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	d := v
	ret, _, _ := procRegSetValueExW.Call(
		h, uintptr(unsafe.Pointer(np)), 0, REG_DWORD,
		uintptr(unsafe.Pointer(&d)), 4)
	if ret != ERROR_SUCCESS {
		return fmt.Errorf("RegSetValueEx(%s\\%s, dword %d) = %d", path, name, v, ret)
	}
	return nil
}

// HKLMDeleteValue 删除一个值；不存在视为成功。
func HKLMDeleteValue(path, name string) error {
	h, err := openKey(path, KEY_WRITE, false)
	if err != nil {
		if IsNotFound(err) {
			return nil
		}
		return err
	}
	defer procRegCloseKey.Call(h)
	np, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	ret, _, _ := procRegDeleteValueW.Call(h, uintptr(unsafe.Pointer(np)))
	if ret != ERROR_SUCCESS && ret != ERROR_FILE_NOT_FOUND {
		return fmt.Errorf("RegDeleteValue(%s\\%s) = %d", path, name, ret)
	}
	return nil
}

// HKLMDeleteKey 删除 HKLM 下的一个键（不含子键）；不存在视为成功。
func HKLMDeleteKey(path string) error {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	ret, _, _ := procRegDeleteKeyW.Call(HKEY_LOCAL_MACHINE, uintptr(unsafe.Pointer(p)))
	if ret != ERROR_SUCCESS && ret != ERROR_FILE_NOT_FOUND {
		return fmt.Errorf("RegDeleteKey(%s) = %d", path, ret)
	}
	return nil
}

// HKLMEnumValueNames 列出键下的全部值名。
func HKLMEnumValueNames(path string) ([]string, error) {
	h, err := openKey(path, KEY_READ, false)
	if err != nil {
		if IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	defer procRegCloseKey.Call(h)

	var names []string
	var i uint32
	for {
		buf := make([]uint16, 256)
		n := uint32(len(buf))
		ret, _, _ := procRegEnumValueW.Call(
			h, uintptr(i), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)),
			0, 0, 0, 0)
		switch ret {
		case ERROR_NO_MORE_ITEMS, ERROR_FILE_NOT_FOUND:
			return names, nil
		case ERROR_MORE_DATA, ERROR_INSUFFICIENT_BUFFER:
			buf2 := make([]uint16, n+1)
			n = uint32(len(buf2))
			ret2, _, _ := procRegEnumValueW.Call(
				h, uintptr(i), uintptr(unsafe.Pointer(&buf2[0])), uintptr(unsafe.Pointer(&n)),
				0, 0, 0, 0)
			if ret2 != ERROR_SUCCESS {
				return names, fmt.Errorf("RegEnumValue(%s, %d) = %d", path, i, ret2)
			}
			names = append(names, syscall.UTF16ToString(buf2[:n]))
		case ERROR_SUCCESS:
			names = append(names, syscall.UTF16ToString(buf[:n]))
		default:
			return names, fmt.Errorf("RegEnumValue(%s, %d) = %d", path, i, ret)
		}
		i++
	}
}
