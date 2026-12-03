package state

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"vbsswitch/internal/bcd"
	"vbsswitch/internal/logx"
	"vbsswitch/internal/winapi"
)

// 设备保护相关注册表路径。
const (
	KeyDeviceGuard  = `SYSTEM\CurrentControlSet\Control\DeviceGuard`
	KeyHVCI         = `SYSTEM\CurrentControlSet\Control\DeviceGuard\Scenarios\HypervisorEnforcedCodeIntegrity`
	KeyCredGuard    = `SYSTEM\CurrentControlSet\Control\DeviceGuard\Scenarios\CredentialGuard`
	KeyKernelShadow = `SYSTEM\CurrentControlSet\Control\DeviceGuard\Scenarios\KernelShadowStacks`
	KeyLsa          = `SYSTEM\CurrentControlSet\Control\Lsa`
	KeyPolicy       = `SOFTWARE\Policies\Microsoft\Windows\DeviceGuard`
	KeySecureBoot   = `SYSTEM\CurrentControlSet\Control\SecureBoot\State`
	KeyCurVersion   = `SOFTWARE\Microsoft\Windows NT\CurrentVersion`
)

// RegTarget 表示需要采集的一个注册表值。
type RegTarget struct {
	Key  string
	Name string
}

type regTarget struct {
	target   RegTarget
	writable bool // 工具是否会写这个值（决定是否参与还原）
}

// registryTargets 是工具读取的全部注册表值。
// writable=true 的值是工具可能写入的；其余只读诊断值不参与还原。
var registryTargets = []regTarget{
	{RegTarget{KeyDeviceGuard, "EnableVirtualizationBasedSecurity"}, true},
	{RegTarget{KeyDeviceGuard, "RequirePlatformSecurityFeatures"}, false},
	{RegTarget{KeyDeviceGuard, "Locked"}, false},
	{RegTarget{KeyDeviceGuard, "WasEnabledBy"}, false},
	{RegTarget{KeyHVCI, "Enabled"}, true},
	{RegTarget{KeyHVCI, "Locked"}, false},
	{RegTarget{KeyHVCI, "WasEnabledBy"}, false},
	{RegTarget{KeyHVCI, "HVCIMATRequired"}, false},
	{RegTarget{KeyCredGuard, "Enabled"}, true},
	{RegTarget{KeyKernelShadow, "Enabled"}, false},
	{RegTarget{KeyLsa, "LsaCfgFlags"}, true},
	{RegTarget{KeyPolicy, "EnableVirtualizationBasedSecurity"}, true},
	{RegTarget{KeyPolicy, "HypervisorEnforcedCodeIntegrity"}, true},
	{RegTarget{KeyPolicy, "LsaCfgFlags"}, true},
	{RegTarget{KeyPolicy, "RequirePlatformSecurityFeatures"}, false},
	{RegTarget{KeyPolicy, "ConfigureSystemGuardLaunch"}, false},
	{RegTarget{KeyPolicy, "ConfigureKernelShadowStacksLaunch"}, false},
	{RegTarget{KeyPolicy, "HVCIMATRequired"}, false},
	{RegTarget{KeyPolicy, "MachineIdentityIsolation"}, false},
}

// RegValue 是可序列化的注册表值快照。
type RegValue struct {
	Key    string  `json:"key"`
	Name   string  `json:"name"`
	Exists bool    `json:"exists"`
	Type   string  `json:"type,omitempty"`
	Dword  *uint32 `json:"dword,omitempty"`
	Str    *string `json:"str,omitempty"`
}

// DwordOr 返回 DWORD 值，不存在或类型不符时返回默认值。
func (v RegValue) DwordOr(def uint32) uint32 {
	if v.Exists && v.Dword != nil {
		return *v.Dword
	}
	return def
}

// BCDValue 是 BCD 中一个键值的存在性快照。
type BCDValue struct {
	Exists bool   `json:"exists"`
	Value  string `json:"value,omitempty"`
}

// SecEntry 是 SecConfig 引导项的内容快照。
type SecEntry struct {
	Exists      bool   `json:"exists"`
	Description string `json:"description,omitempty"`
	Path        string `json:"path,omitempty"`
	Device      string `json:"device,omitempty"`
	LoadOptions string `json:"loadoptions,omitempty"`
}

// BCDState 是启动配置快照。
type BCDState struct {
	Current   map[string]BCDValue `json:"current"`
	BootMgr   map[string]BCDValue `json:"bootmgr"`
	SecConfig SecEntry            `json:"secConfig"`
}

// State 是当前系统的完整状态（采集结果）。
type State struct {
	OS         string
	Build      int
	UBR        int
	Firmware   string
	SecureBoot bool
	Pending    bool

	VBSStatus      int
	VBSKnown       bool
	VBSSource      string
	SvcsRunning    []int
	SvcsConfigured []int

	Registry []RegValue
	BCD      BCDState
}

// DefaultTargets 返回工具读取的全部注册表值。
func DefaultTargets() []RegTarget {
	out := make([]RegTarget, 0, len(registryTargets))
	for _, t := range registryTargets {
		out = append(out, t.target)
	}
	return out
}

// WritableTargets 返回工具可能写入的注册表值（还原集合）。
func WritableTargets() []RegTarget {
	var out []RegTarget
	for _, t := range registryTargets {
		if t.writable {
			out = append(out, t.target)
		}
	}
	return out
}

// Running 判断 VBS 是否在运行。
func (s *State) Running() bool {
	if s.VBSKnown {
		return s.VBSStatus == 2
	}
	if v, ok := s.Get(KeyDeviceGuard, "EnableVirtualizationBasedSecurity"); ok && v.Exists && v.DwordOr(0) == 1 {
		return true
	}
	return s.HVCIEnabled() || s.CredGuardEnabled()
}

// HVCIRunning 判断内存完整性此刻是否真的在运行（WMI 运行位，只有重启后才会变）。
func (s *State) HVCIRunning() bool { return containsInt(s.SvcsRunning, 2) }

// HVCIEnabled 判断内存完整性是否处于「配置为开启」状态。
// 注册表值存在时以注册表为准；没有该值时才参考运行位（可能是默认启用）。
func (s *State) HVCIEnabled() bool {
	if v, ok := s.Get(KeyHVCI, "Enabled"); ok && v.Exists {
		return v.DwordOr(0) != 0
	}
	return s.HVCIRunning()
}

// CredGuardEnabled 判断凭据保护是否处于「配置为开启」状态。
// 依据：场景键（未文档化）、官方 LsaCfgFlags（本地/策略）、WMI 运行位。
func (s *State) CredGuardEnabled() bool {
	if v, ok := s.Get(KeyCredGuard, "Enabled"); ok && v.Exists && v.DwordOr(0) != 0 {
		return true
	}
	for _, key := range []string{KeyLsa, KeyPolicy} {
		if v, ok := s.Get(key, "LsaCfgFlags"); ok && v.Exists && v.DwordOr(0) != 0 {
			return true
		}
	}
	return containsInt(s.SvcsRunning, 1)
}

// CGLocked 判断凭据保护是否带 UEFI 锁（LsaCfgFlags=1，本地或策略）。
func (s *State) CGLocked() bool {
	for _, key := range []string{KeyLsa, KeyPolicy} {
		if v, ok := s.Get(key, "LsaCfgFlags"); ok && v.Exists && v.DwordOr(0) == 1 {
			return true
		}
	}
	return false
}

// HVCILocked 判断内存完整性是否带 UEFI 锁。
func (s *State) HVCILocked() bool {
	if v, ok := s.Get(KeyHVCI, "Locked"); ok && v.Exists && v.DwordOr(0) == 1 {
		return true
	}
	if v, ok := s.Get(KeyPolicy, "HypervisorEnforcedCodeIntegrity"); ok && v.Exists && v.DwordOr(0) == 1 {
		return true
	}
	return false
}

// VBSLocked 判断 VBS 根键是否带 UEFI 锁。
func (s *State) VBSLocked() bool {
	if v, ok := s.Get(KeyDeviceGuard, "Locked"); ok && v.Exists && v.DwordOr(0) == 1 {
		return true
	}
	return false
}

// LockKinds 返回检测到的 UEFI 锁类型。
func (s *State) LockKinds() []string {
	var out []string
	if s.CGLocked() {
		out = append(out, "Credential Guard")
	}
	if s.HVCILocked() {
		out = append(out, "内存完整性")
	}
	if s.VBSLocked() {
		out = append(out, "VBS")
	}
	return out
}

// UEFILocked 判断是否存在任一种 UEFI 锁。
func (s *State) UEFILocked() bool { return len(s.LockKinds()) > 0 }

// PolicySwitchesEnabled 判断策略键中是否有会启用 VBS 场景的开关值。
// 只读诊断值（如 RequirePlatformSecurityFeatures）不计入。
func (s *State) PolicySwitchesEnabled() bool {
	for _, t := range registryTargets {
		if !t.writable || t.target.Key != KeyPolicy {
			continue
		}
		if v, ok := s.Get(t.target.Key, t.target.Name); ok && v.Exists && v.DwordOr(0) != 0 {
			return true
		}
	}
	return false
}

// RebootedSince 判断「执行记录写入之后是否重启过」。
var uptimeSeconds = winapi.UptimeSeconds

func RebootedSince(rec *RunRecord) bool {
	if rec == nil || rec.UpdatedAt == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, rec.UpdatedAt)
	if err != nil {
		return false
	}
	up := time.Duration(uptimeSeconds()) * time.Second
	return time.Since(t) > up
}

// Get 按键+值名查采集结果。
func (s *State) Get(key, name string) (RegValue, bool) {
	for _, v := range s.Registry {
		if strings.EqualFold(v.Key, key) && strings.EqualFold(v.Name, name) {
			return v, true
		}
	}
	return RegValue{}, false
}

func containsInt(xs []int, want int) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// Collect 采集当前系统状态。任一读取失败都会中止，避免把「读不到」写成「不存在」。
func Collect(l *logx.Logger) (*State, error) {
	s := &State{
		Firmware: winapi.Firmware(),
		Registry: []RegValue{},
		BCD: BCDState{
			Current: map[string]BCDValue{},
			BootMgr: map[string]BCDValue{},
		},
	}

	s.Build, s.UBR = osBuild()
	s.OS = osDescription(s)

	if v, err := winapi.HKLMRead(KeySecureBoot, "UEFISecureBootEnabled"); err == nil && v.Exists {
		d, ok := v.Dword()
		s.SecureBoot = ok && d == 1
	}

	s.Pending = pendingReboot()
	probeVBS(s, l)

	for _, t := range DefaultTargets() {
		v, err := readReg(t.Key, t.Name)
		if err != nil {
			return nil, err
		}
		s.Registry = append(s.Registry, v)
	}

	cur, _, err := bcd.Enum("{current}")
	if err != nil {
		return nil, fmt.Errorf("读取 {current} 引导项失败: %w", err)
	}
	for _, name := range []string{"hypervisorlaunchtype", "vsmlaunchtype"} {
		if val, ok := cur[name]; ok {
			s.BCD.Current[name] = BCDValue{Exists: true, Value: val}
		} else {
			s.BCD.Current[name] = BCDValue{Exists: false}
		}
	}

	bm, _, err := bcd.Enum("{bootmgr}")
	if err != nil {
		return nil, fmt.Errorf("读取 {bootmgr} 引导项失败: %w", err)
	}
	if val, ok := bm["bootsequence"]; ok {
		s.BCD.BootMgr["bootsequence"] = BCDValue{Exists: true, Value: val}
	} else {
		s.BCD.BootMgr["bootsequence"] = BCDValue{Exists: false}
	}

	sec, err := readSecEntry()
	if err != nil {
		return nil, err
	}
	s.BCD.SecConfig = sec
	return s, nil
}

func readSecEntry() (SecEntry, error) {
	m, raw, err := bcd.Enum(bcd.SecGUID)
	if err != nil {
		return SecEntry{}, fmt.Errorf("读取 SecConfig 引导项失败: %w", err)
	}
	e := SecEntry{Exists: strings.Contains(strings.ToLower(raw), strings.ToLower(bcd.SecGUID))}
	if !e.Exists {
		return e, nil
	}
	e.Description = m["description"]
	e.Path = m["path"]
	e.Device = m["device"]
	e.LoadOptions = m["loadoptions"]
	return e, nil
}

func readReg(key, name string) (RegValue, error) {
	v := RegValue{Key: key, Name: name}
	got, err := winapi.HKLMRead(key, name)
	if err != nil {
		return v, fmt.Errorf("读取注册表 %s\\%s 失败: %w", key, name, err)
	}
	if !got.Exists {
		return v, nil
	}
	v.Exists = true
	switch got.Type {
	case winapi.REG_DWORD:
		d, ok := got.Dword()
		if !ok {
			return v, fmt.Errorf("注册表 %s\\%s 是 REG_DWORD 但数据长度异常", key, name)
		}
		v.Type = "REG_DWORD"
		v.Dword = &d
	case winapi.REG_SZ, winapi.REG_EXPAND_SZ:
		str, ok := got.Str()
		if !ok {
			return v, fmt.Errorf("注册表 %s\\%s 是字符串类型但数据异常", key, name)
		}
		v.Type = "REG_SZ"
		v.Str = &str
	default:
		v.Type = "REG_BINARY"
	}
	return v, nil
}

// editionNames 把 EditionID 翻成英文叫法，避免界面语言影响。
var editionNames = map[string]string{
	"Core":                    "Home",
	"CoreN":                   "Home N",
	"CoreSingleLanguage":      "Home Single Language",
	"CoreCountrySpecific":     "Home China",
	"Professional":            "Pro",
	"ProfessionalN":           "Pro N",
	"ProfessionalWorkstation": "Pro for Workstations",
	"ProfessionalEducation":   "Pro Education",
	"Enterprise":              "Enterprise",
	"EnterpriseN":             "Enterprise N",
	"EnterpriseS":             "Enterprise LTSC",
	"Education":               "Education",
	"IoTEnterprise":           "IoT Enterprise",
	"ServerStandard":          "Server Standard",
	"ServerDatacenter":        "Server Datacenter",
}

func osDescription(s *State) string {
	name, _ := winapi.HKLMRead(KeyCurVersion, "ProductName")
	disp, _ := winapi.HKLMRead(KeyCurVersion, "DisplayVersion")
	ed, _ := winapi.HKLMRead(KeyCurVersion, "EditionID")
	n, _ := name.Str()
	d, _ := disp.Str()
	e, _ := ed.Str()

	// Windows 11 的 ProductName 仍写着 "Windows 10"，只能靠 build 号区分（22000 起）。
	win := "Windows"
	if s.Build >= 22000 {
		win = "Windows 11"
	} else if s.Build > 0 {
		win = "Windows 10"
	} else if n != "" {
		win = strings.TrimSpace(n)
	}

	if strings.Contains(strings.ToLower(n), "server") {
		out := strings.TrimSpace(n)
		if d != "" && !strings.Contains(out, d) {
			out += " " + d
		}
		return out
	}

	edName := editionNames[e]
	if edName == "" {
		edName = e
	}
	out := win
	if edName != "" {
		out += " " + edName
	}
	if d != "" {
		out += " " + d
	}
	return out
}

func osBuild() (int, int) {
	b, _ := winapi.HKLMRead(KeyCurVersion, "CurrentBuildNumber")
	bs, _ := b.Str()
	n, _ := strconv.Atoi(strings.TrimSpace(bs))
	u, _ := winapi.HKLMRead(KeyCurVersion, "UBR")
	ubr := 0
	if d, ok := u.Dword(); ok {
		ubr = int(d)
	} else if str, ok := u.Str(); ok {
		ubr, _ = strconv.Atoi(strings.TrimSpace(str))
	}
	return n, ubr
}

func pendingReboot() bool {
	for _, k := range []string{
		`SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\RebootPending`,
		`SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\PackagesPending`,
	} {
		if ok, _ := winapi.HKLMKeyExists(k); ok {
			return true
		}
	}
	return false
}

// probeVBS 通过 Win32_DeviceGuard 读取 VBS 与安全服务状态。
// WMI 在部分机器上可能很慢，因此优先 pwsh 并设超时；超时后降级为注册表推断。
func probeVBS(s *State, l *logx.Logger) {
	const script = `$ErrorActionPreference='Stop'
$g = Get-CimInstance -Namespace 'root\Microsoft\Windows\DeviceGuard' -ClassName Win32_DeviceGuard -ErrorAction Stop
$o = [ordered]@{ status = [int]$g.VirtualizationBasedSecurityStatus; running = @(); configured = @() }
foreach ($x in @($g.SecurityServicesRunning))    { if ($null -ne $x) { $o.running    += [int]$x } }
foreach ($x in @($g.SecurityServicesConfigured)) { if ($null -ne $x) { $o.configured += [int]$x } }
$o | ConvertTo-Json -Compress`

	shell := "powershell.exe"
	if p, err := exec.LookPath("pwsh.exe"); err == nil {
		shell = p
	}

	enc := encodePS(script)
	r := winapi.RunTimeout(20*time.Second, shell, "-NoProfile", "-NonInteractive", "-EncodedCommand", enc)

	reason := ""
	switch {
	case r.TimedOut:
		reason = filepath.Base(shell) + " 查询 Win32_DeviceGuard 超时"
	case r.Err != nil:
		reason = filepath.Base(shell) + " 执行失败: " + strings.TrimSpace(r.Stderr)
	default:
		if payload := extractJSON(r.Stdout); payload != "" {
			var parsed struct {
				Status     int   `json:"status"`
				Running    []int `json:"running"`
				Configured []int `json:"configured"`
			}
			if err := json.Unmarshal([]byte(payload), &parsed); err == nil {
				s.VBSKnown = true
				s.VBSStatus = parsed.Status
				s.SvcsRunning = parsed.Running
				s.SvcsConfigured = parsed.Configured
				s.VBSSource = "Win32_DeviceGuard (" + filepath.Base(shell) + ")"
				return
			}
		}
		reason = filepath.Base(shell) + " 未返回可解析的数据"
	}
	s.VBSSource = reason + "，已降级为注册表推断"
	if l != nil {
		l.Warn("%s", s.VBSSource)
	}
}

func extractJSON(s string) string {
	i := strings.Index(s, "{")
	j := strings.LastIndex(s, "}")
	if i < 0 || j <= i {
		return ""
	}
	return s[i : j+1]
}

func encodePS(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 0, len(u)*2)
	for _, c := range u {
		b = append(b, byte(c), byte(c>>8))
	}
	return base64.StdEncoding.EncodeToString(b)
}

// VBSStatusText 返回 VBS 状态的中文说明。
func VBSStatusText(status int) string {
	switch status {
	case 0:
		return "未启用"
	case 1:
		return "已配置未运行"
	case 2:
		return "运行中"
	}
	return "未知"
}

// VBSLabel 返回用于界面显示的状态文本与「是否运行中」。
func (s *State) VBSLabel() (string, bool) {
	if s.VBSKnown {
		return VBSStatusText(s.VBSStatus), s.VBSStatus == 2
	}
	if s.Running() {
		return "运行中(推断)", true
	}
	return "未启用(推断)", false
}

// BuildText 返回 "26300.9550" 形式的版本号。
func (s *State) BuildText() string {
	if s.UBR > 0 {
		return strconv.Itoa(s.Build) + "." + strconv.Itoa(s.UBR)
	}
	return strconv.Itoa(s.Build)
}

// LogState 把状态写进日志。
func LogState(s *State, l *logx.Logger) {
	label, _ := s.VBSLabel()
	l.Info("系统: %s (build %s)  固件: %s  安全启动: %v", s.OS, s.BuildText(), s.Firmware, s.SecureBoot)
	if s.VBSKnown {
		l.Info("VBS 状态: %d (%s)  运行中的安全服务: %v  已配置: %v [来源: %s]",
			s.VBSStatus, label, s.SvcsRunning, s.SvcsConfigured, s.VBSSource)
	} else {
		l.Warn("VBS 状态: %s [%s]", label, s.VBSSource)
	}
	l.Info("内存完整性(HVCI): %v   凭据保护(CG): %v   UEFI 锁: %v %v",
		s.HVCIEnabled(), s.CredGuardEnabled(), s.UEFILocked(), s.LockKinds())
	logBCD(l, "hypervisorlaunchtype", s.BCD.Current["hypervisorlaunchtype"])
	logBCD(l, "vsmlaunchtype", s.BCD.Current["vsmlaunchtype"])
	logBCD(l, "{bootmgr} bootsequence", s.BCD.BootMgr["bootsequence"])
	if s.BCD.SecConfig.Exists {
		l.Warn("检测到遗留的 SecConfig 引导项 %s", bcd.SecGUID)
	}
	if s.Pending {
		l.Warn("检测到待处理重启：部分操作可能返回 3010 或失败")
	}
}

func logBCD(l *logx.Logger, name string, v BCDValue) {
	if v.Exists {
		l.Info("BCD %s = %s", name, v.Value)
	} else {
		l.Info("BCD %s = <未设置>", name)
	}
}
