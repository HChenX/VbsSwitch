package vbs

import (
	"fmt"
	"strconv"
	"strings"

	"vbsswitch/internal/bcd"
	"vbsswitch/internal/state"
)

// Item 是计划里的一步。planner 只产生数据，executor 才真正改系统。
type Item struct {
	ID     string
	Action string
	Key    string // 注册表路径 或 BCD 条目
	Name   string // 值名 / BCD 字段名 / ESP 相对路径
	Value  string // 目标值（DWORD 用十进制；ESP 盘符用 {{ESP}} 占位符）
	Title  string
	Detail string
	Undo   []Item

	// Reg 用于按原类型/原值还原注册表值（ActRegWrite）。
	Reg *state.RegValue
	// Resolved 记录执行时替换占位符后的实际写入值，供回读校验使用。
	Resolved string
}

const (
	ActRegSet      = "reg.set"
	ActRegWrite    = "reg.write"
	ActRegDel      = "reg.del"
	ActBCDSet      = "bcd.set"
	ActBCDDelValue = "bcd.delvalue"
	ActBCDCreate   = "bcd.create"
	ActBCDDelete   = "bcd.delete"
	ActESPMount    = "esp.mount"
	ActESPUnmount  = "esp.unmount"
	ActESPBackup   = "esp.backup"
	ActESPCopy     = "esp.copy"
	ActESPDelete   = "esp.delete"
	ActESPRestore  = "esp.restore"
)

// ESPPlan 是深度阶段需要的 ESP 原始状态（来自上一次已完成的执行记录）。
type ESPPlan struct {
	Known   bool   // 记录中已有原始状态信息
	Created bool   // 原始状态下 ESP 上没有 SecConfig.efi
	Backup  string // 原始文件的备份路径
}

// Plan 是一次操作的计划。
type Plan struct {
	Items []Item
	Deep  bool
	// WaitingReboot 表示上一轮深度阶段已写入、正在等待重启完成固件确认。
	// 这种情况下即使计划为空也不是“已完成”，不能按“已关闭”处理。
	WaitingReboot bool
	Notes         []string
	ESP           ESPPlan
	// ModifiesConfig 表示计划包含会改变 VBS/安全开关配置的写入（常规阶段或深度阶段）；
	// 仅清理遗留引导项的计划不改变安全开关配置，不需要新建关闭前基线快照。
	ModifiesConfig bool
}

// Empty 判断计划是否为空。
func (p *Plan) Empty() bool { return p == nil || len(p.Items) == 0 }

func (p *Plan) note(s string) { p.Notes = append(p.Notes, s) }

// recomputeModifiesConfig 按计划中的实际步骤计算是否会改安全开关配置：
// 仅清理遗留引导项/悬空 bootsequence 的步骤不改变安全开关配置，不需要新建基线快照。
func (p *Plan) recomputeModifiesConfig() {
	p.ModifiesConfig = false
	for _, it := range p.Items {
		switch it.ID {
		case "bcd.bootseq.clear", "bcd.secconfig.delete":
			continue
		}
		p.ModifiesConfig = true
		return
	}
}

func num(v uint32) string { return strconv.FormatUint(uint64(v), 10) }

func displayNum(v uint32, exists bool) string {
	if !exists {
		return "<不存在>"
	}
	return num(v)
}

func displayValue(v string, exists bool) string {
	if !exists {
		return "<未设置>"
	}
	return v
}

// dwordItem 生成写 DWORD 的步骤，并按原状态生成撤销项。
func dwordItem(id, key, name string, from uint32, fromExists bool, to uint32, title string) Item {
	it := Item{
		ID:     id,
		Action: ActRegSet,
		Key:    key,
		Name:   name,
		Value:  num(to),
		Title:  title,
		Detail: name + ": " + displayNum(from, fromExists) + " -> " + num(to),
	}
	undoTitle := "撤销: " + title
	if fromExists {
		it.Undo = []Item{{Action: ActRegSet, Key: key, Name: name, Value: num(from),
			Title: undoTitle, Detail: name + " 恢复为 " + num(from)}}
	} else {
		it.Undo = []Item{{Action: ActRegDel, Key: key, Name: name,
			Title: undoTitle, Detail: "删除 " + name}}
	}
	return it
}

func bcdSetItem(id, entry, name, from, to string, fromExists bool) Item {
	it := Item{
		ID:     id,
		Action: ActBCDSet,
		Key:    entry,
		Name:   name,
		Value:  to,
		Title:  "设置 BCD " + name,
		Detail: name + ": " + displayValue(from, fromExists) + " -> " + to,
	}
	undoTitle := "撤销 BCD " + name
	if fromExists {
		it.Undo = []Item{{Action: ActBCDSet, Key: entry, Name: name, Value: from,
			Title: undoTitle, Detail: name + " 恢复为 " + from}}
	} else {
		it.Undo = []Item{{Action: ActBCDDelValue, Key: entry, Name: name,
			Title: undoTitle, Detail: name + " 恢复为未设置"}}
	}
	return it
}

func bcdDeleteValueItem(id, entry, name, title, detail string, undo []Item) Item {
	return Item{ID: id, Action: ActBCDDelValue, Key: entry, Name: name,
		Title: title, Detail: detail, Undo: undo}
}

func pointsToSec(v string) bool {
	return strings.Contains(strings.ToLower(v), strings.ToLower(bcd.SecGUID))
}

// deviceValue 把 SecConfig 的 device 值规范化为当次 ESP 盘符占位符。
// 官方流程每次都用当次挂载的 ESP 盘符，旧盘符不能跨时间复用。
func deviceValue(v string) string {
	t := strings.TrimSpace(v)
	if strings.HasPrefix(strings.ToLower(t), "partition=") {
		return "partition={{ESP}}:"
	}
	return t
}

// restoreRegItem 按「当前状态 -> 快照」生成一个注册表还原步骤。
func restoreRegItem(want, cur state.RegValue) (Item, bool) {
	id := "restore.reg." + keyAlias(want.Key) + "." + want.Name
	if want.Exists {
		if cur.Exists && cur.SameAs(want) {
			return Item{}, false
		}
		it := Item{
			ID: id, Action: ActRegWrite, Key: want.Key, Name: want.Name,
			Reg:    &want,
			Title:  "还原 " + want.Name,
			Detail: want.Name + ": " + regValueString(cur) + " -> " + regValueString(want),
		}
		if cur.Exists {
			c := cur
			it.Undo = []Item{{Action: ActRegWrite, Key: want.Key, Name: want.Name, Reg: &c,
				Title: "撤销: 恢复 " + want.Name, Detail: want.Name + " 恢复为 " + regValueString(cur)}}
		} else {
			it.Undo = []Item{{Action: ActRegDel, Key: want.Key, Name: want.Name,
				Title: "撤销: 删除 " + want.Name, Detail: "删除 " + want.Name}}
		}
		return it, true
	}
	if !cur.Exists {
		return Item{}, false
	}
	c := cur
	it := Item{
		ID: "restore.reg.del." + keyAlias(want.Key) + "." + want.Name, Action: ActRegDel, Key: want.Key, Name: want.Name,
		Title:  "删除 " + want.Name,
		Detail: "删除 " + want.Name,
		Undo: []Item{{Action: ActRegWrite, Key: want.Key, Name: want.Name, Reg: &c,
			Title: "撤销: 恢复 " + want.Name, Detail: "恢复为 " + regValueString(cur)}},
	}
	return it, true
}

// PlanDisable 计算「关闭 VBS」的最小改动计划。
func PlanDisable(s *state.State, rec *state.RunRecord, forceDeep bool) *Plan {
	p := &Plan{}
	if rec != nil {
		backup := rec.ESPBackup
		if rec.ESPFileCreated {
			// 原始 ESP 上没有文件时不需要备份；忽略异常/陈旧的备份路径。
			backup = ""
		}
		p.ESP = ESPPlan{Known: rec.ESPFileCreated || backup != "",
			Created: rec.ESPFileCreated, Backup: backup}
		if rec.InProgress {
			p.note("上次执行未正常结束（被强制结束或断电），本轮按当前状态重新计算计划")
		}
	}

	needWork := s.Running() || s.VBSConfigured() || s.HVCIEnabled() || s.CredGuardEnabled() ||
		s.PolicySwitchesEnabled() || s.UEFILocked()

	if !needWork && !forceDeep {
		if pendingDeepStage(rec, s) {
			p.WaitingReboot = true
			p.note("上一轮深度阶段已执行但尚未重启确认，保留 SecConfig 引导项与 bootsequence；请先重启完成固件确认")
			return p
		}
		p.note("VBS 与内存完整性均未运行且未配置，无需改动")
		if items := cleanupSecItems(s); len(items) > 0 {
			p.note("检测到上次遗留的引导项，将一并清理")
			p.Items = append(p.Items, items...)
		}
		p.recomputeModifiesConfig()
		return p
	}

	// 常规阶段：策略开关值统一写 0。
	// 官方定义为「开关」的只有 EnableVirtualizationBasedSecurity / HypervisorEnforcedCodeIntegrity / LsaCfgFlags；
	// 模式值（如 Secure Launch）与未配置值（3=NotConfigured）不写。
	for _, t := range state.WritableTargets() {
		if t.Key != state.KeyPolicy {
			continue
		}
		v, ok := s.Get(t.Key, t.Name)
		if !ok || !v.Exists {
			continue
		}
		if v.Dword == nil {
			p.note("策略值 " + t.Name + " 类型不是 REG_DWORD，已跳过")
			continue
		}
		d := *v.Dword
		switch {
		case d == 0:
			continue
		case state.PolicyValueNotConfigured(t.Name, d):
			p.note("策略值 " + t.Name + " 为未配置(3)，保持不动")
		case state.PolicySwitchEnabled(t.Name, d):
			p.Items = append(p.Items, dwordItem("reg.policy."+t.Name, t.Key, t.Name,
				d, true, 0, "显式关闭策略 "+t.Name))
		default:
			p.note("策略值 " + t.Name + "=" + num(d) + " 不在官方语义内，已跳过")
		}
	}

	// 常规阶段：本地注册表。目标值都是 REG_DWORD 0。
	ensureZero := func(id, key, name, title string, required bool) {
		if !required {
			return
		}
		v, ok := s.Get(key, name)
		if !ok || !v.Exists {
			p.Items = append(p.Items, dwordItem(id, key, name, 0, false, 0, title))
			return
		}
		if v.Dword == nil {
			p.note(name + " 类型不是 REG_DWORD，已跳过")
			return
		}
		if *v.Dword == 0 {
			return
		}
		p.Items = append(p.Items, dwordItem(id, key, name, *v.Dword, true, 0, title))
	}
	ensureZero("reg.vbs.off", state.KeyDeviceGuard, "EnableVirtualizationBasedSecurity", "关闭 VBS 开关", true)
	ensureZero("reg.hvci.off", state.KeyHVCI, "Enabled", "关闭内存完整性", s.HVCIEnabled() || s.HVCIRunning())
	// 官方禁用 Credential Guard 要求显式写 LsaCfgFlags=0（删除可能无效）。
	ensureZero("reg.lsa.off", state.KeyLsa, "LsaCfgFlags", "显式关闭凭据保护（LsaCfgFlags=0）", s.CredGuardEnabled())
	// 场景键未在官方文档中作为禁用手段；仅在检测到已启用时写 0 作为补充。
	if v, ok := s.Get(state.KeyCredGuard, "Enabled"); ok && v.Exists && v.Dword != nil && *v.Dword != 0 {
		p.Items = append(p.Items, dwordItem("reg.cg.off", state.KeyCredGuard, "Enabled",
			*v.Dword, true, 0, "关闭凭据保护场景状态"))
	}

	// 常规阶段：启动配置。
	if hv, ok := s.BCD.Current["hypervisorlaunchtype"]; !ok || !hv.Exists || !strings.EqualFold(hv.Value, "off") {
		p.Items = append(p.Items, bcdSetItem("bcd.hypervisor", "{current}", "hypervisorlaunchtype",
			hv.Value, "off", hv.Exists))
	}
	if vsm, ok := s.BCD.Current["vsmlaunchtype"]; ok && vsm.Exists && !strings.EqualFold(vsm.Value, "off") {
		p.Items = append(p.Items, bcdSetItem("bcd.vsm", "{current}", "vsmlaunchtype", vsm.Value, "off", true))
	}

	// 深度阶段判定：UEFI 锁、上一轮已完成的常规/深度阶段无效、或 --deep。
	prevFailed := rec != nil && rec.Completed && (rec.StageA || rec.Deep) &&
		s.Running() && state.RebootedSince(rec)
	needDeep := forceDeep || s.UEFILocked() || prevFailed

	if !needDeep {
		if pendingDeepStage(rec, s) {
			p.WaitingReboot = true
			p.note("上一轮深度阶段已执行但尚未重启确认，保留 SecConfig 引导项与 bootsequence；请先重启完成固件确认")
			return p
		}
		if items := cleanupSecItems(s); len(items) > 0 {
			p.note("检测到上次遗留的引导项（或悬空的 bootsequence），将一并清理")
			p.Items = append(p.Items, items...)
		}
		p.recomputeModifiesConfig()
		return p
	}

	if !strings.EqualFold(s.Firmware, "UEFI") {
		p.note("当前固件不是 UEFI，无法使用 SecConfig 深度阶段；若仍有 UEFI 锁，需要进 BIOS 关闭")
		if items := cleanupSecItems(s); len(items) > 0 {
			p.note("检测到遗留的引导项（或悬空的 bootsequence），将一并清理")
			p.Items = append(p.Items, items...)
		}
		p.recomputeModifiesConfig()
		return p
	}

	p.Deep = true
	p.note("深度阶段会通过 SecConfig 改写固件中的 VBS/凭据保护持久化策略；该固件状态不在快照内，还原无法恢复")
	switch {
	case s.CGLocked() && !s.HVCILocked() && !s.VBSLocked():
		p.note("检测到 Credential Guard UEFI 锁，执行官方 SecConfig 流程")
	case rec != nil && rec.Deep && prevFailed:
		p.note("上次已执行深度阶段、重启后 VBS 仍在运行，本轮再次进入深度阶段；若仍无效，请按官方路径在 UEFI BIOS 关闭 Secure Boot")
	case prevFailed:
		p.note("上次已执行常规阶段、重启后 VBS 仍在运行，本轮自动升级到深度阶段")
	case forceDeep:
		p.note("已通过 --deep 强制启用深度阶段")
	}
	if kinds := s.LockKinds(); len(kinds) > 0 && !(s.CGLocked() && !s.HVCILocked() && !s.VBSLocked()) {
		p.note("检测到 UEFI 锁（" + strings.Join(kinds, "、") + "）：SecConfig 流程仅对 Credential Guard 有官方文档；" +
			"内存完整性/VBS 的 UEFI 锁官方建议在 UEFI BIOS 中关闭 Secure Boot 后处理，深度阶段属于尽力尝试，可能无效")
	}
	if s.BCD.SecConfig.Exists {
		p.note("已存在 SecConfig 引导项，深度阶段将改写其字段而不删除")
	}
	p.Items = append(p.Items, deepItems(s, p.ESP)...)
	p.recomputeModifiesConfig()
	return p
}

// pendingDeepStage 判断上一轮深度阶段是否已写入但尚未重启确认。
//
// 记录中的 Deep=true 表示深度阶段曾成功写入；后续常规重试即使失败也不能
// 抹掉这个事实。是否仍在等待确认最终以 {bootmgr} bootsequence 为准：
// 只有它会真正让下一次启动进入 SecConfig，重启后固件通常会清除该值。
// 不能仅凭 SecConfig 引导项存在就认定待确认：确认完成后条目仍会留在 BCD 中，
// 若再遇到运行时长判断失效，就会把已经完成的流程误判为待重启，永远不清理。
func pendingDeepStage(rec *state.RunRecord, s *state.State) bool {
	if rec == nil || !rec.Deep || state.RebootedSince(rec) {
		return false
	}
	bs, ok := s.BCD.BootMgr["bootsequence"]
	return ok && bs.Exists && pointsToSec(bs.Value)
}

// secEntryUndo 生成「重建 SecConfig 引导项」的撤销序列。
// dynamicDevice 为 true 时 device 使用当次 ESP 盘符占位符（还原路径已挂载 ESP）。
func secEntryUndo(sec state.SecEntry, dynamicDevice bool) []Item {
	desc := sec.Description
	if desc == "" {
		desc = bcd.SecDescription
	}
	u := []Item{{Action: ActBCDCreate, Key: bcd.SecGUID, Name: desc, Value: "osloader",
		Title: "撤销: 重建 SecConfig 引导项"}}
	for _, f := range []struct {
		name  string
		value string
		set   bool
	}{
		{"path", sec.Path, sec.FieldSet("path", sec.Path, sec.PathSet)},
		{"device", sec.Device, sec.FieldSet("device", sec.Device, sec.DeviceSet)},
		{"loadoptions", sec.LoadOptions, sec.FieldSet("loadoptions", sec.LoadOptions, sec.LoadOptionsSet)},
	} {
		if !f.set {
			continue
		}
		val := f.value
		if f.name == "device" && dynamicDevice {
			val = deviceValue(f.value)
		}
		u = append(u, Item{Action: ActBCDSet, Key: bcd.SecGUID, Name: f.name, Value: val,
			Title: "撤销: 恢复 SecConfig " + f.name})
	}
	return u
}

// danglingBootseqItem 处理「bootsequence 指向 SecGUID，但引导项可能已经不在了」这种状态。
// 它必须独立于 SecConfig.Exists 判断：条目被别处删掉、bootsequence 却还留着，正是最危险的组合。
func danglingBootseqItem(s *state.State) *Item {
	bs := s.BCD.BootMgr["bootsequence"]
	if !bs.Exists || !pointsToSec(bs.Value) {
		return nil
	}
	it := bcdDeleteValueItem("bcd.bootseq.clear", "{bootmgr}", "bootsequence",
		"清理遗留 bootsequence", "删除 {bootmgr} bootsequence（指向 "+bcd.SecGUID+"）",
		[]Item{{Action: ActBCDSet, Key: "{bootmgr}", Name: "bootsequence", Value: bs.Value,
			Title: "撤销: 恢复 bootsequence", Detail: "恢复为 " + bs.Value}})
	return &it
}

func cleanupSecItems(s *state.State) []Item {
	var out []Item
	if it := danglingBootseqItem(s); it != nil {
		out = append(out, *it)
	}
	if s.BCD.SecConfig.Exists {
		out = append(out, Item{
			ID: "bcd.secconfig.delete", Action: ActBCDDelete, Key: bcd.SecGUID,
			Title:  "清理遗留 SecConfig 引导项",
			Detail: "删除 " + bcd.SecGUID,
			Undo:   secEntryUndo(s.BCD.SecConfig, false),
		})
	}
	return out
}

// deepItems 是 UEFI 锁场景下的一整套 SecConfig 步骤，顺序不可调换：
// 挂载 -> 备份 -> 复制 -> 建项 -> 设置字段 -> 最后设 bootsequence -> 卸载。
// 已满足的字段与 bootsequence 不重复写入。
func deepItems(s *state.State, esp ESPPlan) []Item {
	var out []Item
	out = append(out, Item{ID: "esp.mount", Action: ActESPMount, Title: "挂载 EFI 系统分区"})
	out = append(out, Item{ID: "esp.backup", Action: ActESPBackup,
		Name: bcd.SecPath, Title: "备份 ESP 上原有的 SecConfig.efi（已有可用备份时跳过）"})
	// 必须把文件真正复制到 ESP：bootsequence 会指向它，文件不在就无法启动。
	out = append(out, Item{ID: "esp.copy", Action: ActESPCopy,
		Name: bcd.SecPath, Title: "把系统 SecConfig.efi 复制到 ESP"})

	pre := s.BCD.SecConfig
	if !pre.Exists {
		out = append(out, Item{
			ID: "bcd.secconfig.create", Action: ActBCDCreate, Key: bcd.SecGUID,
			Name: bcd.SecDescription, Value: "osloader",
			Title:  "创建 SecConfig 引导项",
			Detail: "bcdedit /create " + bcd.SecGUID + " /d \"" + bcd.SecDescription + "\" /application osloader",
			Undo: []Item{{Action: ActBCDDelete, Key: bcd.SecGUID,
				Title: "撤销: 删除 SecConfig 引导项"}},
		})
	}

	fieldItem := func(id, name, value, title string) Item {
		it := Item{ID: id, Action: ActBCDSet, Key: bcd.SecGUID, Name: name, Value: value,
			Title: title, Detail: "设置 " + name + " = " + value}
		if pre.Exists {
			old := map[string]string{"path": pre.Path, "device": pre.Device, "loadoptions": pre.LoadOptions}[name]
			if old != "" {
				it.Undo = []Item{{Action: ActBCDSet, Key: bcd.SecGUID, Name: name, Value: old,
					Title: "撤销: 恢复 " + name, Detail: name + " 恢复为 " + old}}
			} else {
				it.Undo = []Item{{Action: ActBCDDelValue, Key: bcd.SecGUID, Name: name,
					Title: "撤销: 恢复 " + name, Detail: name + " 恢复为未设置"}}
			}
		}
		return it
	}
	if !pre.Exists || !strings.EqualFold(strings.TrimSpace(pre.Path), strings.TrimSpace(bcd.SecPath)) {
		out = append(out, fieldItem("bcd.secconfig.path", "path", bcd.SecPath, "设置 SecConfig 路径"))
	}
	dev := fieldItem("bcd.secconfig.device", "device", "partition={{ESP}}:", "设置 SecConfig 设备")
	dev.Detail = "设置 device = partition=<EFI 盘符>:"
	out = append(out, dev)
	if !pre.Exists || !strings.EqualFold(strings.TrimSpace(pre.LoadOptions), strings.TrimSpace(bcd.SecLoadOptions)) {
		out = append(out, fieldItem("bcd.secconfig.loadoptions", "loadoptions", bcd.SecLoadOptions, "设置 SecConfig 启动参数"))
	}

	bs := s.BCD.BootMgr["bootsequence"]
	if !bs.Exists || !strings.EqualFold(strings.TrimSpace(bs.Value), bcd.SecGUID) {
		item := Item{
			ID: "bcd.bootseq.set", Action: ActBCDSet, Key: "{bootmgr}", Name: "bootsequence", Value: bcd.SecGUID,
			Title:  "设置下次启动进入 SecConfig",
			Detail: "bootsequence: " + displayValue(bs.Value, bs.Exists) + " -> " + bcd.SecGUID,
		}
		if bs.Exists {
			item.Undo = []Item{{Action: ActBCDSet, Key: "{bootmgr}", Name: "bootsequence", Value: bs.Value,
				Title: "撤销: 恢复 bootsequence", Detail: "恢复为 " + bs.Value}}
		} else {
			item.Undo = []Item{{Action: ActBCDDelValue, Key: "{bootmgr}", Name: "bootsequence",
				Title: "撤销: 删除 bootsequence", Detail: "恢复为未设置"}}
		}
		out = append(out, item)
	}
	out = append(out, Item{ID: "esp.unmount", Action: ActESPUnmount, Title: "卸载 EFI 系统分区"})
	return out
}

// PlanRestore 计算「还原到快照状态」的差异计划。
// 重建条目：注册表 -> BCD hyper/vsm -> 挂载 ESP（如需要）-> SecConfig 条目/字段 -> ESP 文件 -> bootsequence -> 卸载。
// 删除条目：注册表 -> BCD hyper/vsm -> 挂载 ESP（如需要）-> 清 bootsequence -> 删条目 -> ESP 文件 -> 卸载。
func PlanRestore(s *state.State, sn *state.Snapshot, esp ESPPlan) *Plan {
	p := &Plan{ESP: esp}

	for _, want := range sn.Registry {
		if !state.IsWritableTarget(want.Key, want.Name) {
			continue
		}
		cur, ok := s.Get(want.Key, want.Name)
		if !ok {
			p.note("当前状态缺少 " + want.Name + "，已跳过该项")
			continue
		}
		if it, ok := restoreRegItem(want, cur); ok {
			p.Items = append(p.Items, it)
		}
	}

	p.Items = append(p.Items, restoreBCD(s, sn, "{current}", "hypervisorlaunchtype")...)
	p.Items = append(p.Items, restoreBCD(s, sn, "{current}", "vsmlaunchtype")...)

	uefi := strings.EqualFold(s.Firmware, "UEFI")
	wantSec := sn.BCD.SecConfig
	curSec := s.BCD.SecConfig
	wantBoot := sn.BCD.BootMgr["bootsequence"]
	curBoot := s.BCD.BootMgr["bootsequence"]

	deviceNeedsMount := wantSec.Exists && wantSec.FieldSet("device", wantSec.Device, wantSec.DeviceSet)
	espFileAction := esp.Created || esp.Backup != ""
	needMount := uefi && (deviceNeedsMount || espFileAction)

	if needMount {
		p.Items = append(p.Items, Item{
			ID: "restore.esp.mount", Action: ActESPMount, Title: "挂载 EFI 系统分区",
			Undo: []Item{{Action: ActESPUnmount, Title: "撤销: 卸载 EFI 系统分区"}},
		})
	}

	var secItems []Item
	if wantSec.Exists && !curSec.Exists {
		secItems = append(secItems, Item{ID: "restore.secconfig.create", Action: ActBCDCreate,
			Key: bcd.SecGUID, Name: wantSec.Description, Value: "osloader",
			Title: "重建 SecConfig 引导项",
			Undo:  []Item{{Action: ActBCDDelete, Key: bcd.SecGUID, Title: "撤销: 删除重建的引导项"}}})
	}
	if wantSec.Exists {
		secItems = append(secItems, secFieldItems(wantSec, curSec, curSec.Exists, uefi)...)
	}
	p.Items = append(p.Items, secItems...)

	bootItem := restoreBCD(s, sn, "{bootmgr}", "bootsequence")
	if wantBoot.Exists && pointsToSec(wantBoot.Value) && !wantSec.Exists {
		// 快照自身是悬空状态：不能把指向不存在条目的 bootsequence 还原回来。
		if curBoot.Exists {
			p.note("快照中的 bootsequence 悬空（指向不存在的 SecConfig 条目），已改为清除")
			bootItem = []Item{bcdDeleteValueItem("restore.bcd.clear.bootsequence", "{bootmgr}", "bootsequence",
				"清除悬空 bootsequence", "删除 {bootmgr} bootsequence", []Item{{Action: ActBCDSet,
					Key: "{bootmgr}", Name: "bootsequence", Value: curBoot.Value,
					Title: "撤销: 恢复 bootsequence", Detail: "恢复为 " + curBoot.Value}})}
		} else {
			p.note("快照中的 bootsequence 悬空（指向不存在的 SecConfig 条目），当前已不存在，无需处理")
			bootItem = nil
		}
	}

	if wantSec.Exists {
		// 重建/改写的条目：先还原 ESP 文件，再写 bootsequence，确保引用生效时文件已就位。
		if uefi && esp.Backup != "" {
			p.Items = append(p.Items,
				Item{ID: "restore.esp.restore", Action: ActESPRestore, Name: bcd.SecPath,
					Value: esp.Backup, Title: "从备份还原 ESP 上原有的 SecConfig.efi",
					Detail: "backup: " + esp.Backup})
		}
		p.Items = append(p.Items, bootItem...)
	} else {
		// 删除方向：先清 bootsequence，再删条目，最后删 ESP 文件，避免任何时刻留下悬空引用。
		p.Items = append(p.Items, bootItem...)
		if curSec.Exists {
			p.Items = append(p.Items, Item{ID: "restore.secconfig.delete", Action: ActBCDDelete,
				Key: bcd.SecGUID, Title: "删除 SecConfig 引导项", Detail: "关闭前不存在，现在删除",
				Undo: secEntryUndo(curSec, needMount)})
		}
		if uefi {
			switch {
			case esp.Created:
				p.Items = append(p.Items,
					Item{ID: "restore.esp.delete", Action: ActESPDelete, Key: bcd.SecGUID,
						Name: bcd.SecPath, Title: "删除本工具复制的 SecConfig.efi"})
			case esp.Backup != "":
				p.Items = append(p.Items,
					Item{ID: "restore.esp.restore", Action: ActESPRestore, Name: bcd.SecPath,
						Value: esp.Backup, Title: "从备份还原 ESP 上原有的 SecConfig.efi",
						Detail: "backup: " + esp.Backup})
			}
		}
	}
	if !uefi && (esp.Created || esp.Backup != "") {
		p.note("当前固件不是 UEFI，无法处理 ESP 上的 SecConfig.efi；如需要请手动恢复 backup 目录中的文件")
	}
	if wantSec.Exists && deviceNeedsMount && !uefi {
		p.note("当前固件不是 UEFI，device 只能按快照原值写回，无法改用当次盘符")
	}

	if needMount {
		p.Items = append(p.Items, Item{ID: "restore.esp.unmount", Action: ActESPUnmount, Title: "卸载 EFI 系统分区"})
	}

	if len(p.Items) == 0 && len(p.Notes) == 0 {
		p.note("当前状态与快照一致，无需还原任何项")
	}
	return p
}

// secFieldItems 生成 SecConfig 字段差异项。
// entryExisted 为 false 时是新建条目的初始化，不生成撤销项。
// dynamicDevice 为 true 时 device 使用当次 ESP 盘符占位符。
func secFieldItems(want, cur state.SecEntry, entryExisted bool, dynamicDevice bool) []Item {
	type field struct {
		name    string
		want    string
		wantSet bool
		cur     string
		curSet  bool
	}
	fields := []field{
		{"description", want.Description, want.FieldSet("description", want.Description, want.DescriptionSet),
			cur.Description, cur.FieldSet("description", cur.Description, cur.DescriptionSet)},
		{"path", want.Path, want.FieldSet("path", want.Path, want.PathSet),
			cur.Path, cur.FieldSet("path", cur.Path, cur.PathSet)},
		{"device", want.Device, want.FieldSet("device", want.Device, want.DeviceSet),
			cur.Device, cur.FieldSet("device", cur.Device, cur.DeviceSet)},
		{"loadoptions", want.LoadOptions, want.FieldSet("loadoptions", want.LoadOptions, want.LoadOptionsSet),
			cur.LoadOptions, cur.FieldSet("loadoptions", cur.LoadOptions, cur.LoadOptionsSet)},
	}
	var out []Item
	for _, f := range fields {
		id := "restore.secconfig." + f.name
		if !f.wantSet {
			if !f.curSet {
				continue
			}
			it := Item{ID: id, Action: ActBCDDelValue, Key: bcd.SecGUID, Name: f.name,
				Title: "删除 SecConfig " + f.name, Detail: "关闭前不存在该字段，现在删除"}
			if entryExisted {
				it.Undo = []Item{{Action: ActBCDSet, Key: bcd.SecGUID, Name: f.name, Value: f.cur,
					Title: "撤销: 恢复 " + f.name, Detail: "恢复为 " + f.cur}}
			}
			out = append(out, it)
			continue
		}
		target := f.want
		numeric := false
		if f.name == "device" && dynamicDevice {
			target = deviceValue(f.want)
			numeric = true
		}
		if f.curSet && !numeric && strings.EqualFold(strings.TrimSpace(f.want), strings.TrimSpace(f.cur)) {
			continue
		}
		it := Item{ID: id, Action: ActBCDSet, Key: bcd.SecGUID, Name: f.name, Value: target,
			Title:  "还原 SecConfig " + f.name,
			Detail: f.name + ": " + f.cur + " -> " + target}
		if f.name == "device" && numeric {
			it.Detail = "device: " + f.cur + " -> partition=<EFI 盘符>:"
		}
		if entryExisted {
			if f.curSet {
				undoVal := f.cur
				if f.name == "device" && dynamicDevice {
					undoVal = deviceValue(f.cur)
				}
				it.Undo = []Item{{Action: ActBCDSet, Key: bcd.SecGUID, Name: f.name, Value: undoVal,
					Title: "撤销: 恢复 " + f.name, Detail: f.name + " 恢复为 " + f.cur}}
			} else {
				it.Undo = []Item{{Action: ActBCDDelValue, Key: bcd.SecGUID, Name: f.name,
					Title: "撤销: 恢复 " + f.name, Detail: f.name + " 恢复为未设置"}}
			}
		}
		out = append(out, it)
	}
	return out
}

// keyAlias 把长注册表路径压成短别名，避免步骤 ID 过长。
func keyAlias(key string) string {
	i := strings.LastIndex(key, "\\")
	if i < 0 || i+1 >= len(key) {
		return key
	}
	alias := key[i+1:]
	if strings.HasPrefix(strings.ToLower(key), "software\\") {
		return "policy." + alias
	}
	return alias
}

func restoreBCD(s *state.State, sn *state.Snapshot, entry, name string) []Item {
	var want, cur state.BCDValue
	if entry == "{bootmgr}" {
		want = sn.BCD.BootMgr[name]
		cur = s.BCD.BootMgr[name]
	} else {
		want = sn.BCD.Current[name]
		cur = s.BCD.Current[name]
	}
	if want.Exists {
		if cur.Exists && strings.EqualFold(cur.Value, want.Value) {
			return nil
		}
		it := Item{
			ID: "restore.bcd." + name, Action: ActBCDSet, Key: entry, Name: name, Value: want.Value,
			Title:  "还原 BCD " + name,
			Detail: name + ": " + displayValue(cur.Value, cur.Exists) + " -> " + want.Value,
		}
		if cur.Exists {
			it.Undo = []Item{{Action: ActBCDSet, Key: entry, Name: name, Value: cur.Value,
				Title: "撤销: 恢复 BCD " + name, Detail: "恢复为 " + cur.Value}}
		} else {
			it.Undo = []Item{{Action: ActBCDDelValue, Key: entry, Name: name,
				Title: "撤销: 删除 BCD " + name, Detail: "恢复为未设置"}}
		}
		return []Item{it}
	}
	if cur.Exists {
		return []Item{bcdDeleteValueItem("restore.bcd.del."+name, entry, name,
			"还原 BCD "+name+"（删除）", name+": "+cur.Value+" -> <未设置>",
			[]Item{{Action: ActBCDSet, Key: entry, Name: name, Value: cur.Value,
				Title: "撤销: 恢复 BCD " + name, Detail: "恢复为 " + cur.Value}})}
	}
	return nil
}

func regValueString(v state.RegValue) string {
	if !v.Exists {
		return "<不存在>"
	}
	if v.Dword != nil {
		return num(*v.Dword)
	}
	if v.Str != nil {
		return *v.Str
	}
	if len(v.Data) > 0 {
		return fmt.Sprintf("<二进制 %d 字节>", len(v.Data))
	}
	return "<空>"
}
