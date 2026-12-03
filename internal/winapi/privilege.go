package winapi

import (
	"errors"
	"syscall"
	"unsafe"
)

var (
	shell32                 = syscall.NewLazyDLL("shell32.dll")
	procShellExecuteExW     = shell32.NewProc("ShellExecuteExW")
	procWaitForSingleObject = kernel32.NewProc("WaitForSingleObject")
	procGetExitCodeProcess  = kernel32.NewProc("GetExitCodeProcess")
	procCloseHandle         = kernel32.NewProc("CloseHandle")
	procGetCurrentProcess   = kernel32.NewProc("GetCurrentProcess")
	procOpenProcessToken    = advapi32.NewProc("OpenProcessToken")
	procGetTokenInformation = advapi32.NewProc("GetTokenInformation")

	procConvertSidToStringSidW = advapi32.NewProc("ConvertSidToStringSidW")
	procLocalFree              = kernel32.NewProc("LocalFree")
	procOpenProcess            = kernel32.NewProc("OpenProcess")
	procProcessIdToSessionId   = kernel32.NewProc("ProcessIdToSessionId")
)

const (
	tokenQuery               = 0x0008
	tokenElevationClass      = 20
	tokenIntegrityClass      = 25
	tokenIsAppContainerClass = 29

	// 令牌完整性级别（S-1-16-xxxx）。
	IntegrityLow    = 0x1000
	IntegrityMedium = 0x2000
	IntegrityHigh   = 0x3000
	IntegritySystem = 0x4000
)

// PrivilegeInfo 描述当前进程令牌的提升状态与完整性级别。
type PrivilegeInfo struct {
	Elevated       bool
	AppContainer   bool
	IntegrityLevel uint32
	IntegrityText  string
	IntegritySID   string
}

// Sufficient 判断令牌是否足以访问注册表与 BCD 等受保护资源。
// 仅「属于管理员组」不够：必须是已提升（TokenElevation）且完整性级别至少为 High。
func (p PrivilegeInfo) Sufficient() bool {
	return p.Elevated && p.IntegrityLevel >= IntegrityHigh
}

func (p PrivilegeInfo) String() string {
	elevated := "false"
	if p.Elevated {
		elevated = "true"
	}
	sid := p.IntegritySID
	if sid == "" {
		sid = "(未知)"
	}
	app := ""
	if p.AppContainer {
		app = " AppContainer=true"
	}
	return "提升=" + elevated + " 完整性=" + p.IntegrityText + " SID=" + sid + app
}

// CurrentPrivilege 查询当前进程令牌的提升状态与完整性级别。
func CurrentPrivilege() PrivilegeInfo {
	info := PrivilegeInfo{IntegrityText: "Unknown"}
	token, err := openCurrentProcessToken()
	if err != nil {
		return info
	}
	defer procCloseHandle.Call(uintptr(token))
	return privilegeFromToken(token)
}

func privilegeFromToken(token syscall.Handle) PrivilegeInfo {
	info := PrivilegeInfo{IntegrityText: "Unknown"}
	info.Elevated = tokenIsElevated(token)
	info.AppContainer = tokenIsAppContainer(token)
	if level, sid, ok := tokenIntegrityValue(token); ok {
		info.IntegrityLevel = level
		info.IntegrityText = integrityText(level)
		info.IntegritySID = sid
	}
	return info
}

func tokenIsAppContainer(token syscall.Handle) bool {
	var v, ret uint32
	r, _, _ := procGetTokenInformation.Call(uintptr(token), tokenIsAppContainerClass,
		uintptr(unsafe.Pointer(&v)), 4, uintptr(unsafe.Pointer(&ret)))
	return r != 0 && v != 0
}

// ProcessPrivilegeInfo 查询指定进程的令牌信息（尽力而为）。
func ProcessPrivilegeInfo(pid uint32) (PrivilegeInfo, error) {
	if pid == 0 {
		return PrivilegeInfo{}, errors.New("无效 PID")
	}
	const processQueryLimited = 0x1000
	ph, _, errno := procOpenProcess.Call(processQueryLimited, 0, uintptr(pid))
	if ph == 0 {
		return PrivilegeInfo{}, errors.New("OpenProcess 失败: " + errno.Error())
	}
	defer procCloseHandle.Call(ph)
	var token syscall.Handle
	r, _, errno := procOpenProcessToken.Call(ph, tokenQuery, uintptr(unsafe.Pointer(&token)))
	if r == 0 {
		return PrivilegeInfo{}, errors.New("OpenProcessToken 失败: " + errno.Error())
	}
	defer procCloseHandle.Call(uintptr(token))
	return privilegeFromToken(token), nil
}

// ProcessSessionID 查询进程所在会话。
func ProcessSessionID(pid uint32) (uint32, error) {
	var sid uint32
	r, _, errno := procProcessIdToSessionId.Call(uintptr(pid), uintptr(unsafe.Pointer(&sid)))
	if r == 0 {
		return 0, errors.New("ProcessIdToSessionId 失败: " + errno.Error())
	}
	return sid, nil
}

func openCurrentProcessToken() (syscall.Handle, error) {
	proc, _, _ := procGetCurrentProcess.Call()
	var token syscall.Handle
	r, _, errno := procOpenProcessToken.Call(proc, tokenQuery, uintptr(unsafe.Pointer(&token)))
	if r == 0 {
		return 0, errors.New("OpenProcessToken 失败: " + errno.Error())
	}
	return token, nil
}

func tokenIsElevated(token syscall.Handle) bool {
	var elevated, ret uint32
	r, _, _ := procGetTokenInformation.Call(uintptr(token), tokenElevationClass,
		uintptr(unsafe.Pointer(&elevated)), 4, uintptr(unsafe.Pointer(&ret)))
	return r != 0 && elevated != 0
}

func tokenIntegrityValue(token syscall.Handle) (uint32, string, bool) {
	// TOKEN_INTEGRITY_LEVEL：SID_AND_ATTRIBUTES { SID*; DWORD Attributes }
	var buf [256]byte
	var ret uint32
	r, _, _ := procGetTokenInformation.Call(uintptr(token), tokenIntegrityClass,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(unsafe.Pointer(&ret)))
	if r == 0 {
		return 0, "", false
	}
	sid := *(*unsafe.Pointer)(unsafe.Pointer(&buf[0]))
	if sid == nil {
		return 0, "", false
	}
	return integrityFromSID(sid)
}

// integrityFromSID 读取 SID 的最后一个子权威作为完整性级别，并生成 SID 字符串。
// SID 布局：Revision(1) + SubAuthorityCount(1) + IdentifierAuthority(6) + SubAuthority[]。
func integrityFromSID(sid unsafe.Pointer) (uint32, string, bool) {
	if sid == nil {
		return 0, "", false
	}
	count := *(*byte)(unsafe.Add(sid, 1))
	if count == 0 {
		return 0, "", false
	}
	level := *(*uint32)(unsafe.Add(sid, uintptr(8+4*(int(count)-1))))

	var sidText string
	var str *uint16
	if r, _, _ := procConvertSidToStringSidW.Call(uintptr(sid), uintptr(unsafe.Pointer(&str))); r != 0 && str != nil {
		sidText = utf16PtrToString(str)
		procLocalFree.Call(uintptr(unsafe.Pointer(str)))
	}
	return level, sidText, true
}

// utf16PtrToString 把以 0 结尾的 UTF-16 字符串转成 Go 字符串。
func utf16PtrToString(p *uint16) string {
	if p == nil {
		return ""
	}
	base := unsafe.Pointer(p)
	n := 0
	for n < 1024 {
		if *(*uint16)(unsafe.Add(base, uintptr(n)*2)) == 0 {
			break
		}
		n++
	}
	return syscall.UTF16ToString(unsafe.Slice(p, n))
}

func integrityText(level uint32) string {
	switch level {
	case IntegrityLow:
		return "Low"
	case IntegrityMedium:
		return "Medium"
	case IntegrityHigh:
		return "High"
	case IntegritySystem:
		return "System"
	}
	return "Unknown"
}

// JoinArgs 按 Windows 命令行规则拼参数。
func JoinArgs(args []string) string {
	out := ""
	for i, a := range args {
		if i > 0 {
			out += " "
		}
		out += syscall.EscapeArg(a)
	}
	return out
}

const (
	seeMaskNoCloseProcess = 0x00000040
	swShowNormal          = 1
	infinite              = 0xFFFFFFFF
)

// shellExecuteInfoW 对应 SHELLEXECUTEINFOW。
type shellExecuteInfoW struct {
	cbSize       uint32
	fMask        uint32
	hwnd         uintptr
	lpVerb       *uint16
	lpFile       *uint16
	lpParameters *uint16
	lpDirectory  *uint16
	nShow        int32
	hInstApp     uintptr
	lpIDList     unsafe.Pointer
	lpClass      *uint16
	hkeyClass    uintptr
	dwHotKey     uint32
	hIcon        uintptr
	hProcess     uintptr
}

// RunElevatedAndWait 以管理员身份重新启动自身，等待子进程结束并返回其退出码。
func RunElevatedAndWait(exe string, args []string) (int, error) {
	verb, err := syscall.UTF16PtrFromString("runas")
	if err != nil {
		return 0, err
	}
	file, err := syscall.UTF16PtrFromString(exe)
	if err != nil {
		return 0, err
	}
	var params *uint16
	if s := JoinArgs(args); s != "" {
		params, err = syscall.UTF16PtrFromString(s)
		if err != nil {
			return 0, err
		}
	}
	sei := shellExecuteInfoW{
		cbSize:       uint32(unsafe.Sizeof(shellExecuteInfoW{})),
		fMask:        seeMaskNoCloseProcess,
		lpVerb:       verb,
		lpFile:       file,
		lpParameters: params,
		nShow:        swShowNormal,
	}
	r, _, errno := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	if r == 0 {
		return 0, errors.New("ShellExecuteExW(runas) 失败: " + errno.Error())
	}
	if sei.hProcess == 0 {
		return 0, errors.New("提权进程未返回句柄，无法等待其结束")
	}
	defer procCloseHandle.Call(sei.hProcess)
	if r, _, _ := procWaitForSingleObject.Call(sei.hProcess, infinite); uint32(r) != 0 {
		return 0, errors.New("等待提权进程结束失败")
	}
	var code uint32
	if r, _, _ := procGetExitCodeProcess.Call(sei.hProcess, uintptr(unsafe.Pointer(&code))); r == 0 {
		return 0, errors.New("读取提权进程退出码失败")
	}
	return int(code), nil
}
