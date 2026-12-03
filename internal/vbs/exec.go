package vbs

import (
	"fmt"
	"os"
	"path/filepath"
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

	mu         sync.Mutex
	espLetter  string
	espKnown   bool
	espHadFile bool
	espBackup  string
	espCreated bool
}

// ApplyESPPlan 应用计划携带的 ESP 原始状态（来自上一次已完成的执行记录）。
func (e *Env) ApplyESPPlan(p ESPPlan) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.espKnown = p.Known
	e.espHadFile = p.Known && !p.Created
	e.espCreated = p.Known && p.Created
	e.espBackup = p.Backup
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

// ReleaseESP 兜底卸载 ESP。任何退出路径（包括 Ctrl+C 处理）都可安全调用。
func (e *Env) ReleaseESP() {
	e.mu.Lock()
	d := e.espLetter
	e.mu.Unlock()
	if d == "" {
		return
	}
	if err := unmountESP(d); err != nil {
		// 保留盘符，调用方会把残留挂载写进执行记录，下次启动自动重试。
		e.Log.Warn("卸载 %s 失败: %v", d, err)
		return
	}
	e.Log.Info("已卸载 EFI 系统分区 %s", d)
	e.mu.Lock()
	if e.espLetter == d {
		e.espLetter = ""
	}
	e.mu.Unlock()
}

func (e *Env) progress() {
	if e.OnProgress != nil {
		e.OnProgress()
	}
}

// Execute 顺序执行计划；任一步失败会逆序回滚已完成的步骤。
func Execute(p *Plan, env *Env) error {
	if p == nil || len(p.Items) == 0 {
		env.Log.Info("计划为空，不执行任何改动")
		return nil
	}
	env.ApplyESPPlan(p.ESP)
	defer env.ReleaseESP()

	executed := make([]Item, 0, len(p.Items))
	for i, it := range p.Items {
		env.Log.Info("[%d/%d] %s — %s", i+1, len(p.Items), it.ID, it.Title)
		if it.Detail != "" {
			env.Log.Detail("       %s", it.Detail)
		}
		if err := runItem(it, env); err != nil {
			env.Log.Error("步骤失败: %s — %v", it.ID, err)
			rollback(executed, env)
			env.ReleaseESP()
			return fmt.Errorf("%s 失败: %w", it.ID, err)
		}
		executed = append(executed, it)
	}
	return nil
}

func runItem(it Item, env *Env) error {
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
		return verifyRegDword(it.Key, it.Name, uint32(n))

	case ActRegDel:
		env.Log.Detail("reg delete HKLM%s /v %s /f", BS+it.Key, it.Name)
		if err := winapi.HKLMDeleteValue(it.Key, it.Name); err != nil {
			return err
		}
		deleteKeyIfEmpty(it.Key)
		v, err := winapi.HKLMRead(it.Key, it.Name)
		if err != nil {
			return err
		}
		if v.Exists {
			return fmt.Errorf("删除后值仍存在: %s", it.Name)
		}
		return nil

	case ActBCDSet:
		val := strings.ReplaceAll(it.Value, "{{ESP}}", strings.TrimSuffix(env.ESPLetter(), ":"))
		env.Log.Detail("bcdedit /set %s %s %s", it.Key, it.Name, val)
		if err := bcd.Set(it.Key, it.Name, val); err != nil {
			return err
		}
		got, ok, err := bcd.Value(it.Key, it.Name)
		if err != nil {
			return fmt.Errorf("回读 BCD 失败: %w", err)
		}
		if !ok || !strings.EqualFold(strings.TrimSpace(got), strings.TrimSpace(val)) {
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
		d, err := MountESP(func(f string, a ...any) { env.Log.Info(f, a...) })
		if err != nil {
			return err
		}
		env.mu.Lock()
		env.espLetter = d
		env.mu.Unlock()
		env.progress()
		return nil

	case ActESPUnmount:
		env.ReleaseESP()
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
		st, err := os.Stat(src)
		if err != nil {
			return fmt.Errorf("读取 ESP 备份失败: %w", err)
		}
		if st.IsDir() {
			return fmt.Errorf("ESP 备份路径是目录: %s", src)
		}
		return copyFile(src, espJoin(letter, it.Name))
	}
	return fmt.Errorf("未知动作 %q", it.Action)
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

func deleteKeyIfEmpty(key string) {
	names, err := winapi.HKLMEnumValueNames(key)
	if err != nil || len(names) > 0 {
		return
	}
	_ = winapi.HKLMDeleteKey(key)
}

// backupESPFile 在覆盖前备份 ESP 上已有的 SecConfig.efi。
func backupESPFile(env *Env, rel string) error {
	letter := env.ESPLetter()
	if letter == "" {
		return fmt.Errorf("未挂载 ESP")
	}
	env.mu.Lock()
	known := env.espKnown
	env.mu.Unlock()
	if known {
		env.Log.Info("沿用上次执行记录的 ESP 原始状态，跳过重复备份")
		return nil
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
	if err := os.MkdirAll(env.BackupDir, 0o755); err != nil {
		return err
	}
	name := fmt.Sprintf("SecConfig.efi.%d.%d.bak", time.Now().UnixNano(), st.Size())
	dst := filepath.Join(env.BackupDir, name)
	if err := copyFile(src, dst); err != nil {
		return err
	}
	env.mu.Lock()
	env.espHadFile = true
	env.espBackup = dst
	env.mu.Unlock()
	env.Log.Info("已备份 ESP 上的 %s 到 %s", rel, dst)
	env.progress()
	return nil
}

// copySecConfig 把系统目录中的 SecConfig.efi 复制到 ESP。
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
	if err := copyFile(src, dst); err != nil {
		return err
	}
	env.mu.Lock()
	if !env.espKnown {
		env.espCreated = !env.espHadFile
	}
	env.mu.Unlock()
	env.Log.Info("已复制 SecConfig.efi 到 %s", dst)
	env.progress()
	return nil
}

// copyFile 先写临时文件、落盘后再替换目标文件。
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
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp-%d", dst, os.Getpid())
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	cleanup := func() { _ = out.Close(); _ = os.Remove(tmp) }
	if _, err := out.ReadFrom(in); err != nil {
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
	// 优先用一次 rename 原子替换；目标只读时清除只读属性后重试；仍失败才降级为删除后重命名。
	if err := os.Rename(tmp, dst); err == nil {
		return nil
	}
	_ = os.Chmod(dst, 0o666)
	if err := os.Rename(tmp, dst); err == nil {
		return nil
	}
	if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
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
			if err := runItem(undo, env); err != nil {
				env.Log.Error("回滚失败（需要人工处理）: %v", err)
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
	if hadFile && backup != "" {
		if err := copyFile(backup, target); err != nil {
			env.Log.Error("恢复 ESP 备份失败: %v", err)
		} else {
			env.Log.Warn("已还原 ESP 上的原 %s", rel)
		}
		return
	}
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		env.Log.Error("删除 ESP 上的新建文件失败: %v", err)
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
		case ActRegDel:
			if v, ok := s.Get(it.Key, it.Name); ok && v.Exists {
				addBad(it.ID, it.Name+" 仍存在")
			}
		case ActBCDSet:
			got, ok := bcdValue(s, it.Key, it.Name)
			if !ok || !strings.EqualFold(strings.TrimSpace(got), strings.TrimSpace(it.Value)) {
				addBad(it.ID, it.Name+" 不是 "+it.Value)
			}
		case ActBCDDelValue:
			if got, ok := bcdValue(s, it.Key, it.Name); ok && got != "" {
				addBad(it.ID, it.Name+" 仍存在")
			}
		case ActBCDCreate:
			if !s.BCD.SecConfig.Exists {
				addBad(it.ID, "SecConfig 引导项不存在")
			}
		case ActBCDDelete:
			if s.BCD.SecConfig.Exists {
				addBad(it.ID, "SecConfig 引导项仍存在")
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

func bcdValue(s *state.State, entry, name string) (string, bool) {
	switch entry {
	case "{current}":
		v := s.BCD.Current[name]
		return v.Value, v.Exists
	case "{bootmgr}":
		v := s.BCD.BootMgr[name]
		return v.Value, v.Exists
	}
	if !s.BCD.SecConfig.Exists {
		return "", false
	}
	switch name {
	case "path":
		return s.BCD.SecConfig.Path, true
	case "device":
		return s.BCD.SecConfig.Device, true
	case "loadoptions":
		return s.BCD.SecConfig.LoadOptions, true
	case "description":
		return s.BCD.SecConfig.Description, true
	}
	return "", false
}
