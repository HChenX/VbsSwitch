package vbs

import (
	"strconv"
	"strings"

	"vbsswitch/internal/bcd"
	"vbsswitch/internal/state"
)

// 计划里的一步。planner 只产生数据，executor 才真正改系统。
type Item struct {
	ID     string
	Action string
	Key    string // 注册表路径 或 BCD 条目
	Name   string // 值名 / BCD 字段名 / ESP 相对路径
	Value  string // 目标值（DWORD 用十进制；ESP 路径为占位符时由执行器替换）
	Title  string
	Detail string
	Undo   []Item
}

const (
	ActRegSet      = "reg.set"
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
	Notes []string
	ESP   ESPPlan
	// ModifiesConfig 表示计划包含会改变配置的写入（S1-S3/深度阶段）；
	// 只清理遗留引导项的计划不改变系统配置，不需要新建关闭前基线快照。
	ModifiesConfig bool
}

// Empty 判断计划是否为空。
func (p *Plan) Empty() bool { return p == nil || len(p.Items) == 0 }

func (p *Plan) note(s string) { p.Notes = append(p.Notes, s) }

func num(v uint32) string { return strconv.FormatUint(uint64(v), 10) }

func displayNum(v uint32, exists bool) string {
	if !exists {
		return "<不存在>"
	}
	return num(v)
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

// regDeleteItem 生成删除注册表值的步骤。
func regDeleteItem(id, key, name, title string, undo []Item) Item {
	return Item{
		ID: id, Action: ActRegDel, Key: key, Name: name, Title: title,
		Detail: "删除 " + name, Undo: undo,
	}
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

func displayValue(v string, exists bool) string {
	if !exists {
		return "<未设置>"
	}
	return v
}

func pointsToSec(v string) bool {
	return strings.Contains(strings.ToLower(v), strings.ToLower(bcd.SecGUID))
}

// PlanDisable 计算「关闭 VBS」的最小改动计划。
func PlanDisable(s *state.State, rec *state.RunRecord, forceDeep bool) *Plan {
	p := &Plan{}
	if rec != nil {
		p.ESP = ESPPlan{Known: rec.ESPFileCreated || rec.ESPBackup != "",
			Created: rec.ESPFileCreated, Backup: rec.ESPBackup}
		if rec.InProgress {
			p.note("上次执行未正常结束（被强制结束或断电），本轮按当前状态重新计算计划")
		}
	}

	needWork := s.Running() || s.HVCIEnabled() || s.CredGuardEnabled() ||
		s.PolicySwitchesEnabled() || s.UEFILocked()

	if !needWork && !forceDeep {
		p.note("VBS 与内存完整性均未运行，无需改动")
		if items := cleanupSecItems(s); len(items) > 0 {
			p.note("检测到上次遗留的引导项，将一并清理")
			p.Items = append(p.Items, items...)
		}
		return p
	}
	p.ModifiesConfig = true

	// S1：策略开关值统一写 0。只处理官方定义为「开关」的值；
	// Secure Launch / 机器身份隔离等是模式值，0 不代表关闭，不在此处理。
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
		if *v.Dword != 0 {
			p.Items = append(p.Items, dwordItem("reg.policy."+t.Name, t.Key, t.Name,
				*v.Dword, true, 0, "显式关闭策略 "+t.Name))
		}
	}

	// S2：本地注册表。目标值都是 REG_DWORD 0。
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

	// S3：启动配置。
	if hv, ok := s.BCD.Current["hypervisorlaunchtype"]; !ok || !hv.Exists || !strings.EqualFold(hv.Value, "off") {
		p.Items = append(p.Items, bcdSetItem("bcd.hypervisor", "{current}", "hypervisorlaunchtype",
			hv.Value, "off", hv.Exists))
	}
	if vsm, ok := s.BCD.Current["vsmlaunchtype"]; ok && vsm.Exists && !strings.EqualFold(vsm.Value, "off") {
		p.Items = append(p.Items, bcdSetItem("bcd.vsm", "{current}", "vsmlaunchtype", vsm.Value, "off", true))
	}

	// 深度阶段判定：UEFI 锁、上一轮已完成的常规阶段无效、或 --deep。
	prevFailed := rec != nil && rec.Completed && (rec.StageA || rec.Deep) &&
		s.Running() && state.RebootedSince(rec)
	needDeep := forceDeep || s.UEFILocked() || prevFailed

	if !needDeep {
		if items := cleanupSecItems(s); len(items) > 0 {
			p.note("检测到上次遗留的引导项（或悬空的 bootsequence），将一并清理")
			p.Items = append(p.Items, items...)
		}
		return p
	}

	if !strings.EqualFold(s.Firmware, "UEFI") {
		p.note("当前固件不是 UEFI，无法使用 SecConfig 深度阶段；若仍有 UEFI 锁，需要进 BIOS 关闭")
		return p
	}

	p.Deep = true
	switch {
	case s.CGLocked() && !s.HVCILocked() && !s.VBSLocked():
		p.note("检测到 Credential Guard UEFI 锁，执行官方 SecConfig 流程")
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
	if len(p.Items) == 0 && s.Running() {
		p.note("未发现可执行的改动，但 VBS 仍在运行；请检查策略或固件锁")
	}
	return p
}

// secEntryUndo 生成「重建 SecConfig 引导项」的撤销序列。
func secEntryUndo(sec state.SecEntry) []Item {
	desc := sec.Description
	if desc == "" {
		desc = bcd.SecDescription
	}
	u := []Item{{Action: ActBCDCreate, Key: bcd.SecGUID, Name: desc, Value: "osloader",
		Title: "撤销: 重建 SecConfig 引导项"}}
	for _, f := range []struct{ name, value string }{
		{"path", sec.Path}, {"device", sec.Device}, {"loadoptions", sec.LoadOptions},
	} {
		if f.value != "" {
			u = append(u, Item{Action: ActBCDSet, Key: bcd.SecGUID, Name: f.name, Value: f.value,
				Title: "撤销: 恢复 SecConfig " + f.name})
		}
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
			Undo:   secEntryUndo(s.BCD.SecConfig),
		})
	}
	return out
}

// deepItems 是 UEFI 锁场景下的一整套 SecConfig 步骤，顺序不可调换：
// 挂载 -> 备份 -> 复制 -> 建项 -> 设置字段 -> 最后设 bootsequence -> 卸载。
func deepItems(s *state.State, esp ESPPlan) []Item {
	var out []Item
	out = append(out, Item{ID: "esp.mount", Action: ActESPMount, Title: "挂载 EFI 系统分区"})
	if !esp.Known {
		out = append(out, Item{ID: "esp.backup", Action: ActESPBackup,
			Name: bcd.SecPath, Title: "备份 ESP 上原有的 SecConfig.efi"})
	}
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
	out = append(out, fieldItem("bcd.secconfig.path", "path", bcd.SecPath, "设置 SecConfig 路径"))
	dev := fieldItem("bcd.secconfig.device", "device", "partition={{ESP}}:", "设置 SecConfig 设备")
	dev.Detail = "设置 device = partition=<EFI 盘符>:"
	out = append(out, dev)
	out = append(out, fieldItem("bcd.secconfig.loadoptions", "loadoptions", bcd.SecLoadOptions, "设置 SecConfig 启动参数"))

	bs := s.BCD.BootMgr["bootsequence"]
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
	out = append(out, Item{ID: "esp.unmount", Action: ActESPUnmount, Title: "卸载 EFI 系统分区"})
	return out
}

// PlanRestore 计算「还原到快照状态」的差异计划。
func PlanRestore(s *state.State, sn *state.Snapshot, esp ESPPlan) *Plan {
	p := &Plan{ESP: esp}
	allowed := map[string]bool{}
	for _, t := range state.WritableTargets() {
		allowed[t.Key+"|"+t.Name] = true
	}

	for _, want := range sn.Registry {
		if !allowed[want.Key+"|"+want.Name] {
			continue
		}
		cur, ok := s.Get(want.Key, want.Name)
		if !ok {
			p.note("当前状态缺少 " + want.Name + "，已跳过该项")
			continue
		}
		if want.Exists {
			if want.Dword == nil {
				p.note("快照中的 " + want.Name + " 不是 DWORD，本工具不还原该类型，已跳过")
				continue
			}
			if cur.Exists && cur.Dword != nil && *cur.Dword == *want.Dword {
				continue
			}
			it := dwordItem("restore.reg."+keyAlias(want.Key)+"."+want.Name, want.Key, want.Name,
				cur.DwordOr(0), cur.Exists && cur.Dword != nil, *want.Dword, "还原 "+want.Name)
			it.Detail = want.Name + ": " + curString(cur) + " -> " + regValueString(want)
			p.Items = append(p.Items, it)
			continue
		}
		if !cur.Exists {
			continue
		}
		undo := []Item{}
		if cur.Dword != nil {
			undo = append(undo, Item{Action: ActRegSet, Key: want.Key, Name: want.Name, Value: num(*cur.Dword),
				Title: "撤销: 恢复 " + want.Name, Detail: "恢复为 " + num(*cur.Dword)})
		}
		p.Items = append(p.Items, regDeleteItem("restore.reg.del."+keyAlias(want.Key)+"."+want.Name,
			want.Key, want.Name, "删除 "+want.Name, undo))
	}

	p.Items = append(p.Items, restoreBCD(s, sn, "{current}", "hypervisorlaunchtype")...)
	p.Items = append(p.Items, restoreBCD(s, sn, "{current}", "vsmlaunchtype")...)

	curSec := s.BCD.SecConfig
	wantSec := sn.BCD.SecConfig
	var secItems []Item
	switch {
	case !wantSec.Exists && curSec.Exists:
		// 删除动作放到 bootsequence 处理之后，避免留下悬空引用。
	case wantSec.Exists && !curSec.Exists:
		secItems = append(secItems, Item{ID: "restore.secconfig.create", Action: ActBCDCreate,
			Key: bcd.SecGUID, Name: wantSec.Description, Value: "osloader",
			Title: "重建 SecConfig 引导项",
			Undo:  []Item{{Action: ActBCDDelete, Key: bcd.SecGUID, Title: "撤销: 删除重建的引导项"}}})
		secItems = append(secItems, secFieldItems(wantSec, state.SecEntry{}, false)...)
	case wantSec.Exists && curSec.Exists:
		secItems = append(secItems, secFieldItems(wantSec, curSec, true)...)
	}

	wantBoot := sn.BCD.BootMgr["bootsequence"]
	curBoot := s.BCD.BootMgr["bootsequence"]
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
		p.Items = append(p.Items, secItems...)
		p.Items = append(p.Items, bootItem...)
	} else {
		p.Items = append(p.Items, bootItem...)
		if curSec.Exists {
			p.Items = append(p.Items, Item{ID: "restore.secconfig.delete", Action: ActBCDDelete,
				Key: bcd.SecGUID, Title: "删除 SecConfig 引导项", Detail: "关闭前不存在，现在删除",
				Undo: secEntryUndo(curSec)})
		}
	}

	// ESP 上的 SecConfig.efi：本工具新建的删掉；原本就有备份的还原回去。
	if strings.EqualFold(s.Firmware, "UEFI") {
		switch {
		case esp.Created:
			p.Items = append(p.Items,
				Item{ID: "restore.esp.mount", Action: ActESPMount, Title: "挂载 EFI 系统分区",
					Undo: []Item{{Action: ActESPUnmount, Title: "撤销: 卸载 EFI 系统分区"}}},
				Item{ID: "restore.esp.delete", Action: ActESPDelete, Key: bcd.SecGUID,
					Name: bcd.SecPath, Title: "删除本工具复制的 SecConfig.efi"},
				Item{ID: "restore.esp.unmount", Action: ActESPUnmount, Title: "卸载 EFI 系统分区"},
			)
		case esp.Backup != "":
			p.Items = append(p.Items,
				Item{ID: "restore.esp.mount", Action: ActESPMount, Title: "挂载 EFI 系统分区",
					Undo: []Item{{Action: ActESPUnmount, Title: "撤销: 卸载 EFI 系统分区"}}},
				Item{ID: "restore.esp.restore", Action: ActESPRestore, Name: bcd.SecPath,
					Value: esp.Backup, Title: "从备份还原 ESP 上原有的 SecConfig.efi",
					Detail: "backup: " + esp.Backup},
				Item{ID: "restore.esp.unmount", Action: ActESPUnmount, Title: "卸载 EFI 系统分区"},
			)
		}
	} else if esp.Created || esp.Backup != "" {
		p.note("当前固件不是 UEFI，无法处理 ESP 上的 SecConfig.efi；如需要请手动恢复 backup 目录中的文件")
	}

	if len(p.Items) == 0 && len(p.Notes) == 0 {
		p.note("当前状态与快照一致，无需还原任何项")
	}
	return p
}

// secFieldItems 生成 SecConfig 字段差异项；entryExisted 为 false 时是新建条目的初始化，不生成撤销项。
func secFieldItems(want, cur state.SecEntry, entryExisted bool) []Item {
	var out []Item
	fields := []struct{ name, want, cur string }{
		{"path", want.Path, cur.Path},
		{"device", want.Device, cur.Device},
		{"loadoptions", want.LoadOptions, cur.LoadOptions},
		{"description", want.Description, cur.Description},
	}
	for _, f := range fields {
		if strings.TrimSpace(f.want) == "" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(f.want), strings.TrimSpace(f.cur)) {
			continue
		}
		it := Item{ID: "restore.secconfig." + f.name, Action: ActBCDSet, Key: bcd.SecGUID,
			Name: f.name, Value: f.want, Title: "还原 SecConfig " + f.name,
			Detail: f.name + ": " + f.cur + " -> " + f.want}
		if entryExisted {
			if strings.TrimSpace(f.cur) == "" {
				it.Undo = []Item{{Action: ActBCDDelValue, Key: bcd.SecGUID, Name: f.name,
					Title: "撤销: 恢复 " + f.name, Detail: f.name + " 恢复为未设置"}}
			} else {
				it.Undo = []Item{{Action: ActBCDSet, Key: bcd.SecGUID, Name: f.name, Value: f.cur,
					Title: "撤销: 恢复 " + f.name, Detail: f.name + " 恢复为 " + f.cur}}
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
	// DeviceGuard 在本地键与策略键下同名，用路径前缀区分。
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
	if v.Dword != nil {
		return num(*v.Dword)
	}
	if v.Str != nil {
		return *v.Str
	}
	return ""
}

func curString(v state.RegValue) string {
	if !v.Exists {
		return "<不存在>"
	}
	if v.Dword != nil {
		return num(*v.Dword)
	}
	if v.Str != nil {
		return *v.Str
	}
	return "<二进制>"
}
