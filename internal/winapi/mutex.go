package winapi

import (
	"errors"
	"syscall"
	"unsafe"
)

var (
	procCreateMutexW = kernel32.NewProc("CreateMutexW")
)

const errorAlreadyExists = 183

// Mutex 是命名互斥体，用于保证同一时间只有一个实例在执行操作。
type Mutex struct {
	handle syscall.Handle
}

// AcquireMutex 创建或打开命名互斥体；already 为 true 表示已有其他实例持有。
func AcquireMutex(name string) (m *Mutex, already bool, err error) {
	p, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, false, err
	}
	r, _, errno := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(p)))
	if r == 0 {
		return nil, false, errors.New("CreateMutexW 失败: " + errno.Error())
	}
	m = &Mutex{handle: syscall.Handle(r)}
	if e, ok := errno.(syscall.Errno); ok && uintptr(e) == errorAlreadyExists {
		// 已存在的互斥体句柄由本进程持有，直接关闭即可；但需保留句柄用于后续 Close。
		return m, true, nil
	}
	return m, false, nil
}

// Close 关闭互斥体句柄。
func (m *Mutex) Close() {
	if m != nil && m.handle != 0 {
		syscall.CloseHandle(m.handle)
		m.handle = 0
	}
}
