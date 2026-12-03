package vbs

import (
	"testing"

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
	// 校验规则：策略值写成 0 后仍然存在，不应误判为未达成。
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
	// 校验规则：只清理遗留引导项的步骤不引入额外状态要求。
	s := newState(0)
	setDword(s, state.KeyDeviceGuard, "EnableVirtualizationBasedSecurity", 0)
	s.BCD.Current["hypervisorlaunchtype"] = state.BCDValue{Exists: true, Value: "off"}
	p := &Plan{Items: []Item{
		{ID: "bcd.bootseq.clear", Action: ActBCDDelValue, Key: "{bootmgr}", Name: "bootsequence"},
		{ID: "bcd.secconfig.delete", Action: ActBCDDelete, Key: "{SecGUID}"},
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

func TestVerifyPlanSecConfigFields(t *testing.T) {
	s := newState(0)
	s.BCD.SecConfig = state.SecEntry{Exists: true, Path: `\EFI\Microsoft\Boot\SecConfig.efi`}
	p := &Plan{Items: []Item{
		{ID: "restore.secconfig.path", Action: ActBCDSet, Key: "{SecGUID}", Name: "path",
			Value: `\EFI\Microsoft\Boot\SecConfig.efi`},
		{ID: "restore.secconfig.device", Action: ActBCDSet, Key: "{SecGUID}", Name: "device", Value: "partition=X:"},
	}}
	bad, _ := VerifyPlan(s, p)
	if len(bad) != 1 {
		t.Fatalf("应只报 device 不一致，实际: %v", bad)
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
