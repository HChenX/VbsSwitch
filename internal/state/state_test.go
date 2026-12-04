package state

import (
	"testing"
	"time"
)

func st() *State {
	return &State{
		VBSKnown:  true,
		VBSStatus: 0,
		Firmware:  "UEFI",
		Registry:  []RegValue{},
		BCD: BCDState{
			Current: map[string]BCDValue{},
			BootMgr: map[string]BCDValue{},
		},
	}
}

func stDword(s *State, key, name string, v uint32) {
	s.Registry = append(s.Registry, RegValue{Key: key, Name: name, Exists: true, Type: "REG_DWORD", RegType: 4, Dword: &v})
}

func TestWritableTargetsIsSubsetOfDefaults(t *testing.T) {
	defaults := map[string]bool{}
	for _, t := range DefaultTargets() {
		defaults[t.Key+"|"+t.Name] = true
	}
	writable := WritableTargets()
	if len(writable) == 0 {
		t.Fatalf("可写集合不应为空")
	}
	if len(writable) >= len(DefaultTargets()) {
		t.Fatalf("可写集合应小于全部只读集合")
	}
	for _, w := range writable {
		if !defaults[w.Key+"|"+w.Name] {
			t.Fatalf("可写目标必须也在采集集合中: %s\\%s", w.Key, w.Name)
		}
		if !IsWritableTarget(w.Key, w.Name) {
			t.Fatalf("IsWritableTarget 应识别可写目标: %s\\%s", w.Key, w.Name)
		}
	}
	for _, name := range []string{"ConfigureSystemGuardLaunch", "MachineIdentityIsolation", "HVCIMATRequired", "RequirePlatformSecurityFeatures"} {
		for _, w := range writable {
			if w.Key == KeyPolicy && w.Name == name {
				t.Fatalf("只读诊断值不应出现在可写集合: %s", name)
			}
		}
	}
}

func TestPolicySwitchSemantics(t *testing.T) {
	cases := []struct {
		name string
		val  uint32
		want bool
	}{
		{"EnableVirtualizationBasedSecurity", 0, false},
		{"EnableVirtualizationBasedSecurity", 1, true},
		{"HypervisorEnforcedCodeIntegrity", 0, false},
		{"HypervisorEnforcedCodeIntegrity", 1, true},
		{"HypervisorEnforcedCodeIntegrity", 2, true},
		{"HypervisorEnforcedCodeIntegrity", 3, false},
		{"LsaCfgFlags", 2, true},
		{"LsaCfgFlags", 3, false},
	}
	for _, c := range cases {
		if got := PolicySwitchEnabled(c.name, c.val); got != c.want {
			t.Fatalf("PolicySwitchEnabled(%s,%d)=%v, 期望 %v", c.name, c.val, got, c.want)
		}
	}
	if !PolicyValueNotConfigured("LsaCfgFlags", 3) || PolicyValueNotConfigured("LsaCfgFlags", 1) {
		t.Fatalf("PolicyValueNotConfigured 判断错误")
	}
}

func TestPolicySwitchesEnabled(t *testing.T) {
	s := st()
	if s.PolicySwitchesEnabled() {
		t.Fatalf("无策略值时应为 false")
	}
	stDword(s, KeyPolicy, "EnableVirtualizationBasedSecurity", 1)
	if !s.PolicySwitchesEnabled() {
		t.Fatalf("策略开关为 1 时应为 true")
	}
	s3 := st()
	stDword(s3, KeyPolicy, "HypervisorEnforcedCodeIntegrity", 3)
	if s3.PolicySwitchesEnabled() {
		t.Fatalf("未配置(3)不应视为启用")
	}
	s2 := st()
	stDword(s2, KeyPolicy, "ConfigureSystemGuardLaunch", 1)
	stDword(s2, KeyPolicy, "MachineIdentityIsolation", 2)
	stDword(s2, KeyPolicy, "HVCIMATRequired", 1)
	stDword(s2, KeyPolicy, "RequirePlatformSecurityFeatures", 1)
	if s2.PolicySwitchesEnabled() {
		t.Fatalf("模式/只读策略值不应触发关闭流程")
	}
}

func TestVBSConfigured(t *testing.T) {
	s := st()
	s.VBSStatus = 0
	if s.VBSConfigured() {
		t.Fatalf("未启用/未配置时不应为 true")
	}
	s.VBSStatus = 1
	if !s.VBSConfigured() {
		t.Fatalf("VBSStatus=1（已配置未运行）应为 true")
	}
	s2 := st()
	stDword(s2, KeyDeviceGuard, "EnableVirtualizationBasedSecurity", 1)
	if !s2.VBSConfigured() {
		t.Fatalf("本地总开关为 1 时应为 true")
	}
	s3 := st()
	s3.SvcsConfigured = []int{2}
	if !s3.VBSConfigured() {
		t.Fatalf("WMI 已配置场景非空时应为 true")
	}
	s4 := st()
	s4.SvcsConfigured = []int{4}
	if !s4.VBSConfigured() {
		t.Fatalf("WMI 配置位 4 也应视为已配置")
	}
	s5 := st()
	s5.SvcsConfigured = []int{0}
	if s5.VBSConfigured() {
		t.Fatalf("配置位 0 不应视为已配置")
	}
}

func TestRunningFallback(t *testing.T) {
	s := st()
	s.VBSKnown = false
	if s.Running() {
		t.Fatalf("无注册表证据时不应判定为运行")
	}
	stDword(s, KeyDeviceGuard, "EnableVirtualizationBasedSecurity", 1)
	if !s.Running() {
		t.Fatalf("VBS 总开关为 1 时应推断为运行")
	}
	s2 := st()
	s2.VBSKnown = false
	s2.SvcsRunning = []int{2}
	if !s2.Running() {
		t.Fatalf("HVCI 运行时应推断为运行")
	}
}

func TestHVCIEnabledFallback(t *testing.T) {
	s := st()
	s.SvcsRunning = []int{2}
	if !s.HVCIEnabled() {
		t.Fatalf("注册表缺失时应回退到运行位")
	}
	stDword(s, KeyHVCI, "Enabled", 0)
	if s.HVCIEnabled() {
		t.Fatalf("注册表明确为 0 时不应算启用")
	}
}

func TestCredGuardEnabled(t *testing.T) {
	s := st()
	if s.CredGuardEnabled() {
		t.Fatalf("无任何证据时不应算启用")
	}
	stDword(s, KeyCredGuard, "Enabled", 1)
	if !s.CredGuardEnabled() {
		t.Fatalf("场景键开启时应算启用")
	}
	s2 := st()
	stDword(s2, KeyLsa, "LsaCfgFlags", 2)
	if !s2.CredGuardEnabled() {
		t.Fatalf("LsaCfgFlags=2 时应算启用")
	}
	s2b := st()
	stDword(s2b, KeyPolicy, "LsaCfgFlags", 3)
	if s2b.CredGuardEnabled() {
		t.Fatalf("策略 LsaCfgFlags=3（未配置）不应算启用")
	}
	s3 := st()
	s3.SvcsRunning = []int{1}
	if !s3.CredGuardEnabled() {
		t.Fatalf("运行位包含 1 时应算启用")
	}
}

func TestLockKinds(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*State)
		want  []string
	}{
		{"none", func(s *State) {}, nil},
		{"cg-local", func(s *State) { stDword(s, KeyLsa, "LsaCfgFlags", 1) }, []string{"Credential Guard"}},
		{"cg-policy", func(s *State) { stDword(s, KeyPolicy, "LsaCfgFlags", 1) }, []string{"Credential Guard"}},
		{"hvci", func(s *State) { stDword(s, KeyHVCI, "Locked", 1) }, []string{"内存完整性"}},
		{"hvci-policy", func(s *State) { stDword(s, KeyPolicy, "HypervisorEnforcedCodeIntegrity", 1) }, []string{"内存完整性"}},
		{"vbs", func(s *State) { stDword(s, KeyDeviceGuard, "Locked", 1) }, []string{"VBS"}},
	}
	for _, c := range cases {
		s := st()
		c.setup(s)
		got := s.LockKinds()
		if len(got) != len(c.want) {
			t.Fatalf("%s: LockKinds = %v, 期望 %v", c.name, got, c.want)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Fatalf("%s: LockKinds = %v, 期望 %v", c.name, got, c.want)
			}
		}
		if s.UEFILocked() != (len(c.want) > 0) {
			t.Fatalf("%s: UEFILocked 与 LockKinds 不一致", c.name)
		}
	}
}

func TestFormatOSName(t *testing.T) {
	cases := []struct {
		product, display, edition string
		build                     int
		want                      string
	}{
		{"Windows 10 Pro", "26H2", "Professional", 26300, "Windows 11 Pro 26H2"},
		{"Windows 10 Pro", "", "Professional", 0, "Windows 10 Pro"},
		{"Windows 10 Pro", "22H2", "Professional", 19045, "Windows 10 Pro 22H2"},
		{"Windows Server 2025 Datacenter", "", "ServerDatacenter", 26300, "Windows Server 2025 Datacenter"},
	}
	for _, c := range cases {
		if got := formatOSName(c.product, c.display, c.edition, c.build); got != c.want {
			t.Fatalf("formatOSName(%q,%q,%q,%d)=%q, 期望 %q", c.product, c.display, c.edition, c.build, got, c.want)
		}
	}
}

func TestRebootedSince(t *testing.T) {
	old := func() { uptimeSeconds = func() int64 { return 3600 } }
	defer func() { uptimeSeconds = func() int64 { return 0 } }()
	old()
	now := time.Now()
	fresh := &RunRecord{UpdatedAt: now.Format(time.RFC3339), UptimeSeconds: 3600}
	if RebootedSince(fresh) {
		t.Fatalf("同一启动周期内不应判定为已重启")
	}
	prevBoot := &RunRecord{
		UpdatedAt:     now.Format(time.RFC3339),
		UptimeSeconds: 7200,
	}
	if !RebootedSince(prevBoot) {
		t.Fatalf("记录中的运行时长明显大于当前运行时长时应判定为已重启")
	}
	if RebootedSince(nil) {
		t.Fatalf("nil 记录应返回 false")
	}
	if RebootedSince(&RunRecord{UpdatedAt: "not-a-time"}) {
		t.Fatalf("非法时间应返回 false")
	}
}

func TestRebootedSinceBootID(t *testing.T) {
	prevBoot := bootID
	prevUp := uptimeSeconds
	defer func() { bootID = prevBoot; uptimeSeconds = prevUp }()
	uptimeSeconds = func() int64 { return 1000000 }

	bootID = func() uint32 { return 200 }
	rec := &RunRecord{BootID: 100, UptimeSeconds: 1, UpdatedAt: time.Now().Format(time.RFC3339)}
	if !RebootedSince(rec) {
		t.Fatalf("BootId 变化时应判定为已重启")
	}
	rec.BootID = 200
	rec.UpdatedAt = time.Now().Add(-24 * time.Hour).Format(time.RFC3339)
	if RebootedSince(rec) {
		t.Fatalf("BootId 相同不应因墙钟/运行时长误判为重启")
	}
	rec.UptimeSeconds = 2000000
	if !RebootedSince(rec) {
		t.Fatalf("BootId 相同但运行时长变小仍应判定为重启")
	}
}

func TestRebootedSinceUptimeGrewAfterReboot(t *testing.T) {
	prev := uptimeSeconds
	uptimeSeconds = func() int64 { return 10000 } // 当前开机已运行 10000 秒
	defer func() { uptimeSeconds = prev }()

	// 记录写在 10 小时前、当时开机仅 600 秒；重启后当前运行时长已超过 600，
	// 旧实现只看「当前运行时长 < 记录运行时长」会漏判。
	rec := &RunRecord{
		UpdatedAt:     time.Now().Add(-10 * time.Hour).Format(time.RFC3339),
		UptimeSeconds: 600,
	}
	if !RebootedSince(rec) {
		t.Fatalf("运行时长增长后仍应通过记录时间识别出已重启")
	}
}
