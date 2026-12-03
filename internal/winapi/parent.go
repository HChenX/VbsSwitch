package winapi

import (
	"os"
	"syscall"
	"unsafe"
)

var (
	procCreateToolhelp32Snapshot = kernel32.NewProc("CreateToolhelp32Snapshot")
	procProcess32FirstW          = kernel32.NewProc("Process32FirstW")
	procProcess32NextW           = kernel32.NewProc("Process32NextW")
)

const th32csSnapProcess = 0x00000002

type processEntry32 struct {
	Size            uint32
	CntUsage        uint32
	ProcessID       uint32
	DefaultHeapID   uintptr
	ModuleID        uint32
	CntThreads      uint32
	ParentProcessID uint32
	PriClassBase    int32
	Flags           uint32
	ExeFile         [260]uint16
}

// ParentProcess 返回当前进程的父进程 ID 与映像名（尽力而为）。
func ParentProcess() (uint32, string) {
	snap, _, _ := procCreateToolhelp32Snapshot.Call(th32csSnapProcess, 0)
	if snap == 0 || snap == ^uintptr(0) {
		return 0, ""
	}
	defer syscall.CloseHandle(syscall.Handle(snap))

	self := uint32(os.Getpid())
	parent := uint32(0)
	pe := processEntry32{Size: uint32(unsafe.Sizeof(processEntry32{}))}
	r, _, _ := procProcess32FirstW.Call(snap, uintptr(unsafe.Pointer(&pe)))
	for r != 0 {
		if pe.ProcessID == self {
			parent = pe.ParentProcessID
			break
		}
		pe.Size = uint32(unsafe.Sizeof(processEntry32{}))
		r, _, _ = procProcess32NextW.Call(snap, uintptr(unsafe.Pointer(&pe)))
	}
	if parent == 0 {
		return 0, ""
	}
	pe = processEntry32{Size: uint32(unsafe.Sizeof(processEntry32{}))}
	r, _, _ = procProcess32FirstW.Call(snap, uintptr(unsafe.Pointer(&pe)))
	for r != 0 {
		if pe.ProcessID == parent {
			return parent, syscall.UTF16ToString(pe.ExeFile[:])
		}
		pe.Size = uint32(unsafe.Sizeof(processEntry32{}))
		r, _, _ = procProcess32NextW.Call(snap, uintptr(unsafe.Pointer(&pe)))
	}
	return parent, ""
}
