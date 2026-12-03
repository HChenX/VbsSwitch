package vbs

import (
	"testing"

	"vbsswitch/internal/bcd"
	"vbsswitch/internal/state"
)

func TestVerifyPlanMatches(t *testing.T) {
	s := newState(0)
	setDword(s, state.KeyDeviceGuard, "EnableVirtualizationBasedSecurity", 0)
	s.BCD.Current["hypervisorlaunchtype"] = state.BCDValue{Exists: true, Value: "off"}
	p := &Plan{Items: []Item{
		{ID: "reg.vbs.off", Action: ActRegSet, Key: state.KeyDeviceGuard, Name: "EnableVirtualizationBasedSecurity", Value: "0"},
		{ID: "bcd.hypervisor", Action: ActBCDSet, Key: "{current}", Name: "hypervisorlaunchtype", Value: "off"},
	}}
	bad, _ := VerifyPlan(s, p)
	if len(bad) != 0 {
		t.Fatalf("状态与计划一致时不应报错: %v", bad)
	}
}

func TestVerifyPlanPolicyZeroIsOK(t *testing.T) {
	s := newState(0)
	setDword(s, state.KeyPolicy, "EnableVirtualizationBasedSecurity", 0)
	p := &Plan{Items: []Item{
		{ID: "reg.policy.EnableVirtualizationBasedSecurity", Action: ActRegSet,
			Key: state.KeyPolicy, Name: "EnableVirtualizationBasedSecurity", Value: "0"},
	}}
	bad, _ := VerifyPlan(s, p)
	if len(bad) != 0 {
		t.Fatalf("策略值 0 不应被判为失败: %v", bad)
	}
}

func TestVerifyPlanCleanupOnly(t *testing.T) {
	s := newState(0)
	setDword(s, state.KeyDeviceGuard, "EnableVirtualizationBasedSecurity", 0)
	s.BCD.Current["hypervisorlaunchtype"] = state.BCDValue{Exists: true, Value: "off"}
	p := &Plan{Items: []Item{
		{ID: "bcd.bootseq.clear", Action: ActBCDDelValue, Key: "{bootmgr}", Name: "bootsequence"},
		{ID: "bcd.secconfig.delete", Action: ActBCDDelete, Key: bcd.SecGUID},
	}}
	bad, _ := VerifyPlan(s, p)
	if len(bad) != 0 {
		t.Fatalf("仅清理计划不应误报: %v", bad)
	}
}

func TestVerifyPlanMismatch(t *testing.T) {
	s := newState(0)
	setDword(s, state.KeyDeviceGuard, "EnableVirtualizationBasedSecurity", 1)
	p := &Plan{Items: []Item{
		{ID: "reg.vbs.off", Action: ActRegSet, Key: state.KeyDeviceGuard, Name: "EnableVirtualizationBasedSecurity", Value: "0"},
	}}
	bad, _ := VerifyPlan(s, p)
	if len(bad) == 0 {
		t.Fatalf("值不一致时应报失败")
	}
}

func TestVerifyPlanNilState(t *testing.T) {
	bad, _ := VerifyPlan(nil, &Plan{})
	if len(bad) == 0 {
		t.Fatalf("状态采集失败必须报失败，不能当作校验通过")
	}
}

func TestVerifyPlanPending(t *testing.T) {
	s := newState(2)
	bad, pending := VerifyPlan(s, &Plan{})
	if len(bad) != 0 {
		t.Fatalf("空计划不应产生未达标项: %v", bad)
	}
	if len(pending) == 0 {
		t.Fatalf("VBS 仍在运行时应报待重启确认")
	}
}

func TestVerifyPlanSecConfigFieldsResolved(t *testing.T) {
	s := newState(0)
	s.BCD.SecConfig = state.SecEntry{Exists: true, Path: `\EFI\Microsoft\Boot\SecConfig.efi`, Device: "partition=X:"}
	p := &Plan{Items: []Item{
		{ID: "restore.secconfig.path", Action: ActBCDSet, Key: bcd.SecGUID, Name: "path",
			Value: `\EFI\Microsoft\Boot\SecConfig.efi`},
		{ID: "restore.secconfig.device", Action: ActBCDSet, Key: bcd.SecGUID, Name: "device",
			Value: "partition={{ESP}}:", Resolved: "partition=X:"},
	}}
	bad, _ := VerifyPlan(s, p)
	if len(bad) != 0 {
		t.Fatalf("占位符解析后应校验通过，实际: %v", bad)
	}
	// device 不一致时应只报 device。
	s.BCD.SecConfig.Device = "partition=Y:"
	bad, _ = VerifyPlan(s, p)
	if len(bad) != 1 || bad[0] == "" {
		t.Fatalf("应只报 device 不一致，实际: %v", bad)
	}
}

func TestVerifyPlanSecConfigDeviceNormalizedReadback(t *testing.T) {
	s := newState(0)
	s.BCD.SecConfig = state.SecEntry{Exists: true, Path: bcd.SecPath,
		Device: `partition=\Device\HarddiskVolume3`}
	p := &Plan{Items: []Item{
		{ID: "bcd.secconfig.device", Action: ActBCDSet, Key: bcd.SecGUID, Name: "device",
			Value: "partition={{ESP}}:", Resolved: "partition=X:"},
	}}
	if bad, _ := VerifyPlan(s, p); len(bad) != 0 {
		t.Fatalf("卸载 ESP 后 bcdedit 回读为卷设备路径不应误报: %v", bad)
	}

	// 两个不同盘符也必须判为不一致。
	s.BCD.SecConfig.Device = "partition=Y:"
	if bad, _ := VerifyPlan(s, p); len(bad) == 0 {
		t.Fatalf("盘符不同时必须报失败")
	}
}

func TestBCDDeviceMatches(t *testing.T) {
	cases := []struct {
		want, got string
		ok        bool
	}{
		{"partition=X:", "partition=x:", true},
		{"partition=X:", `partition=\Device\HarddiskVolume3`, true},
		{"partition=X:", `partition=\?\Volume{00000000-0000-0000-0000-000000000000}\`, true},
		{"partition=X:", "partition=Y:", false},
		{`partition=\Device\HarddiskVolume3`, "partition=X:", true},
		{`partition=\Device\HarddiskVolume3`, `partition=\Device\HarddiskVolume4`, false},
		{"partition=X:", "X:", false},
		{"device", "partition=X:", false},
	}
	for _, c := range cases {
		if got := bcdDeviceMatches(c.want, c.got); got != c.ok {
			t.Errorf("bcdDeviceMatches(%q, %q) = %v, want %v", c.want, c.got, got, c.ok)
		}
	}
}

func TestVerifyPlanUnresolvedPlaceholder(t *testing.T) {
	s := newState(0)
	s.BCD.SecConfig = state.SecEntry{Exists: true, Path: "p", Device: "partition=X:"}
	p := &Plan{Items: []Item{
		{ID: "restore.secconfig.device", Action: ActBCDSet, Key: bcd.SecGUID, Name: "device",
			Value: "partition={{ESP}}:"},
	}}
	bad, _ := VerifyPlan(s, p)
	if len(bad) == 0 {
		t.Fatalf("未解析的占位符不能被当成匹配")
	}
}

func TestVerifyPlanUnknownBCDEntry(t *testing.T) {
	s := newState(0)
	p := &Plan{Items: []Item{{ID: "x", Action: ActBCDSet, Key: "{unknown}", Name: "path", Value: "v"}}}
	bad, _ := VerifyPlan(s, p)
	if len(bad) == 0 {
		t.Fatalf("未知 BCD 条目必须报失败，不能静默按 SecConfig 处理")
	}
}

func TestVerifyPlanRegWrite(t *testing.T) {
	s := newState(0)
	one := uint32(1)
	s.Registry = append(s.Registry, state.RegValue{Key: state.KeyDeviceGuard, Name: "EnableVirtualizationBasedSecurity",
		Exists: true, Type: "REG_DWORD", RegType: 4, Dword: &one})
	want := state.RegValue{Key: state.KeyDeviceGuard, Name: "EnableVirtualizationBasedSecurity",
		Exists: true, Type: "REG_DWORD", RegType: 4, Dword: &one}
	if bad, _ := VerifyPlan(s, &Plan{Items: []Item{{ID: "r", Action: ActRegWrite, Key: want.Key, Name: want.Name, Reg: &want}}}); len(bad) != 0 {
		t.Fatalf("值一致时 reg.write 不应报失败: %v", bad)
	}
	zero := uint32(0)
	s.Registry[0].Dword = &zero
	if bad, _ := VerifyPlan(s, &Plan{Items: []Item{{ID: "r", Action: ActRegWrite, Key: want.Key, Name: want.Name, Reg: &want}}}); len(bad) == 0 {
		t.Fatalf("值不一致时 reg.write 应报失败")
	}
}

func TestVerifyPlanESPItemsSkipped(t *testing.T) {
	s := newState(0)
	p := &Plan{Items: []Item{{ID: "esp.mount", Action: ActESPMount}}}
	bad, _ := VerifyPlan(s, p)
	if len(bad) != 0 {
		t.Fatalf("ESP 步骤由执行器逐步校验，不应在计划校验阶段报错: %v", bad)
	}
}
