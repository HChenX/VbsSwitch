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
	s.Registry = append(s.Registry, RegValue{Key: key, Name: name, Exists: true, Type: "REG_DWORD", Dword: &v})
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
	}
	for _, name := range []string{"ConfigureSystemGuardLaunch", "MachineIdentityIsolation", "HVCIMATRequired", "RequirePlatformSecurityFeatures"} {
		for _, w := range writable {
			if w.Key == KeyPolicy && w.Name == name {
				t.Fatalf("只读诊断值不应出现在可写集合: %s", name)
			}
		}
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
	s2 := st()
	stDword(s2, KeyPolicy, "ConfigureSystemGuardLaunch", 1)
	stDword(s2, KeyPolicy, "MachineIdentityIsolation", 2)
	stDword(s2, KeyPolicy, "HVCIMATRequired", 1)
	stDword(s2, KeyPolicy, "RequirePlatformSecurityFeatures", 1)
	if s2.PolicySwitchesEnabled() {
		t.Fatalf("模式/只读策略值不应触发关闭流程")
	}
	s3 := st()
	stDword(s3, KeyPolicy, "LsaCfgFlags", 0)
	if s3.PolicySwitchesEnabled() {
		t.Fatalf("策略开关为 0 时不应视为启用")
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
	s3 := st()
	s3.SvcsRunning = []int{1}
	if !s3.CredGuardEnabled() {
		t.Fatalf("运行位包含 1 时应算启用")
	}
}

func TestRebootedSince(t *testing.T) {
	now := time.Now().Format(time.RFC3339)
	if RebootedSince(&RunRecord{UpdatedAt: now}) {
		t.Fatalf("刚写入的记录不应判定为已重启（除非开机时长 <= 0）")
	}
	old := time.Now().Add(-365 * 24 * time.Hour).Format(time.RFC3339)
	if !RebootedSince(&RunRecord{UpdatedAt: old}) {
		t.Fatalf("一年前的记录应判定为已重启")
	}
	if RebootedSince(nil) {
		t.Fatalf("nil 记录应返回 false")
	}
	if RebootedSince(&RunRecord{UpdatedAt: "not-a-time"}) {
		t.Fatalf("非法时间应返回 false")
	}
}
