package vbs

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"vbsswitch/internal/bcd"
	"vbsswitch/internal/logx"
	"vbsswitch/internal/state"
	"vbsswitch/internal/winapi"
)

// Env 是执行环境的可变状态。
type Env struct {
	Log        *logx.Logger
	BackupDir  string
	OnProgress func() // 关键进度落盘回调，可为 nil

	mu              sync.Mutex
	espLetter       string
	espVolumeSerial uint32
	espKnown        bool
	espHadFile      bool
	espBackup       string
	espCreated      bool
	unmountErr      error
	rollbackFailure []string
}

// ApplyESPPlan 应用计划携带的 ESP 原始状态（来自上一次已完成的执行记录）。
func (e *Env) ApplyESPPlan(p ESPPlan) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.espKnown = p.Known
	e.espHadFile = p.Known && !p.Created
	e.espCreated = p.Known && p.Created
	e.espBackup = p.Backup
	if p.Created {
		// 原始 ESP 上没有文件时备份路径无意义，避免把异常/陈旧路径带入记录。
		e.espBackup = ""
	}
}

// ESPCreated 报告关闭前 ESP 上是否没有 SecConfig.efi（由本工具复制）。
func (e *Env) ESPCreated() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.espCreated
}

// ESPBackupPath 返回关闭前原 SecConfig.efi 的备份路径（没有则为空）。
func (e *Env) ESPBackupPath() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.espBackup
}

// ESPLetter 返回当前 ESP 挂载盘符（未挂载为空）。
func (e *Env) ESPLetter() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.espLetter
}

// ESPVolumeSerial 返回当前 ESP 的卷序列号（未挂载或读取失败为 0）。
func (e *Env) ESPVolumeSerial() uint32 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.espVolumeSerial
}

// UnmountError 返回最近一次卸载 ESP 的错误（成功或未尝试为 nil）。
func (e *Env) UnmountError() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.unmountErr
}

// RollbackFailures 返回回滚失败项（需要人工处理）。
func (e *Env) RollbackFailures() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.rollbackFailure...)
}

func (e *Env) recordRollbackFailure(msg string) {
	e.mu.Lock()
	e.rollbackFailure = append(e.rollbackFailure, msg)
	e.mu.Unlock()
}

// ReleaseESP 兜底卸载 ESP。任何退出路径（包括中断处理）都可安全调用。
func (e *Env) ReleaseESP() {
	e.mu.Lock()
	d := e.espLetter
	e.mu.Unlock()
	if d == "" {
		return
	}
	if err := unmountESP(d); err != nil {
		e.mu.Lock()
		e.unmountErr = err
		e.mu.Unlock()
		e.Log.Warn("卸载 %s 失败: %v", d, err)
		return
	}
	e.Log.Info("已卸载 EFI 系统分区 %s", d)
	e.mu.Lock()
	if e.espLetter == d {
		e.espLetter = ""
		e.espVolumeSerial = 0
	}
	e.unmountErr = nil
	e.mu.Unlock()
}

// unmountCurrent 卸载当前登记的 ESP；失败时记录错误并保留盘符。
func (e *Env) unmountCurrent() error {
	e.ReleaseESP()
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.unmountErr
}

func (e *Env) progress() {
	if e.OnProgress != nil {
		e.OnProgress()
	}
}

// resolveItemValue 把计划中的 {{ESP}} 占位符替换为当次 ESP 盘符（不含冒号）。
func resolveItemValue(value, espLetter string) string {
	return strings.ReplaceAll(value, "{{ESP}}", strings.TrimSuffix(espLetter, ":"))
}

// applyItem 可被测试替换，用于覆盖执行与回滚路径。
var applyItem = runItem

// Execute 顺序执行计划；任一步失败会先撤销失败步骤自身可能的部分写入，再逆序回滚已完成的步骤。
func Execute(p *Plan, env *Env) error {
	if p == nil || len(p.Items) == 0 {
		env.Log.Info("计划为空，不执行任何改动")
		return nil
	}
	env.ApplyESPPlan(p.ESP)
	defer env.ReleaseESP()

	executed := make([]Item, 0, len(p.Items))
	for i := range p.Items {
		it := &p.Items[i]
		env.Log.Info("[%d/%d] %s — %s", i+1, len(p.Items), it.ID, it.Title)
		if it.Detail != "" {
			env.Log.Detail("       %s", it.Detail)
		}
		if err := applyItem(it, env); err != nil {
			env.Log.Error("步骤失败: %s — %v", it.ID, err)
			rollbackFailedStep(it, env)
			rollback(executed, env)
			env.ReleaseESP()
			return fmt.Errorf("%s 失败: %w", it.ID, err)
		}
		executed = append(executed, *it)
	}
	return nil
}

func runItem(it *Item, env *Env) error {
	switch it.Action {
	case ActRegSet:
		n, err := strconv.ParseUint(strings.TrimSpace(it.Value), 10, 32)
		if err != nil {
			return fmt.Errorf("非法 DWORD 值 %q: %w", it.Value, err)
		}
		env.Log.Detail("reg add HKLM%s /v %s /t REG_DWORD /d %d /f", BS+it.Key, it.Name, n)
		if err := winapi.HKLMWriteDword(it.Key, it.Name, uint32(n)); err != nil {
			return err
		}
		it.Resolved = num(uint32(n))
		return verifyRegDword(it.Key, it.Name, uint32(n))

	case ActRegWrite:
		if it.Reg == nil {
			return fmt.Errorf("reg.write 缺少目标值")
		}
		env.Log.Detail("reg write HKLM%s /v %s (type %d, exists=%v)", BS+it.Key, it.Name, it.Reg.EffectiveType(), it.Reg.Exists)
		if err := writeRegValue(*it.Reg); err != nil {
			return err
		}
		return verifyRegValue(*it.Reg)

	case ActRegDel:
		env.Log.Detail("reg delete HKLM%s /v %s /f", BS+it.Key, it.Name)
		if err := winapi.HKLMDeleteValue(it.Key, it.Name); err != nil {
			return err
		}
		v, err := winapi.HKLMRead(it.Key, it.Name)
		if err != nil {
			return err
		}
		if v.Exists {
			return fmt.Errorf("删除后值仍存在: %s", it.Name)
		}
		return nil

	case ActBCDSet:
		val := resolveItemValue(it.Value, env.ESPLetter())
		env.Log.Detail("bcdedit /set %s %s %s", it.Key, it.Name, val)
		if err := bcd.Set(it.Key, it.Name, val); err != nil {
			return err
		}
		it.Resolved = strings.TrimSpace(val)
		got, ok, err := bcd.Value(it.Key, it.Name)
		if err != nil {
			return fmt.Errorf("回读 BCD 失败: %w", err)
		}
		if !ok || !bcdValueMatches(it.Key, it.Name, val, got) {
			return fmt.Errorf("bcdedit 回读不一致: %s = %q，期望 %q", it.Name, got, val)
		}
		return nil

	case ActBCDDelValue:
		env.Log.Detail("bcdedit /deletevalue %s %s", it.Key, it.Name)
		if err := bcd.DeleteValue(it.Key, it.Name); err != nil {
			return err
		}
		if v, ok, err := bcd.Value(it.Key, it.Name); err != nil {
			return fmt.Errorf("回读 BCD 失败: %w", err)
		} else if ok && v != "" {
			return fmt.Errorf("删除后 %s 仍存在: %s", it.Name, v)
		}
		return nil

	case ActBCDCreate:
		env.Log.Detail("bcdedit /create %s /d %q /application %s", it.Key, it.Name, it.Value)
		if err := bcd.Create(it.Key, it.Name, it.Value); err != nil {
			return err
		}
		it.Resolved = "created"
		ok, err := bcd.Exists(it.Key)
		if err != nil {
			return fmt.Errorf("创建后读取引导项失败: %w", err)
		}
		if !ok {
			return fmt.Errorf("创建后仍找不到引导项 %s", it.Key)
		}
		return nil

	case ActBCDDelete:
		env.Log.Detail("bcdedit /delete %s /f", it.Key)
		return bcd.Delete(it.Key)

	case ActESPMount:
		d, err := MountESP(func(d string) {
			serial, _ := winapi.VolumeSerial(d + BS)
			env.mu.Lock()
			env.espLetter = d
			env.espVolumeSerial = serial
			env.mu.Unlock()
			env.progress()
		}, func(f string, a ...any) { env.Log.Info(f, a...) })
		// MountESP 失败时返回的 d 表示仍可能处于挂载/登记状态的盘符；
		// 空串表示已卸载或从未挂载。无论哪种情况都同步登记并落盘，避免残留。
		var serial uint32
		if d != "" {
			serial, _ = winapi.VolumeSerial(d + BS)
		}
		env.mu.Lock()
		env.espLetter = d
		env.espVolumeSerial = serial
		env.mu.Unlock()
		env.progress()
		if err != nil {
			return err
		}
		return nil

	case ActESPUnmount:
		if err := env.unmountCurrent(); err != nil {
			env.Log.Warn("卸载 EFI 系统分区失败: %v", err)
		}
		return nil

	case ActESPBackup:
		return backupESPFile(env, it.Name)

	case ActESPCopy:
		return copySecConfig(env, it.Name)

	case ActESPDelete:
		letter := env.ESPLetter()
		if letter == "" {
			return fmt.Errorf("未挂载 ESP")
		}
		p := espJoin(letter, it.Name)
		env.Log.Detail("del %s", p)
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil

	case ActESPRestore:
		letter := env.ESPLetter()
		if letter == "" {
			return fmt.Errorf("未挂载 ESP")
		}
		src := it.Value
		if src == "" {
			src = env.ESPBackupPath()
		}
		if src == "" {
			return fmt.Errorf("没有可用的 ESP 备份")
		}
		if err := ValidateBackupPath(env.BackupDir, src); err != nil {
			return fmt.Errorf("ESP 备份不可用: %w", err)
		}
		return copyFile(src, espJoin(letter, it.Name))
	}
	return fmt.Errorf("未知动作 %q", it.Action)
}

func writeRegValue(v state.RegValue) error {
	if !v.Exists {
		return winapi.HKLMDeleteValue(v.Key, v.Name)
	}
	typ, data := v.Encoded()
	return winapi.HKLMWriteValue(v.Key, v.Name, typ, data)
}

func verifyRegValue(want state.RegValue) error {
	got, err := winapi.HKLMRead(want.Key, want.Name)
	if err != nil {
		return err
	}
	cur := state.RegValue{Key: want.Key, Name: want.Name, Exists: got.Exists}
	if got.Exists {
		cur.RegType = got.Type
		cur.Data = got.Data
		if d, ok := got.Dword(); ok {
			cur.Dword = &d
		}
		if s, ok := got.Str(); ok {
			cur.Str = &s
		}
	}
	if !cur.SameAs(want) {
		return fmt.Errorf("写入后回读不一致: %s", want.Name)
	}
	return nil
}

func verifyRegDword(key, name string, want uint32) error {
	v, err := winapi.HKLMRead(key, name)
	if err != nil {
		return err
	}
	if !v.Exists {
		return fmt.Errorf("写入后值不存在: %s", name)
	}
	got, ok := v.Dword()
	if !ok {
		return fmt.Errorf("写入后类型不是 REG_DWORD: %s", name)
	}
	if got != want {
		return fmt.Errorf("写入后回读不一致: %s = %d，期望 %d", name, got, want)
	}
	return nil
}

// backupRecordUsable 判断执行记录中的 ESP 原始状态是否足以跳过备份。
func backupRecordUsable(root string, created bool, backup string) bool {
	if created {
		return true
	}
	return ValidateBackupPath(root, backup) == nil
}

// backupESPFile 在覆盖前备份 ESP 上已有的 SecConfig.efi。
// 记录中已有原始状态时，只有在确认备份仍可用后才跳过重复备份。
func backupESPFile(env *Env, rel string) error {
	letter := env.ESPLetter()
	if letter == "" {
		return fmt.Errorf("未挂载 ESP")
	}
	env.mu.Lock()
	known, created, backup := env.espKnown, env.espCreated, env.espBackup
	env.mu.Unlock()
	if known {
		if backupRecordUsable(env.BackupDir, created, backup) {
			if created {
				env.Log.Info("沿用上次执行记录：ESP 上原本没有 SecConfig.efi，跳过备份")
			} else {
				env.Log.Info("沿用上次执行记录备份: %s", backup)
			}
			return nil
		}
		env.Log.Warn("执行记录中的 ESP 备份不可用，重新备份")
		env.mu.Lock()
		env.espKnown = false
		env.espBackup = ""
		env.mu.Unlock()
	}
	src := espJoin(letter, rel)
	st, err := os.Stat(src)
	switch {
	case os.IsNotExist(err):
		env.mu.Lock()
		env.espHadFile = false
		env.mu.Unlock()
		env.Log.Info("ESP 上原本没有 %s，无需备份", rel)
		return nil
	case err != nil:
		return fmt.Errorf("检查 ESP 上的 %s 失败: %w", rel, err)
	}
	if st.IsDir() {
		return fmt.Errorf("ESP 上的 %s 是目录", rel)
	}
	if st.Size() == 0 {
		return fmt.Errorf("ESP 上的 %s 为空，拒绝备份", rel)
	}
	if err := os.MkdirAll(env.BackupDir, 0o755); err != nil {
		return err
	}
	name := fmt.Sprintf("SecConfig.efi.%d.%d.bak", time.Now().UnixNano(), st.Size())
	dst := filepath.Join(env.BackupDir, name)
	if err := copyFile(src, dst); err != nil {
		return err
	}
	env.mu.Lock()
	env.espKnown = true
	env.espHadFile = true
	env.espBackup = dst
	env.mu.Unlock()
	env.Log.Info("已备份 ESP 上的 %s 到 %s", rel, dst)
	env.progress()
	return nil
}

// copySecConfig 把系统目录中的 SecConfig.efi 复制到 ESP；内容已一致时跳过复制。
func copySecConfig(env *Env, rel string) error {
	letter := env.ESPLetter()
	if letter == "" {
		return fmt.Errorf("未挂载 ESP")
	}
	sysDir, err := winapi.SystemDirectory()
	if err != nil {
		return err
	}
	src := filepath.Join(sysDir, "SecConfig.efi")
	st, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("找不到系统 SecConfig.efi: %w", err)
	}
	if st.IsDir() {
		return fmt.Errorf("系统 SecConfig.efi 路径是目录: %s", src)
	}
	dst := espJoin(letter, rel)
	if err := ensureDir(dst); err != nil {
		return err
	}
	env.Log.Detail("copy %s -> %s", src, dst)
	if sameFileContent(src, dst) {
		env.Log.Info("ESP 上的 SecConfig.efi 已与系统文件一致，跳过复制")
	} else {
		if err := copyFile(src, dst); err != nil {
			return err
		}
		env.Log.Info("已复制 SecConfig.efi 到 %s", dst)
	}
	env.mu.Lock()
	if !env.espKnown {
		env.espCreated = !env.espHadFile
	}
	env.mu.Unlock()
	env.progress()
	return nil
}

func sameFileContent(a, b string) bool {
	sa, err := os.Stat(a)
	if err != nil {
		return false
	}
	sb, err := os.Stat(b)
	if err != nil || sa.Size() != sb.Size() || sa.IsDir() || sb.IsDir() {
		return false
	}
	if sa.Size() > 32<<20 {
		return false
	}
	ba, err := os.ReadFile(a)
	if err != nil {
		return false
	}
	bb, err := os.ReadFile(b)
	if err != nil {
		return false
	}
	return bytes.Equal(ba, bb)
}

// copyFile 先写临时文件、落盘后再替换目标文件。
// 替换失败时保留原目标文件，避免丢失 ESP 上的原始内容。
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	recoverStaleBackups(dir, filepath.Base(dst))
	removeStaleTemps(dir, filepath.Base(dst))
	out, err := os.CreateTemp(dir, filepath.Base(dst)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := out.Name()
	cleanup := func() {
		_ = out.Close()
		_ = os.Remove(tmp)
	}
	if _, err := io.Copy(out, in); err != nil {
		cleanup()
		return err
	}
	if err := out.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if fi, err := os.Stat(tmp); err != nil || fi.Size() != st.Size() {
		_ = os.Remove(tmp)
		return fmt.Errorf("复制校验失败: %s -> %s", src, dst)
	}
	if err := os.Rename(tmp, dst); err == nil {
		return nil
	}
	// 目标可能只读或被占用：先移到旁路文件，再改名；失败则恢复原文件。
	_ = os.Chmod(dst, 0o666)
	backup := dst + ".old-" + strconv.Itoa(os.Getpid())
	moved := false
	if _, statErr := os.Stat(dst); statErr == nil {
		if err := os.Rename(dst, backup); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		moved = true
	}
	if err := os.Rename(tmp, dst); err != nil {
		if moved {
			_ = os.Rename(backup, dst)
		}
		_ = os.Remove(tmp)
		return err
	}
	if moved {
		_ = os.Remove(backup)
	}
	return nil
}

// recoverStaleBackups 处理上次中断留下的 .old- 旁路文件：目标缺失时恢复最新一份，否则清理。
func recoverStaleBackups(dir, base string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type oldFile struct {
		path    string
		modTime int64
	}
	var olds []oldFile
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.HasPrefix(e.Name(), base+".old-") {
			info, err := e.Info()
			if err != nil {
				continue
			}
			olds = append(olds, oldFile{path: filepath.Join(dir, e.Name()), modTime: info.ModTime().UnixNano()})
		}
	}
	if len(olds) == 0 {
		return
	}
	sort.Slice(olds, func(i, j int) bool { return olds[i].modTime > olds[j].modTime })
	target := filepath.Join(dir, base)
	if _, err := os.Stat(target); os.IsNotExist(err) {
		_ = os.Rename(olds[0].path, target)
		olds = olds[1:]
	}
	for _, o := range olds {
		_ = os.Remove(o.path)
	}
}

// removeStaleTemps 清理目标目录中本工具上次中断留下的临时文件。
func removeStaleTemps(dir, base string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		n := e.Name()
		if strings.HasPrefix(n, base+".tmp-") {
			_ = os.Remove(filepath.Join(dir, n))
		}
	}
}

// rollbackFailedStep 尝试撤销失败步骤自身可能已经产生的部分写入。
func rollbackFailedStep(it *Item, env *Env) {
	switch it.Action {
	case ActRegSet, ActRegWrite, ActRegDel, ActBCDSet, ActBCDDelValue:
	case ActBCDCreate:
		if it.Resolved != "created" {
			return
		}
	default:
		return
	}
	for _, undo := range it.Undo {
		env.Log.Warn("回滚失败步骤的部分写入: %s", undo.Title)
		undoCopy := undo
		if err := applyItem(&undoCopy, env); err != nil {
			msg := fmt.Sprintf("%s: %v", undo.Title, err)
			env.Log.Error("回滚失败（需要人工处理）: %v", err)
			env.recordRollbackFailure(msg)
		}
	}
}

// rollback 逆序撤销已完成的步骤。
func rollback(done []Item, env *Env) {
	if len(done) == 0 {
		return
	}
	env.Log.Warn("开始回滚 %d 个已完成步骤", len(done))
	for i := len(done) - 1; i >= 0; i-- {
		it := done[i]
		if it.Action == ActESPCopy {
			restoreESPKnownState(env, it.Name)
			continue
		}
		for _, undo := range it.Undo {
			env.Log.Warn("回滚: %s", undo.Title)
			undoCopy := undo
			if err := applyItem(&undoCopy, env); err != nil {
				msg := fmt.Sprintf("%s: %v", undo.Title, err)
				env.Log.Error("回滚失败（需要人工处理）: %v", err)
				env.recordRollbackFailure(msg)
			}
		}
	}
}

func restoreESPKnownState(env *Env, rel string) {
	letter := env.ESPLetter()
	if letter == "" {
		return
	}
	env.mu.Lock()
	hadFile, backup := env.espHadFile, env.espBackup
	env.mu.Unlock()
	target := espJoin(letter, rel)
	if hadFile {
		if backup == "" {
			env.recordRollbackFailure("ESP 原始文件存在，但执行记录没有可用备份: " + rel)
			return
		}
		if err := ValidateBackupPath(env.BackupDir, backup); err != nil {
			env.recordRollbackFailure("ESP 备份不可用，无法恢复原文件: " + err.Error())
			return
		}
		if err := copyFile(backup, target); err != nil {
			env.recordRollbackFailure("恢复 ESP 备份失败: " + err.Error())
		} else {
			env.Log.Warn("已还原 ESP 上的原 %s", rel)
		}
		return
	}
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		env.recordRollbackFailure("删除 ESP 上的新建文件失败: " + err.Error())
	}
}

// VerifyPlan 回读校验计划是否已全部达成。
// 返回 (未达标项, 需要重启后才能确认的项)。
func VerifyPlan(s *state.State, p *Plan) (bad []string, pending []string) {
	if s == nil {
		return []string{"状态采集失败，无法回读校验"}, nil
	}
	seen := map[string]bool{}
	addBad := func(id, msg string) {
		if seen[id] {
			return
		}
		seen[id] = true
		bad = append(bad, msg)
	}
	for _, it := range p.Items {
		switch it.Action {
		case ActRegSet:
			want, err := strconv.ParseUint(strings.TrimSpace(it.Value), 10, 32)
			if err != nil {
				addBad(it.ID, it.Name+" 目标值非法")
				continue
			}
			v, ok := s.Get(it.Key, it.Name)
			if !ok || !v.Exists || v.Dword == nil || *v.Dword != uint32(want) {
				addBad(it.ID, it.Name+" 不是 "+it.Value)
			}
		case ActRegWrite:
			if it.Reg == nil {
				addBad(it.ID, it.Name+" 缺少目标值")
				continue
			}
			v, ok := s.Get(it.Key, it.Name)
			if !ok || !v.SameAs(*it.Reg) {
				addBad(it.ID, it.Name+" 与目标值不一致")
			}
		case ActRegDel:
			if v, ok := s.Get(it.Key, it.Name); ok && v.Exists {
				addBad(it.ID, it.Name+" 仍存在")
			}
		case ActBCDSet:
			got, ok := bcdValue(s, it.Key, it.Name)
			want := it.Resolved
			if want == "" {
				want = it.Value
			}
			if !ok || !bcdValueMatches(it.Key, it.Name, want, got) {
				msg := it.Name + " 不是 " + want
				if strings.EqualFold(it.Key, bcd.SecGUID) && strings.EqualFold(it.Name, "device") {
					msg += "（实际 " + got + "）"
				}
				addBad(it.ID, msg)
			}
		case ActBCDDelValue:
			if got, ok := bcdValue(s, it.Key, it.Name); ok && got != "" {
				addBad(it.ID, it.Name+" 仍存在")
			}
		case ActBCDCreate:
			if !secEntryExists(s, it.Key) {
				addBad(it.ID, "引导项 "+it.Key+" 不存在")
			}
		case ActBCDDelete:
			if secEntryExists(s, it.Key) {
				addBad(it.ID, "引导项 "+it.Key+" 仍存在")
			}
		case ActESPMount, ActESPUnmount, ActESPBackup, ActESPCopy, ActESPDelete, ActESPRestore:
			// ESP 文件状态不在 State 中，由执行器逐步校验。
		}
	}
	if s.HVCIRunning() {
		pending = append(pending, "内存完整性仍在运行（重启后才会停止）")
	}
	if s.Running() {
		pending = append(pending, "VBS 仍在运行（重启后才会停止）")
	}
	return bad, pending
}

func secEntryExists(s *state.State, key string) bool {
	if strings.EqualFold(key, bcd.SecGUID) {
		return s.BCD.SecConfig.Exists
	}
	return false
}

// bcdValueMatches 比较 BCD 回读值。
// 普通字段必须完全一致；SecConfig 的 device 例外：
// 挂载 ESP 时写入 partition=X:，卸载 ESP 后同一设备会被 bcdedit 回读为
// partition=\Device\HarddiskVolumeN（或 \\?\Volume{...}\），这是同一分区的两种表示。
// 因此盘符与卷设备路径视为等价；但两个不同盘符、两个不同设备路径仍判为不一致，
// 避免把成功的深度阶段误报为回读失败。
func bcdValueMatches(entry, name, want, got string) bool {
	w := strings.TrimSpace(want)
	g := strings.TrimSpace(got)
	if strings.EqualFold(w, g) {
		return true
	}
	if !strings.EqualFold(entry, bcd.SecGUID) || !strings.EqualFold(name, "device") {
		return false
	}
	return bcdDeviceMatches(w, g)
}

// bcdDeviceMatches 判断两个 partition= 设备值是否表示同一分区。
// 盘符与卷设备路径之间无法在卸载后反查，因此只把「盘符 vs 非盘符设备路径」
// 视为 bcdedit 的等价显示；两个盘符不同、两个设备路径不同都判为不一致。
func bcdDeviceMatches(want, got string) bool {
	w, wok := partitionSuffix(want)
	g, gok := partitionSuffix(got)
	if !wok || !gok || w == "" || g == "" {
		return false
	}
	wl, wDrive := bcdDriveSpec(w)
	gl, gDrive := bcdDriveSpec(g)
	switch {
	case wDrive && gDrive:
		return wl == gl
	case wDrive:
		return bcdVolumePath(g)
	case gDrive:
		return bcdVolumePath(w)
	default:
		return strings.EqualFold(w, g)
	}
}

func partitionSuffix(v string) (string, bool) {
	const prefix = "partition="
	t := strings.TrimSpace(v)
	if len(t) < len(prefix) || !strings.EqualFold(t[:len(prefix)], prefix) {
		return "", false
	}
	return strings.TrimSpace(t[len(prefix):]), true
}

// bcdVolumePath 判断值是否为 bcdedit 的设备路径表示（\Device\... 或 \?\Volume{...}\）。
// 占位符等非路径值不能参与「盘符 <-> 设备路径」的等价判断。
func bcdVolumePath(v string) bool {
	t := strings.TrimSpace(v)
	return strings.HasPrefix(t, `\`)
}

// bcdDriveSpec 解析 "X:" 形式的盘符；返回大写字母。
func bcdDriveSpec(v string) (byte, bool) {
	t := strings.TrimSpace(v)
	if len(t) == 0 {
		return 0, false
	}
	c := t[0]
	if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) {
		return 0, false
	}
	if len(t) == 1 {
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		return c, true
	}
	if len(t) == 2 && t[1] == ':' {
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		return c, true
	}
	return 0, false
}

func bcdValue(s *state.State, entry, name string) (string, bool) {
	switch entry {
	case "{current}":
		v := s.BCD.Current[name]
		return v.Value, v.Exists
	case "{bootmgr}":
		v := s.BCD.BootMgr[name]
		return v.Value, v.Exists
	case bcd.SecGUID:
		if !s.BCD.SecConfig.Exists {
			return "", false
		}
		switch name {
		case "path":
			return s.BCD.SecConfig.Path, s.BCD.SecConfig.FieldSet("path", s.BCD.SecConfig.Path, s.BCD.SecConfig.PathSet)
		case "device":
			return s.BCD.SecConfig.Device, s.BCD.SecConfig.FieldSet("device", s.BCD.SecConfig.Device, s.BCD.SecConfig.DeviceSet)
		case "loadoptions":
			return s.BCD.SecConfig.LoadOptions, s.BCD.SecConfig.FieldSet("loadoptions", s.BCD.SecConfig.LoadOptions, s.BCD.SecConfig.LoadOptionsSet)
		case "description":
			return s.BCD.SecConfig.Description, s.BCD.SecConfig.FieldSet("description", s.BCD.SecConfig.Description, s.BCD.SecConfig.DescriptionSet)
		}
	}
	return "", false
}
