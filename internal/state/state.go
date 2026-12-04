package state

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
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
	KeyPrefetch     = `SYSTEM\CurrentControlSet\Control\Session Manager\Memory Management\PrefetchParameters`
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
	Key     string  `json:"key"`
	Name    string  `json:"name"`
	Exists  bool    `json:"exists"`
	Type    string  `json:"type,omitempty"`
	RegType uint32  `json:"regType,omitempty"`
	Dword   *uint32 `json:"dword,omitempty"`
	Str     *string `json:"str,omitempty"`
	Data    []byte  `json:"data,omitempty"`
}

// DwordOr 返回 DWORD 值，不存在或类型不符时返回默认值。
func (v RegValue) DwordOr(def uint32) uint32 {
	if v.Exists && v.Dword != nil {
		return *v.Dword
	}
	return def
}

// StrOr 返回字符串值，不存在或类型不符时返回默认值。
func (v RegValue) StrOr(def string) string {
	if v.Exists && v.Str != nil {
		return *v.Str
	}
	return def
}

// EffectiveType 返回值的实际注册表类型；旧快照没有 RegType 时按 Type/Dword/Str 推断。
func (v RegValue) EffectiveType() uint32 {
	if v.RegType != 0 {
		return v.RegType
	}
	switch v.Type {
	case "REG_DWORD":
		return winapi.REG_DWORD
	case "REG_SZ":
		return winapi.REG_SZ
	case "REG_EXPAND_SZ":
		return winapi.REG_EXPAND_SZ
	}
	switch {
	case v.Dword != nil:
		return winapi.REG_DWORD
	case v.Str != nil:
		return winapi.REG_SZ
	}
	return winapi.REG_BINARY
}

// Encoded 返回写回注册表所需的类型与原始数据。
func (v RegValue) Encoded() (uint32, []byte) {
	typ := v.EffectiveType()
	switch typ {
	case winapi.REG_DWORD:
		d := v.DwordOr(0)
		return typ, []byte{byte(d), byte(d >> 8), byte(d >> 16), byte(d >> 24)}
	case winapi.REG_SZ, winapi.REG_EXPAND_SZ:
		u := utf16.Encode([]rune(v.StrOr("")))
		out := make([]byte, 0, len(u)*2+2)
		for _, c := range u {
			out = append(out, byte(c), byte(c>>8))
		}
		return typ, append(out, 0, 0)
	}
	return typ, append([]byte(nil), v.Data...)
}

// SameAs 判断两个值是否完全一致（存在性/类型/数据）。
func (v RegValue) SameAs(o RegValue) bool {
	if v.Exists != o.Exists {
		return false
	}
	if !v.Exists {
		return true
	}
	if v.EffectiveType() != o.EffectiveType() {
		return false
	}
	switch v.EffectiveType() {
	case winapi.REG_DWORD:
		return v.DwordOr(0) == o.DwordOr(0)
	case winapi.REG_SZ, winapi.REG_EXPAND_SZ:
		return v.StrOr("") == o.StrOr("")
	}
	return bytes.Equal(v.Data, o.Data)
}

// Validate 校验一个快照注册表值是否包含其类型所要求的数据。
// 快照可以来自文件（包括 --restore-from），因此不能把缺失的 DWORD/字符串
// 静默当成 0 或空串写回注册表。
func (v RegValue) Validate() error {
	if v.Key == "" || v.Name == "" {
		return fmt.Errorf("注册表项缺少 key 或 name")
	}
	if !v.Exists {
		return nil
	}
	switch v.EffectiveType() {
	case winapi.REG_DWORD:
		if v.Dword == nil {
			return fmt.Errorf("注册表 %s\\%s 存在但缺少 DWORD 数据", v.Key, v.Name)
		}
	case winapi.REG_SZ, winapi.REG_EXPAND_SZ:
		if v.Str == nil {
			return fmt.Errorf("注册表 %s\\%s 存在但缺少字符串数据", v.Key, v.Name)
		}
	}
	return nil
}

// BCDValue 是 BCD 中一个键值的存在性快照。
type BCDValue struct {
	Exists bool   `json:"exists"`
	Value  string `json:"value,omitempty"`
}

// SecEntry 是 SecConfig 引导项的内容快照。
// *Set 字段表示该值在快照时是否存在；旧快照没有这些字段（nil）时按“值非空即存在”推断。
type SecEntry struct {
	Exists         bool   `json:"exists"`
	Description    string `json:"description,omitempty"`
	Path           string `json:"path,omitempty"`
	Device         string `json:"device,omitempty"`
	LoadOptions    string `json:"loadoptions,omitempty"`
	DescriptionSet *bool  `json:"descriptionSet,omitempty"`
	PathSet        *bool  `json:"pathSet,omitempty"`
	DeviceSet      *bool  `json:"deviceSet,omitempty"`
	LoadOptionsSet *bool  `json:"loadoptionsSet,omitempty"`
}

// FieldSet 判断某个字段在快照时是否存在。
func (e SecEntry) FieldSet(name, value string, set *bool) bool {
	if set != nil {
		return *set
	}
	return strings.TrimSpace(value) != ""
}

// Validate 校验 SecConfig 条目的快照字段。字段存在时不允许为空，
// 否则还原会生成空的 bcdedit 参数。
func (e SecEntry) Validate() error {
	if !e.Exists {
		return nil
	}
	if !e.FieldSet("path", e.Path, e.PathSet) || strings.TrimSpace(e.Path) == "" {
		return fmt.Errorf("SecConfig 引导项缺少 path")
	}
	fields := []struct {
		name  string
		value string
		set   *bool
	}{
		{"description", e.Description, e.DescriptionSet},
		{"device", e.Device, e.DeviceSet},
		{"loadoptions", e.LoadOptions, e.LoadOptionsSet},
	}
	for _, f := range fields {
		if e.FieldSet(f.name, f.value, f.set) && strings.TrimSpace(f.value) == "" {
			return fmt.Errorf("SecConfig 字段 %s 存在但值为空", f.name)
		}
	}
	return nil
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

// IsWritableTarget 判断某个注册表值是否属于工具可能写入的集合。
func IsWritableTarget(key, name string) bool {
	for _, t := range registryTargets {
		if t.writable && strings.EqualFold(t.target.Key, key) && strings.EqualFold(t.target.Name, name) {
			return true
		}
	}
	return false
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

// VBSConfigured 判断 VBS 是否处于「已配置」状态（含正在运行；重启或策略刷新后可能恢复运行）。
func (s *State) VBSConfigured() bool {
	if s.VBSKnown && s.VBSStatus >= 1 {
		return true
	}
	if v, ok := s.Get(KeyDeviceGuard, "EnableVirtualizationBasedSecurity"); ok && v.Exists && v.DwordOr(0) == 1 {
		return true
	}
	for _, id := range s.SvcsConfigured {
		if id > 0 {
			return true
		}
	}
	return false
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
		if v, ok := s.Get(key, "LsaCfgFlags"); ok && v.Exists && PolicySwitchEnabled("LsaCfgFlags", v.DwordOr(0)) {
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

// PolicySwitchEnabled 判断策略开关取值是否表示「开启」。
// 官方 ADMX 枚举：EnableVirtualizationBasedSecurity 1=启用；HypervisorEnforcedCodeIntegrity、
// LsaCfgFlags 的 1=带 UEFI 锁启用、2=不带锁启用；0=关闭；3=未配置（NotConfigured）。
func PolicySwitchEnabled(name string, value uint32) bool {
	switch name {
	case "EnableVirtualizationBasedSecurity":
		return value == 1
	case "HypervisorEnforcedCodeIntegrity", "LsaCfgFlags":
		return value == 1 || value == 2
	}
	return value == 1
}

// PolicyValueNotConfigured 判断策略开关取值是否为官方 ADMX 的 3=未配置（NotConfigured）。
func PolicyValueNotConfigured(name string, value uint32) bool {
	switch name {
	case "HypervisorEnforcedCodeIntegrity", "LsaCfgFlags":
		return value == 3
	}
	return false
}

// PolicySwitchesEnabled 判断策略键中是否有会启用 VBS 场景的开关值。
// 只读诊断值（如 RequirePlatformSecurityFeatures）与未配置值（3）不计入。
func (s *State) PolicySwitchesEnabled() bool {
	for _, t := range registryTargets {
		if !t.writable || t.target.Key != KeyPolicy {
			continue
		}
		if v, ok := s.Get(t.target.Key, t.target.Name); ok && v.Exists && PolicySwitchEnabled(t.target.Name, v.DwordOr(0)) {
			return true
		}
	}
	return false
}

// RebootedSince 判断「执行记录写入之后是否重启过」。
var uptimeSeconds = winapi.UptimeSeconds

// bootID 读取 Windows 的启动计数（PrefetchParameters\BootId）。
// 官方文档说明该计数在每次成功启动时递增；读取失败时返回 0，
// RebootedSince 会回退到运行时长判断。
var bootID = readBootID

func readBootID() uint32 {
	v, err := winapi.HKLMRead(KeyPrefetch, "BootId")
	if err != nil || !v.Exists {
		return 0
	}
	d, ok := v.Dword()
	if !ok {
		return 0
	}
	return d
}

func RebootedSince(rec *RunRecord) bool {
	if rec == nil || rec.UpdatedAt == "" {
		return false
	}
	// 优先比较启动标识：同一启动周期内即使墙钟跳变、运行时长增长，也不会误判。
	curBoot := bootID()
	up := uptimeSeconds()
	if rec.BootID != 0 && curBoot != 0 {
		if rec.BootID != curBoot {
			return true
		}
		// BootId 相同仍以运行时长变小作为重启证据，覆盖快速启动/计数未递增的情况。
		return rec.UptimeSeconds > 0 && up < rec.UptimeSeconds
	}
	// 运行时长变小一定是重启过。
	if rec.UptimeSeconds > 0 && up < rec.UptimeSeconds {
		return true
	}
	// 兼容没有 BootID 的旧记录：运行时长可能在重启后又超过记录值，
	// 此时用「记录时间 vs 当前开机时间」判断。该回退路径受墙钟跳变影响。
	t, err := time.Parse(time.RFC3339, rec.UpdatedAt)
	if err != nil {
		return false
	}
	return time.Since(t) > time.Duration(up)*time.Second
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
	fw, err := winapi.Firmware()
	if err != nil {
		return nil, fmt.Errorf("读取固件类型失败: %w", err)
	}
	s := &State{
		Firmware: fw,
		Registry: []RegValue{},
		BCD: BCDState{
			Current: map[string]BCDValue{},
			BootMgr: map[string]BCDValue{},
		},
	}

	build, ubr, err := osBuild()
	if err != nil {
		return nil, err
	}
	s.Build, s.UBR = build, ubr
	s.OS, err = osDescription(s)
	if err != nil {
		return nil, err
	}

	if v, err := winapi.HKLMRead(KeySecureBoot, "UEFISecureBootEnabled"); err != nil {
		return nil, fmt.Errorf("读取安全启动状态失败: %w", err)
	} else if v.Exists {
		d, ok := v.Dword()
		if !ok {
			return nil, fmt.Errorf("安全启动状态值类型异常")
		}
		s.SecureBoot = d == 1
	}

	pending, err := pendingReboot()
	if err != nil {
		return nil, err
	}
	s.Pending = pending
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
	e.Description, e.DescriptionSet = m["description"], boolPtr(hasKey(m, "description"))
	e.Path, e.PathSet = m["path"], boolPtr(hasKey(m, "path"))
	e.Device, e.DeviceSet = m["device"], boolPtr(hasKey(m, "device"))
	e.LoadOptions, e.LoadOptionsSet = m["loadoptions"], boolPtr(hasKey(m, "loadoptions"))
	return e, nil
}

func hasKey(m map[string]string, key string) bool {
	_, ok := m[key]
	return ok
}

func boolPtr(v bool) *bool { return &v }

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
	v.RegType = got.Type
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
		v.Data = append([]byte(nil), got.Data...)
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
	"Education":               "Education",
	"Enterprise":              "Enterprise",
	"EnterpriseN":             "Enterprise N",
	"EnterpriseS":             "Enterprise LTSC",
	"IoTEnterprise":           "IoT Enterprise",
	"ServerStandard":          "Server Standard",
	"ServerDatacenter":        "Server Datacenter",
}

func osDescription(s *State) (string, error) {
	name, err := winapi.HKLMRead(KeyCurVersion, "ProductName")
	if err != nil {
		return "", fmt.Errorf("读取 ProductName 失败: %w", err)
	}
	disp, err := winapi.HKLMRead(KeyCurVersion, "DisplayVersion")
	if err != nil {
		return "", fmt.Errorf("读取 DisplayVersion 失败: %w", err)
	}
	ed, err := winapi.HKLMRead(KeyCurVersion, "EditionID")
	if err != nil {
		return "", fmt.Errorf("读取 EditionID 失败: %w", err)
	}
	n, _ := name.Str()
	d, _ := disp.Str()
	e, _ := ed.Str()
	return formatOSName(n, d, e, s.Build), nil
}

// formatOSName 由产品名/版本/版本类型与 build 生成统一系统名称（不依赖界面语言）。
func formatOSName(product, display, edition string, build int) string {
	product = strings.TrimSpace(product)
	display = strings.TrimSpace(display)
	edition = strings.TrimSpace(edition)

	if strings.Contains(strings.ToLower(product), "server") {
		out := product
		if display != "" && !strings.Contains(out, display) {
			out += " " + display
		}
		return out
	}

	win := "Windows"
	if build >= 22000 {
		win = "Windows 11"
	} else if build > 0 {
		win = "Windows 10"
	} else if product != "" {
		win = product
		product = ""
	}

	edName := editionNames[edition]
	if edName == "" {
		edName = edition
	}
	out := win
	if edName != "" && !strings.Contains(strings.ToLower(out), strings.ToLower(edName)) {
		out += " " + edName
	}
	if display != "" && !strings.Contains(out, display) {
		out += " " + display
	}
	return strings.TrimSpace(out)
}

func osBuild() (int, int, error) {
	b, err := winapi.HKLMRead(KeyCurVersion, "CurrentBuildNumber")
	if err != nil {
		return 0, 0, fmt.Errorf("读取 CurrentBuildNumber 失败: %w", err)
	}
	bs, ok := b.Str()
	if !ok || strings.TrimSpace(bs) == "" {
		return 0, 0, fmt.Errorf("系统缺少 CurrentBuildNumber")
	}
	n, err := strconv.Atoi(strings.TrimSpace(bs))
	if err != nil {
		return 0, 0, fmt.Errorf("CurrentBuildNumber 非法: %w", err)
	}
	u, err := winapi.HKLMRead(KeyCurVersion, "UBR")
	if err != nil {
		return 0, 0, fmt.Errorf("读取 UBR 失败: %w", err)
	}
	ubr := 0
	if d, ok := u.Dword(); ok {
		ubr = int(d)
	} else if str, ok := u.Str(); ok {
		ubr, _ = strconv.Atoi(strings.TrimSpace(str))
	}
	return n, ubr, nil
}

func pendingReboot() (bool, error) {
	for _, k := range []string{
		`SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\RebootPending`,
		`SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\PackagesPending`,
	} {
		if ok, err := winapi.HKLMKeyExists(k); err != nil {
			return false, fmt.Errorf("读取待重启状态失败: %w", err)
		} else if ok {
			return true, nil
		}
	}
	return false, nil
}

// probeVBS 通过 Win32_DeviceGuard 读取 VBS 与安全服务状态。
// WMI 在部分机器上可能很慢，因此优先使用 Windows PowerShell 并设超时；超时后降级为注册表推断。
func probeVBS(s *State, l *logx.Logger) {
	const script = `$ErrorActionPreference='Stop'
$g = Get-CimInstance -Namespace 'root\Microsoft\Windows\DeviceGuard' -ClassName Win32_DeviceGuard -ErrorAction Stop
$o = [ordered]@{ status = [int]$g.VirtualizationBasedSecurityStatus; running = @(); configured = @() }
foreach ($x in @($g.SecurityServicesRunning))    { if ($null -ne $x) { $o.running    += [int]$x } }
foreach ($x in @($g.SecurityServicesConfigured)) { if ($null -ne $x) { $o.configured += [int]$x } }
$o | ConvertTo-Json -Compress`

	shell, err := winapi.SystemExecutable(filepath.Join("WindowsPowerShell", "v1.0", "powershell.exe"))
	if err != nil {
		reason := "找不到系统 Windows PowerShell: " + err.Error() + "，已降级为注册表推断"
		s.VBSSource = reason
		if l != nil {
			l.Warn("%s", reason)
		}
		return
	}

	enc := encodePS(script)
	r := winapi.RunUTF8Timeout(20*time.Second, shell, "-NoProfile", "-NonInteractive", "-EncodedCommand", enc)

	reason := ""
	switch {
	case r.TimedOut:
		reason = filepath.Base(shell) + " 查询 Win32_DeviceGuard 超时"
	case r.Err != nil:
		reason = filepath.Base(shell) + " 执行失败: " + strings.TrimSpace(r.Stderr)
	case r.ExitCode != 0:
		reason = filepath.Base(shell) + fmt.Sprintf(" 退出码 %d: %s", r.ExitCode, strings.TrimSpace(r.Stderr))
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
	l.Info("内存完整性(HVCI): %v   凭据保护(CG): %v   VBS 已配置: %v   UEFI 锁: %v %v",
		s.HVCIEnabled(), s.CredGuardEnabled(), s.VBSConfigured(), s.UEFILocked(), s.LockKinds())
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
