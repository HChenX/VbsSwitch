package vbs

import (
	"strings"
	"testing"
	"time"

	"vbsswitch/internal/bcd"
	"vbsswitch/internal/state"
)

func newState(status int) *state.State {
	return &state.State{
		VBSKnown:  true,
		VBSStatus: status,
		Firmware:  "UEFI",
		Registry:  []state.RegValue{},
		BCD: state.BCDState{
			Current: map[string]state.BCDValue{},
			BootMgr: map[string]state.BCDValue{},
		},
	}
}

func setDword(s *state.State, key, name string, v uint32) {
	s.Registry = append(s.Registry, state.RegValue{
		Key: key, Name: name, Exists: true, Type: "REG_DWORD", RegType: 4, Dword: &v,
	})
}

func baseSnapshot() *state.Snapshot {
	return &state.Snapshot{
		Schema: 1, CreatedAt: "2026-01-01T00:00:00Z", Kind: state.KindPreDisable,
		Registry: []state.RegValue{},
		BCD: state.BCDState{
			Current: map[string]state.BCDValue{
				"hypervisorlaunchtype": {Exists: false},
				"vsmlaunchtype":        {Exists: false},
			},
			BootMgr:   map[string]state.BCDValue{"bootsequence": {Exists: false}},
			SecConfig: state.SecEntry{Exists: false},
		},
	}
}

func ids(p *Plan) []string {
	out := make([]string, 0, len(p.Items))
	for _, it := range p.Items {
		out = append(out, it.ID)
	}
	return out
}

func hasID(p *Plan, id string) bool {
	for _, it := range p.Items {
		if it.ID == id {
			return true
		}
	}
	return false
}

func item(p *Plan, id string) (Item, bool) {
	for _, it := range p.Items {
		if it.ID == id {
			return it, true
		}
	}
	return Item{}, false
}

func notes(p *Plan) string { return strings.Join(p.Notes, "\n") }

func TestPlanDisableAlreadyOff(t *testing.T) {
	s := newState(0)
	setDword(s, state.KeyDeviceGuard, "EnableVirtualizationBasedSecurity", 0)
	if p := PlanDisable(s, nil, false); !p.Empty() {
		t.Fatalf("已关闭时应为空计划，实际: %v", ids(p))
	}
}

func TestPlanDisableNormal(t *testing.T) {
	s := newState(2)
	p := PlanDisable(s, nil, false)
	if !hasID(p, "reg.vbs.off") {
		t.Fatalf("应包含 reg.vbs.off，实际 %v", ids(p))
	}
	if !hasID(p, "bcd.hypervisor") {
		t.Fatalf("应包含 bcd.hypervisor，实际 %v", ids(p))
	}
	if p.Deep {
		t.Fatalf("无 UEFI 锁时不应进入深度阶段")
	}
	if !p.ModifiesConfig {
		t.Fatalf("写入配置的计划必须标记 ModifiesConfig")
	}
	for _, it := range p.Items {
		if it.Action == ActESPMount || it.Action == ActESPUnmount || it.Action == ActESPBackup || it.Action == ActESPCopy {
			continue
		}
		if len(it.Undo) == 0 {
			t.Fatalf("步骤 %s 缺少撤销项", it.ID)
		}
	}
}

func TestPlanDisableConfiguredNotRunning(t *testing.T) {
	s := newState(1)
	setDword(s, state.KeyDeviceGuard, "EnableVirtualizationBasedSecurity", 1)
	s.BCD.Current["hypervisorlaunchtype"] = state.BCDValue{Exists: true, Value: "off"}
	p := PlanDisable(s, nil, false)
	if p.Empty() {
		t.Fatalf("VBS 已配置未运行时应生成关闭计划")
	}
	if !hasID(p, "reg.vbs.off") {
		t.Fatalf("应关闭 VBS 总开关，实际 %v", ids(p))
	}
}

func TestPlanDisableHVCIOnly(t *testing.T) {
	s := newState(0)
	setDword(s, state.KeyDeviceGuard, "EnableVirtualizationBasedSecurity", 0)
	setDword(s, state.KeyHVCI, "Enabled", 1)
	s.BCD.Current["hypervisorlaunchtype"] = state.BCDValue{Exists: true, Value: "off"}
	p := PlanDisable(s, nil, false)
	if hasID(p, "reg.vbs.off") {
		t.Fatalf("VBS 已是 0 时不应再写")
	}
	if !hasID(p, "reg.hvci.off") {
		t.Fatalf("应关闭 HVCI，实际 %v", ids(p))
	}
	if hasID(p, "bcd.hypervisor") {
		t.Fatalf("hypervisorlaunchtype 已是 off 时不应再设置")
	}
}

func TestPlanDisableLsaFlagsAbsentWritesZero(t *testing.T) {
	s := newState(2)
	s.SvcsRunning = []int{1} // Credential Guard 运行位
	p := PlanDisable(s, nil, false)
	it, ok := item(p, "reg.lsa.off")
	if !ok {
		t.Fatalf("凭据保护启用但缺 LsaCfgFlags 时应显式写 0，实际 %v", ids(p))
	}
	if it.Value != "0" || len(it.Undo) != 1 || it.Undo[0].Action != ActRegDel {
		t.Fatalf("缺值时应写 0 且撤销为删除，实际 %+v", it)
	}
}

func TestPlanDisableLsaFlagsExisting(t *testing.T) {
	s := newState(0)
	setDword(s, state.KeyHVCI, "Enabled", 1)
	setDword(s, state.KeyLsa, "LsaCfgFlags", 2)
	p := PlanDisable(s, nil, false)
	it, ok := item(p, "reg.lsa.off")
	if !ok || it.Value != "0" {
		t.Fatalf("应显式写 0，实际 %+v", it)
	}
	if len(it.Undo) != 1 || it.Undo[0].Value != "2" {
		t.Fatalf("撤销应恢复原值 2，实际 %+v", it.Undo)
	}
}

func TestPlanDisablePolicySwitch(t *testing.T) {
	s := newState(2)
	setDword(s, state.KeyPolicy, "EnableVirtualizationBasedSecurity", 1)
	p := PlanDisable(s, nil, false)
	if len(p.Items) == 0 || p.Items[0].ID != "reg.policy.EnableVirtualizationBasedSecurity" {
		t.Fatalf("策略开关清理应排在最前，实际 %v", ids(p))
	}
	if p.Items[0].Value != "0" || len(p.Items[0].Undo) == 0 {
		t.Fatalf("策略值应写 0 且带撤销")
	}
}

func TestPlanDisablePolicyNotConfiguredSkipped(t *testing.T) {
	s := newState(2)
	setDword(s, state.KeyPolicy, "LsaCfgFlags", 3)
	p := PlanDisable(s, nil, false)
	if hasID(p, "reg.policy.LsaCfgFlags") {
		t.Fatalf("未配置(3)不应写入，实际 %v", ids(p))
	}
	if !strings.Contains(notes(p), "未配置") {
		t.Fatalf("应说明跳过了未配置值，实际 notes: %v", p.Notes)
	}
}

func TestPlanDisablePolicyDiagnosticIgnored(t *testing.T) {
	s := newState(2)
	setDword(s, state.KeyPolicy, "ConfigureSystemGuardLaunch", 1)
	setDword(s, state.KeyPolicy, "MachineIdentityIsolation", 2)
	setDword(s, state.KeyPolicy, "HVCIMATRequired", 1)
	setDword(s, state.KeyPolicy, "RequirePlatformSecurityFeatures", 1)
	p := PlanDisable(s, nil, false)
	for _, id := range []string{
		"reg.policy.ConfigureSystemGuardLaunch",
		"reg.policy.MachineIdentityIsolation",
		"reg.policy.HVCIMATRequired",
		"reg.policy.RequirePlatformSecurityFeatures",
	} {
		if hasID(p, id) {
			t.Fatalf("模式/只读策略值不应被写 0: %s（实际 %v）", id, ids(p))
		}
	}
}

func TestPlanDisableCredGuardScenario(t *testing.T) {
	s := newState(2)
	setDword(s, state.KeyCredGuard, "Enabled", 1)
	p := PlanDisable(s, nil, false)
	if !hasID(p, "reg.cg.off") {
		t.Fatalf("凭据保护场景键开启时应一并关闭，实际 %v", ids(p))
	}
}

func TestPlanDisableCGLockGoesDeep(t *testing.T) {
	s := newState(2)
	setDword(s, state.KeyLsa, "LsaCfgFlags", 1)
	p := PlanDisable(s, nil, false)
	if !p.Deep {
		t.Fatalf("Credential Guard UEFI 锁必须进入深度阶段")
	}
	if !hasID(p, "esp.copy") || !hasID(p, "bcd.bootseq.set") {
		t.Fatalf("深度阶段缺少关键步骤: %v", ids(p))
	}
	if last := p.Items[len(p.Items)-1].ID; last != "esp.unmount" {
		t.Fatalf("最后一步应是卸载 ESP，实际 %s", last)
	}
	if !hasID(p, "esp.backup") {
		t.Fatalf("没有执行记录时应包含备份步骤")
	}
	if !strings.Contains(notes(p), "Credential Guard") {
		t.Fatalf("应说明官方 SecConfig 流程，实际 notes: %v", p.Notes)
	}
}

func TestPlanDisableHVCILockWarnsOfficialPath(t *testing.T) {
	s := newState(2)
	setDword(s, state.KeyHVCI, "Locked", 1)
	p := PlanDisable(s, nil, false)
	if !p.Deep {
		t.Fatalf("HVCI UEFI 锁应进入深度阶段")
	}
	if !strings.Contains(notes(p), "BIOS") {
		t.Fatalf("应提示 HVCI UEFI 锁的官方路径是 BIOS，实际 notes: %v", p.Notes)
	}
}

func TestPlanDisablePrevCompletedUpgrades(t *testing.T) {
	s := newState(2)
	rec := &state.RunRecord{Completed: true, StageA: true,
		UpdatedAt: time.Now().Add(-365 * 24 * time.Hour).Format(time.RFC3339)}
	if p := PlanDisable(s, rec, false); !p.Deep {
		t.Fatalf("上一轮已完成后重启仍运行时应升级到深度阶段，实际 %v", ids(p))
	}
}

func TestPlanDisablePrevDeepNote(t *testing.T) {
	s := newState(2)
	rec := &state.RunRecord{Completed: true, StageA: true, Deep: true,
		UpdatedAt: time.Now().Add(-365 * 24 * time.Hour).Format(time.RFC3339)}
	p := PlanDisable(s, rec, false)
	if !p.Deep {
		t.Fatalf("已深度过且仍运行时应再次进入深度阶段")
	}
	if !strings.Contains(notes(p), "深度阶段") {
		t.Fatalf("提示应说明上次已执行深度阶段，实际 notes: %v", p.Notes)
	}
}

func TestPlanDisablePrevIncompleteNotUpgrade(t *testing.T) {
	s := newState(2)
	rec := &state.RunRecord{InProgress: true, Completed: false,
		UpdatedAt: time.Now().Add(-1000 * time.Hour).Format(time.RFC3339)}
	if p := PlanDisable(s, rec, false); p.Deep {
		t.Fatalf("未完成的执行不应被判定为「常规阶段无效」")
	}
}

func TestPlanDisableNoRebootStaysShallow(t *testing.T) {
	s := newState(2)
	rec := &state.RunRecord{Completed: true, StageA: true,
		UpdatedAt: time.Now().Add(-2 * time.Second).Format(time.RFC3339)}
	if p := PlanDisable(s, rec, false); p.Deep {
		t.Fatalf("还没重启时不应升级深度阶段")
	}
}

func TestPlanDisablePendingDeepKeepsBootSeq(t *testing.T) {
	s := newState(2)
	s.BCD.BootMgr["bootsequence"] = state.BCDValue{Exists: true, Value: bcd.SecGUID}
	s.BCD.SecConfig = state.SecEntry{Exists: true, Description: bcd.SecDescription, Path: bcd.SecPath}
	rec := &state.RunRecord{Completed: true, StageA: true, Deep: true,
		UpdatedAt: time.Now().Format(time.RFC3339)}
	p := PlanDisable(s, rec, false)
	if hasID(p, "bcd.bootseq.clear") || hasID(p, "bcd.secconfig.delete") {
		t.Fatalf("待重启确认的深度阶段不应被当作遗留清理，实际 %v", ids(p))
	}
	if !p.WaitingReboot {
		t.Fatalf("应标记 WaitingReboot")
	}
	if !strings.Contains(notes(p), "尚未重启") {
		t.Fatalf("应提示等待重启确认，实际 notes: %v", p.Notes)
	}
}

func TestPlanDisablePendingDeepWhenAlreadyOff(t *testing.T) {
	s := newState(0)
	setDword(s, state.KeyDeviceGuard, "EnableVirtualizationBasedSecurity", 0)
	s.BCD.SecConfig = state.SecEntry{Exists: true, Description: bcd.SecDescription, Path: bcd.SecPath}
	s.BCD.BootMgr["bootsequence"] = state.BCDValue{Exists: true, Value: bcd.SecGUID}
	rec := &state.RunRecord{Completed: true, StageA: true, Deep: true,
		UpdatedAt: time.Now().Format(time.RFC3339)}
	p := PlanDisable(s, rec, false)
	if hasID(p, "bcd.bootseq.clear") || hasID(p, "bcd.secconfig.delete") {
		t.Fatalf("已配置待重启的深度阶段不应被清理，实际 %v", ids(p))
	}
	if !p.WaitingReboot {
		t.Fatalf("应标记 WaitingReboot")
	}
	if !strings.Contains(notes(p), "尚未重启") {
		t.Fatalf("应提示先重启，实际 notes: %v", p.Notes)
	}
}

func TestPlanDisablePendingDeepAfterFailedRetry(t *testing.T) {
	s := newState(2)
	s.BCD.BootMgr["bootsequence"] = state.BCDValue{Exists: true, Value: bcd.SecGUID}
	s.BCD.SecConfig = state.SecEntry{Exists: true, Description: bcd.SecDescription, Path: bcd.SecPath}
	rec := &state.RunRecord{Completed: false, InProgress: true, Deep: true,
		UpdatedAt: time.Now().Format(time.RFC3339)}
	p := PlanDisable(s, rec, false)
	if !p.WaitingReboot {
		t.Fatalf("深度阶段已写入但后续重试失败时，仍应保留 WaitingReboot")
	}
	if hasID(p, "bcd.bootseq.clear") || hasID(p, "bcd.secconfig.delete") {
		t.Fatalf("不应清理待确认引导项，实际 %v", ids(p))
	}
}

func TestPlanDisablePendingDeepWithWorkKeepsWaiting(t *testing.T) {
	s := newState(2)
	s.BCD.BootMgr["bootsequence"] = state.BCDValue{Exists: true, Value: bcd.SecGUID}
	s.BCD.SecConfig = state.SecEntry{Exists: true, Description: bcd.SecDescription, Path: bcd.SecPath}
	rec := &state.RunRecord{Completed: true, StageA: true, Deep: true,
		UpdatedAt: time.Now().Format(time.RFC3339)}
	p := PlanDisable(s, rec, false)
	if !p.WaitingReboot {
		t.Fatalf("待重启确认时应标记 WaitingReboot")
	}
	if p.Deep {
		t.Fatalf("等待重启时不应重新规划深度阶段")
	}
	if hasID(p, "bcd.bootseq.clear") || hasID(p, "bcd.secconfig.delete") {
		t.Fatalf("等待重启时不应清理引导项，实际 %v", ids(p))
	}
	if !hasID(p, "reg.vbs.off") {
		t.Fatalf("本轮常规改动仍应保留，实际 %v", ids(p))
	}
}

func TestPlanDisableIgnoresBackupWhenCreated(t *testing.T) {
	s := newState(2)
	rec := &state.RunRecord{ESPFileCreated: true, ESPBackup: `D:\code\VbsSwitch\backup\stale.bak`}
	p := PlanDisable(s, rec, true)
	if !p.ESP.Created {
		t.Fatalf("应保留 Created=true")
	}
	if p.ESP.Backup != "" {
		t.Fatalf("Created=true 时应忽略备份路径，实际 %q", p.ESP.Backup)
	}
}

func TestPlanDisableDeepCompletedButBootSeqConsumedCleans(t *testing.T) {
	s := newState(0)
	setDword(s, state.KeyDeviceGuard, "EnableVirtualizationBasedSecurity", 0)
	s.BCD.SecConfig = state.SecEntry{Exists: true, Description: bcd.SecDescription, Path: bcd.SecPath}
	// 重启进入 SecConfig 后固件会清掉 bootsequence；此时条目只是遗留，必须清理，
	// 不能仅凭 SecConfig.Exists 就认定还在等待重启（运行时长判断可能已失效）。
	rec := &state.RunRecord{Completed: true, StageA: true, Deep: true,
		UpdatedAt: time.Now().Format(time.RFC3339)}
	p := PlanDisable(s, rec, false)
	if !hasID(p, "bcd.secconfig.delete") {
		t.Fatalf("bootsequence 已被固件消费时应清理遗留条目，实际 %v", ids(p))
	}
	if strings.Contains(notes(p), "尚未重启") {
		t.Fatalf("不应再提示等待重启，实际 notes: %v", p.Notes)
	}
	if p.Deep || p.ModifiesConfig {
		t.Fatalf("仅清理遗留条目不应进入深度阶段或标记修改配置，实际 deep=%v modifies=%v", p.Deep, p.ModifiesConfig)
	}
}

func TestPlanDisableCleanupOnlyNotModifiesConfig(t *testing.T) {
	s := newState(0)
	setDword(s, state.KeyDeviceGuard, "EnableVirtualizationBasedSecurity", 0)
	s.Firmware = "BIOS"
	s.BCD.Current["hypervisorlaunchtype"] = state.BCDValue{Exists: true, Value: "off"}
	s.BCD.SecConfig = state.SecEntry{Exists: true, Description: bcd.SecDescription, Path: bcd.SecPath}
	s.BCD.BootMgr["bootsequence"] = state.BCDValue{Exists: true, Value: bcd.SecGUID}
	p := PlanDisable(s, nil, true)
	if len(p.Items) == 0 {
		t.Fatalf("应清理遗留项")
	}
	if p.ModifiesConfig {
		t.Fatalf("仅清理遗留项不应标记为修改配置（会错误创建基线）")
	}
	if p.Deep {
		t.Fatalf("非 UEFI 不应进入深度阶段")
	}
}

func TestPlanDisableForceDeep(t *testing.T) {
	s := newState(2)
	if p := PlanDisable(s, nil, true); !p.Deep {
		t.Fatalf("--deep 应强制深度阶段")
	}
}

func TestPlanDisableNonUEFI(t *testing.T) {
	s := newState(2)
	s.Firmware = "BIOS"
	setDword(s, state.KeyLsa, "LsaCfgFlags", 1)
	p := PlanDisable(s, nil, true)
	if p.Deep {
		t.Fatalf("非 UEFI 不应进入深度阶段")
	}
	if !strings.Contains(notes(p), "BIOS") {
		t.Fatalf("非 UEFI 时应给出 BIOS 提示")
	}
}

func TestPlanDisableNonUEFICleansLegacy(t *testing.T) {
	s := newState(2)
	s.Firmware = "BIOS"
	s.BCD.BootMgr["bootsequence"] = state.BCDValue{Exists: true, Value: bcd.SecGUID}
	s.BCD.SecConfig = state.SecEntry{Exists: true, Description: bcd.SecDescription, Path: bcd.SecPath}
	p := PlanDisable(s, nil, true)
	if !hasID(p, "bcd.bootseq.clear") || !hasID(p, "bcd.secconfig.delete") {
		t.Fatalf("非 UEFI 深阶段分支也应清理遗留项，实际 %v", ids(p))
	}
}

func TestPlanDisableVSM(t *testing.T) {
	s := newState(2)
	s.BCD.Current["vsmlaunchtype"] = state.BCDValue{Exists: true, Value: "Auto"}
	if !hasID(PlanDisable(s, nil, false), "bcd.vsm") {
		t.Fatalf("vsmlaunchtype=Auto 时应设置 off")
	}
	s2 := newState(2)
	if hasID(PlanDisable(s2, nil, false), "bcd.vsm") {
		t.Fatalf("vsmlaunchtype 原本不存在时不应凭空创建")
	}
}

func TestPlanDisableCleansStaleSecEntry(t *testing.T) {
	s := newState(0)
	setDword(s, state.KeyDeviceGuard, "EnableVirtualizationBasedSecurity", 0)
	s.BCD.SecConfig = state.SecEntry{Exists: true, Description: bcd.SecDescription, Path: bcd.SecPath}
	s.BCD.BootMgr["bootsequence"] = state.BCDValue{Exists: true, Value: bcd.SecGUID}
	p := PlanDisable(s, nil, false)
	if got := ids(p); len(got) != 2 || got[0] != "bcd.bootseq.clear" || got[1] != "bcd.secconfig.delete" {
		t.Fatalf("应先清除 bootsequence、再删除条目，实际 %v", got)
	}
	for _, it := range p.Items {
		if len(it.Undo) == 0 {
			t.Fatalf("清理步骤 %s 需要撤销项", it.ID)
		}
	}
	if p.ModifiesConfig {
		t.Fatalf("仅清理遗留项不应标记 ModifiesConfig")
	}
}

func TestPlanDisableESPStateFromRecord(t *testing.T) {
	s := newState(2)
	setDword(s, state.KeyLsa, "LsaCfgFlags", 1)
	rec := &state.RunRecord{ESPFileCreated: true}
	p := PlanDisable(s, rec, false)
	if !p.ESP.Known || !p.ESP.Created {
		t.Fatalf("应从执行记录恢复 ESP 原始状态，实际 %+v", p.ESP)
	}
	if !hasID(p, "esp.backup") {
		t.Fatalf("深度阶段应保留备份步骤（执行器按记录决定是否跳过）")
	}
	if !p.ESP.Known || !p.ESP.Created {
		t.Fatalf("ESP 原始状态应来自记录: %+v", p.ESP)
	}
}

func TestPlanDisableDeepSkipsSatisfiedFields(t *testing.T) {
	s := newState(2)
	setDword(s, state.KeyDeviceGuard, "Locked", 1)
	s.BCD.SecConfig = state.SecEntry{
		Exists: true, Description: bcd.SecDescription, Path: bcd.SecPath,
		Device: "partition=Q:", LoadOptions: bcd.SecLoadOptions,
	}
	s.BCD.BootMgr["bootsequence"] = state.BCDValue{Exists: true, Value: bcd.SecGUID}
	p := PlanDisable(s, nil, false)
	if hasID(p, "bcd.secconfig.path") || hasID(p, "bcd.secconfig.loadoptions") || hasID(p, "bcd.bootseq.set") {
		t.Fatalf("已满足的字段/bootsequence 不应重复写入，实际 %v", ids(p))
	}
	if !hasID(p, "bcd.secconfig.device") {
		t.Fatalf("device 需要使用当次 ESP 盘符，应始终设置")
	}
}

func TestPlanRestoreDeletesNewValue(t *testing.T) {
	s := newState(0)
	setDword(s, state.KeyDeviceGuard, "EnableVirtualizationBasedSecurity", 0)
	sn := baseSnapshot()
	sn.Registry = []state.RegValue{{Key: state.KeyDeviceGuard,
		Name: "EnableVirtualizationBasedSecurity", Exists: false}}
	p := PlanRestore(s, sn, ESPPlan{})
	it, ok := item(p, "restore.reg.del.DeviceGuard.EnableVirtualizationBasedSecurity")
	if !ok {
		t.Fatalf("快照不存在该值时应删除，实际 %v", ids(p))
	}
	if len(it.Undo) != 1 || it.Undo[0].Action != ActRegWrite || it.Undo[0].Reg == nil || it.Undo[0].Reg.DwordOr(0) != 0 {
		t.Fatalf("删除的撤销项应按原类型写回当前值，实际 %+v", it.Undo)
	}
}

func TestPlanRestoreRestoresOriginalValue(t *testing.T) {
	s := newState(0)
	setDword(s, state.KeyDeviceGuard, "EnableVirtualizationBasedSecurity", 0)
	one := uint32(1)
	sn := baseSnapshot()
	sn.Registry = []state.RegValue{{Key: state.KeyDeviceGuard,
		Name: "EnableVirtualizationBasedSecurity", Exists: true, RegType: 4, Dword: &one}}
	p := PlanRestore(s, sn, ESPPlan{})
	it, ok := item(p, "restore.reg.DeviceGuard.EnableVirtualizationBasedSecurity")
	if !ok || it.Action != ActRegWrite || it.Reg == nil || it.Reg.DwordOr(0) != 1 {
		t.Fatalf("应把值写回 1，实际 %v", ids(p))
	}
}

func TestPlanRestoreStringValueUndo(t *testing.T) {
	s := newState(0)
	str := "enabled-by-policy"
	s.Registry = append(s.Registry, state.RegValue{Key: state.KeyDeviceGuard,
		Name: "EnableVirtualizationBasedSecurity", Exists: true, Type: "REG_SZ", Str: &str})
	one := uint32(1)
	sn := baseSnapshot()
	sn.Registry = []state.RegValue{{Key: state.KeyDeviceGuard,
		Name: "EnableVirtualizationBasedSecurity", Exists: true, RegType: 4, Dword: &one}}
	p := PlanRestore(s, sn, ESPPlan{})
	it, ok := item(p, "restore.reg.DeviceGuard.EnableVirtualizationBasedSecurity")
	if !ok || len(it.Undo) != 1 || it.Undo[0].Reg == nil || it.Undo[0].Reg.StrOr("") != str {
		t.Fatalf("非 DWORD 当前值的撤销项应保存原始字符串，实际 %v", ids(p))
	}
}

func TestPlanRestoreIdempotent(t *testing.T) {
	s := newState(0)
	setDword(s, state.KeyDeviceGuard, "EnableVirtualizationBasedSecurity", 0)
	s.BCD.Current["hypervisorlaunchtype"] = state.BCDValue{Exists: true, Value: "off"}
	zero := uint32(0)
	sn := baseSnapshot()
	sn.Registry = []state.RegValue{{Key: state.KeyDeviceGuard,
		Name: "EnableVirtualizationBasedSecurity", Exists: true, RegType: 4, Dword: &zero}}
	sn.BCD.Current["hypervisorlaunchtype"] = state.BCDValue{Exists: true, Value: "off"}
	if p := PlanRestore(s, sn, ESPPlan{}); !p.Empty() {
		t.Fatalf("状态与快照一致时应为空计划，实际 %v", ids(p))
	}
}

func TestPlanRestoreSecDeleteAfterBootseq(t *testing.T) {
	s := newState(0)
	s.BCD.SecConfig = state.SecEntry{Exists: true, Description: bcd.SecDescription, Path: bcd.SecPath}
	s.BCD.BootMgr["bootsequence"] = state.BCDValue{Exists: true, Value: bcd.SecGUID}
	sn := baseSnapshot()
	p := PlanRestore(s, sn, ESPPlan{})
	got := ids(p)
	if len(got) != 2 || got[0] != "restore.bcd.del.bootsequence" || got[1] != "restore.secconfig.delete" {
		t.Fatalf("必须先清 bootsequence 再删条目，实际 %v", got)
	}
	it, _ := item(p, "restore.secconfig.delete")
	if len(it.Undo) == 0 || it.Undo[0].Action != ActBCDCreate {
		t.Fatalf("删除条目的撤销项应能重建引导项，实际 %+v", it.Undo)
	}
}

func TestPlanRestoreRecreateBeforeBootseq(t *testing.T) {
	s := newState(0)
	sn := baseSnapshot()
	sn.BCD.SecConfig = state.SecEntry{Exists: true, Description: bcd.SecDescription,
		Path: bcd.SecPath, Device: "partition=X:", LoadOptions: "DISABLE-LSA-ISO"}
	sn.BCD.BootMgr["bootsequence"] = state.BCDValue{Exists: true, Value: bcd.SecGUID}
	p := PlanRestore(s, sn, ESPPlan{})
	got := ids(p)
	idxMount, idxCreate, idxBoot, idxUnmount := -1, -1, -1, -1
	for i, id := range got {
		switch id {
		case "restore.esp.mount":
			idxMount = i
		case "restore.secconfig.create":
			idxCreate = i
		case "restore.bcd.bootsequence":
			idxBoot = i
		case "restore.esp.unmount":
			idxUnmount = i
		}
	}
	if idxMount < 0 || idxCreate < 0 || idxBoot < 0 || idxUnmount < 0 {
		t.Fatalf("缺少关键步骤，实际 %v", got)
	}
	if !(idxMount < idxCreate && idxCreate < idxBoot && idxBoot < idxUnmount) {
		t.Fatalf("顺序应为 挂载 -> 建条目 -> bootsequence -> 卸载，实际 %v", got)
	}
}

func TestPlanRestoreDeviceUsesCurrentESP(t *testing.T) {
	s := newState(0)
	s.BCD.SecConfig = state.SecEntry{Exists: true, Description: bcd.SecDescription,
		Path: bcd.SecPath, Device: "partition=Y:", LoadOptions: bcd.SecLoadOptions}
	sn := baseSnapshot()
	sn.BCD.SecConfig = state.SecEntry{Exists: true, Description: bcd.SecDescription,
		Path: bcd.SecPath, Device: "partition=Z:", LoadOptions: bcd.SecLoadOptions}
	p := PlanRestore(s, sn, ESPPlan{})
	it, ok := item(p, "restore.secconfig.device")
	if !ok {
		t.Fatalf("应还原 device 字段，实际 %v", ids(p))
	}
	if it.Value != "partition={{ESP}}:" {
		t.Fatalf("device 应使用当次 ESP 盘符占位符，实际 %q", it.Value)
	}
	if len(it.Undo) != 1 || it.Undo[0].Value != "partition={{ESP}}:" {
		t.Fatalf("device 撤销项也应使用占位符，实际 %+v", it.Undo)
	}
	idxMount, idxDevice := -1, -1
	for i, id := range ids(p) {
		if id == "restore.esp.mount" {
			idxMount = i
		}
		if id == "restore.secconfig.device" {
			idxDevice = i
		}
	}
	if idxMount < 0 || idxDevice < 0 || idxMount > idxDevice {
		t.Fatalf("必须先挂载 ESP 再写 device，实际 %v", ids(p))
	}
}

func TestPlanRestoreDeletesAbsentField(t *testing.T) {
	s := newState(0)
	s.BCD.SecConfig = state.SecEntry{Exists: true, Description: bcd.SecDescription,
		Path: bcd.SecPath, Device: "partition=Y:", LoadOptions: bcd.SecLoadOptions}
	sn := baseSnapshot()
	no := false
	sn.BCD.SecConfig = state.SecEntry{Exists: true, Description: bcd.SecDescription,
		Path: bcd.SecPath, Device: "", DeviceSet: &no, LoadOptions: bcd.SecLoadOptions}
	p := PlanRestore(s, sn, ESPPlan{})
	it, ok := item(p, "restore.secconfig.device")
	if !ok || it.Action != ActBCDDelValue {
		t.Fatalf("快照中不存在的字段应删除，实际 %v", ids(p))
	}
	_ = it
}

func TestPlanRestoreDanglingSnapshotBootseq(t *testing.T) {
	s := newState(0)
	sn := baseSnapshot()
	sn.BCD.BootMgr["bootsequence"] = state.BCDValue{Exists: true, Value: bcd.SecGUID}
	p := PlanRestore(s, sn, ESPPlan{})
	for _, it := range p.Items {
		if it.Action == ActBCDSet && it.Name == "bootsequence" {
			t.Fatalf("快照自身悬空时不应把 bootsequence 写回")
		}
	}
	if !strings.Contains(notes(p), "悬空") {
		t.Fatalf("应说明快照中的 bootsequence 悬空，实际 notes: %v", p.Notes)
	}
}

func TestPlanRestoreIgnoresDiagnosticTargets(t *testing.T) {
	s := newState(0)
	zero := uint32(0)
	setDword(s, state.KeyDeviceGuard, "Locked", zero)
	sn := baseSnapshot()
	one := uint32(1)
	sn.Registry = []state.RegValue{
		{Key: state.KeyDeviceGuard, Name: "Locked", Exists: true, RegType: 4, Dword: &one},
		{Key: state.KeyPolicy, Name: "ConfigureSystemGuardLaunch", Exists: true, RegType: 4, Dword: &one},
	}
	if p := PlanRestore(s, sn, ESPPlan{}); !p.Empty() {
		t.Fatalf("只读诊断值不参与还原，实际 %v", ids(p))
	}
}

func TestPlanRestoreESP(t *testing.T) {
	s := newState(0)
	p := PlanRestore(s, baseSnapshot(), ESPPlan{Created: true})
	got := ids(p)
	if len(got) != 3 || got[0] != "restore.esp.mount" || got[1] != "restore.esp.delete" || got[2] != "restore.esp.unmount" {
		t.Fatalf("本工具创建的 ESP 文件应删除，实际 %v", got)
	}
	p2 := PlanRestore(s, baseSnapshot(), ESPPlan{Backup: `D:\code\VbsSwitch\backup\x.bak`})
	it, ok := item(p2, "restore.esp.restore")
	if !ok || it.Value == "" {
		t.Fatalf("有备份时应从备份还原，实际 %v", ids(p2))
	}
	if got2 := ids(p2); got2[0] != "restore.esp.mount" || got2[len(got2)-1] != "restore.esp.unmount" {
		t.Fatalf("ESP 操作应包在挂载/卸载之间，实际 %v", got2)
	}
}

func TestPlanRestoreSecConfigFieldDiff(t *testing.T) {
	s := newState(0)
	s.BCD.SecConfig = state.SecEntry{Exists: true, Description: bcd.SecDescription,
		Path: bcd.SecPath, Device: "partition=X:", LoadOptions: bcd.SecLoadOptions}
	sn := baseSnapshot()
	sn.BCD.SecConfig = state.SecEntry{Exists: true, Description: bcd.SecDescription,
		Path: bcd.SecPath, Device: "partition=Y:", LoadOptions: "DISABLE-LSA-ISO"}
	p := PlanRestore(s, sn, ESPPlan{})
	it, ok := item(p, "restore.secconfig.device")
	if !ok || it.Value != "partition={{ESP}}:" {
		t.Fatalf("两边都存在时应还原字段差异，实际 %v", ids(p))
	}
	lo, ok := item(p, "restore.secconfig.loadoptions")
	if !ok || lo.Value != "DISABLE-LSA-ISO" {
		t.Fatalf("loadoptions 差异应还原，实际 %v", ids(p))
	}
}

func TestPlanRestoreUniqueIDs(t *testing.T) {
	s := newState(0)
	zero := uint32(0)
	setDword(s, state.KeyDeviceGuard, "EnableVirtualizationBasedSecurity", zero)
	setDword(s, state.KeyPolicy, "EnableVirtualizationBasedSecurity", zero)
	one := uint32(1)
	sn := baseSnapshot()
	sn.Registry = []state.RegValue{
		{Key: state.KeyDeviceGuard, Name: "EnableVirtualizationBasedSecurity", Exists: true, RegType: 4, Dword: &one},
		{Key: state.KeyPolicy, Name: "EnableVirtualizationBasedSecurity", Exists: true, RegType: 4, Dword: &one},
	}
	p := PlanRestore(s, sn, ESPPlan{})
	seen := map[string]bool{}
	for _, id := range ids(p) {
		if seen[id] {
			t.Fatalf("步骤 ID 不应重复: %s", id)
		}
		seen[id] = true
	}
}

func TestPlanRestoreNonUEFINote(t *testing.T) {
	s := newState(0)
	s.Firmware = "BIOS"
	p := PlanRestore(s, baseSnapshot(), ESPPlan{Created: true})
	if !strings.Contains(notes(p), "不是 UEFI") {
		t.Fatalf("非 UEFI 时应提示无法处理 ESP，实际 notes: %v", p.Notes)
	}
}

func TestDeepPlanOrder(t *testing.T) {
	s := newState(2)
	setDword(s, state.KeyDeviceGuard, "Locked", 1)
	p := PlanDisable(s, nil, false)
	want := []string{
		"reg.vbs.off", "bcd.hypervisor",
		"esp.mount", "esp.backup", "esp.copy",
		"bcd.secconfig.create", "bcd.secconfig.path", "bcd.secconfig.device",
		"bcd.secconfig.loadoptions", "bcd.bootseq.set", "esp.unmount",
	}
	got := ids(p)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("深度计划顺序不符\n got=%v\nwant=%v", got, want)
	}
}
