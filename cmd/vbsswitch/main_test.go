package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vbsswitch/internal/logx"
	"vbsswitch/internal/state"
	"vbsswitch/internal/vbs"
)

func TestAbsolutizeArgs(t *testing.T) {
	out := absolutizeArgs([]string{"--log", "rel.log", "--restore-from", "snap.json", "--check"})
	if !filepath.IsAbs(out[1]) || !filepath.IsAbs(out[3]) {
		t.Fatalf("相对路径参数应转为绝对路径: %v", out)
	}
	if out[0] != "--log" || out[4] != "--check" {
		t.Fatalf("非路径参数不应被改动: %v", out)
	}
	out2 := absolutizeArgs([]string{"-log=rel.log"})
	if !strings.HasPrefix(out2[0], "-log=") || !filepath.IsAbs(strings.TrimPrefix(out2[0], "-log=")) {
		t.Fatalf("等号形式也应转为绝对路径: %v", out2)
	}
}

func TestValidateBackup(t *testing.T) {
	base := t.TempDir()
	backupDir := filepath.Join(base, "backup")
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ok := filepath.Join(backupDir, "SecConfig.efi.1.2.bak")
	if err := os.WriteFile(ok, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := validateBackup(base, ok); err != nil {
		t.Fatalf("backup 目录下的文件应通过校验: %v", err)
	}
	outside := filepath.Join(base, "outside.bak")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := validateBackup(base, outside); err == nil {
		t.Fatalf("backup 目录外的文件必须拒绝")
	}
	if err := validateBackup(base, filepath.Join(backupDir, "missing.bak")); err == nil {
		t.Fatalf("不存在的备份必须拒绝")
	}
	empty := filepath.Join(backupDir, "empty.bak")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := validateBackup(base, empty); err == nil {
		t.Fatalf("空备份必须拒绝")
	}
}

func TestValidateRecordESPBackup(t *testing.T) {
	base := t.TempDir()
	backupDir := filepath.Join(base, "backup")
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ok := filepath.Join(backupDir, "ok.bak")
	if err := os.WriteFile(ok, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(backupDir, "missing.bak")
	if err := validateRecordESPBackup(base, nil); err != nil {
		t.Fatalf("nil 记录应通过: %v", err)
	}
	if err := validateRecordESPBackup(base, &state.RunRecord{ESPFileCreated: true, ESPBackup: missing}); err != nil {
		t.Fatalf("Created=true 应忽略备份: %v", err)
	}
	if err := validateRecordESPBackup(base, &state.RunRecord{ESPBackup: ok}); err != nil {
		t.Fatalf("有效备份应通过: %v", err)
	}
	if err := validateRecordESPBackup(base, &state.RunRecord{ESPBackup: missing}); err == nil {
		t.Fatalf("缺失备份应拒绝")
	}
}

func TestLoadRestoreTargetBackupRules(t *testing.T) {
	base := t.TempDir()
	st := fullState()
	sn, err := state.NewSnapshot(st, state.KindPreDisable)
	if err != nil {
		t.Fatal(err)
	}
	snapPath, err := state.SaveSnapshot(filepath.Join(base, "snapshots"), sn)
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(base, "backup", "missing.bak")

	rec := &state.RunRecord{SnapshotPath: snapPath, ESPFileCreated: true, ESPBackup: missing}
	if err := state.SaveRecord(base, rec); err != nil {
		t.Fatal(err)
	}
	lg, err := logx.New(filepath.Join(base, "test.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer lg.Close()
	e := &env{dir: base, log: lg, opts: options{restoreFrom: snapPath}}
	got, esp, err := e.loadRestoreTarget()
	if err != nil {
		t.Fatalf("Created=true 时应忽略陈旧备份: %v", err)
	}
	if got == nil || !esp.Created || esp.Backup != "" {
		t.Fatalf("应返回 Created=true 且忽略备份，实际 sn=%v esp=%+v", got, esp)
	}

	rec = &state.RunRecord{SnapshotPath: snapPath, ESPBackup: missing}
	if err := state.SaveRecord(base, rec); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.loadRestoreTarget(); err == nil {
		t.Fatalf("Created=false 且备份缺失时应拒绝还原")
	}
}

func TestSamePath(t *testing.T) {
	base := t.TempDir()
	abs := filepath.Join(base, "trace.json")
	if !samePath(abs, filepath.Join(base, ".", "trace.json")) {
		t.Fatalf("等价路径应判定为相同")
	}
	if samePath(abs, filepath.Join(base, "other.json")) {
		t.Fatalf("不同路径不应判定为相同")
	}
}

func TestNewLogPathAvoidsCollision(t *testing.T) {
	base := t.TempDir()
	p1, err := newLogPath(base)
	if err != nil {
		t.Fatalf("生成日志路径失败: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(p1), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p1, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	p2, err := newLogPath(base)
	if err != nil {
		t.Fatalf("生成日志路径失败: %v", err)
	}
	if p1 == p2 {
		t.Fatalf("已存在同名日志时应追加序号: %s", p1)
	}
	if !strings.HasSuffix(p1, ".log") || !strings.HasSuffix(p2, ".log") {
		t.Fatalf("日志路径后缀应为 .log")
	}
}

func TestNewLogPathReportsError(t *testing.T) {
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "logs"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := newLogPath(base); err == nil {
		t.Fatalf("logs 路径被文件占用时应返回错误")
	}
}

func fullState() *state.State {
	s := &state.State{
		OS: "Windows 11 Pro", Build: 26300, UBR: 10075, Firmware: "UEFI",
		VBSKnown: true, VBSStatus: 2, VBSSource: "Win32_DeviceGuard",
		SvcsRunning: []int{2},
		BCD: state.BCDState{
			Current: map[string]state.BCDValue{
				"hypervisorlaunchtype": {Exists: true, Value: "off"},
				"vsmlaunchtype":        {Exists: false},
			},
			BootMgr: map[string]state.BCDValue{"bootsequence": {Exists: false}},
		},
	}
	zero := uint32(0)
	for _, t := range state.WritableTargets() {
		s.Registry = append(s.Registry, state.RegValue{Key: t.Key, Name: t.Name, Exists: false})
	}
	_ = zero
	return s
}

func setDword(s *state.State, key, name string, v uint32) {
	for i := range s.Registry {
		if strings.EqualFold(s.Registry[i].Key, key) && strings.EqualFold(s.Registry[i].Name, name) {
			s.Registry[i] = state.RegValue{Key: key, Name: name, Exists: true, Type: "REG_DWORD", RegType: 4, Dword: &v}
			return
		}
	}
}

func TestToShape(t *testing.T) {
	s := fullState()
	setDword(s, state.KeyDeviceGuard, "EnableVirtualizationBasedSecurity", 0)
	setDword(s, state.KeyHVCI, "Enabled", 0)
	sh := toShape(s)
	if sh.OS != s.OS || sh.VBSStatus != 2 || sh.HypervisorLaunch != "off" || sh.VSMLaunch != "<unset>" {
		t.Fatalf("状态输出字段不符合预期: %+v", sh)
	}
	if !sh.HVCIRunning || sh.HVCIEnabled {
		t.Fatalf("HVCI 字段不符合预期: %+v", sh)
	}
	if !sh.VBSConfigured || !sh.VBSKnown {
		t.Fatalf("VBS 配置/已知字段不符合预期: %+v", sh)
	}
}

func TestResolveBaseline(t *testing.T) {
	if p, err := resolveBaseline(nil); err != nil || p != "" {
		t.Fatalf("无记录时应返回空: %q %v", p, err)
	}
	dir := t.TempDir()
	st := fullState()
	sn, err := state.NewSnapshot(st, state.KindPreDisable)
	if err != nil {
		t.Fatal(err)
	}
	path, err := state.SaveSnapshot(dir, sn)
	if err != nil {
		t.Fatal(err)
	}
	got, err := resolveBaseline(&state.RunRecord{SnapshotPath: path})
	if err != nil || got != path {
		t.Fatalf("有效基线应被复用: %q %v", got, err)
	}
	pre, err := state.NewSnapshot(st, state.KindPreRestore)
	if err != nil {
		t.Fatal(err)
	}
	prePath, err := state.SaveSnapshot(dir, pre)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolveBaseline(&state.RunRecord{SnapshotPath: prePath}); err == nil {
		t.Fatalf("pre-restore 快照不能作为关闭前基线")
	}
	if _, err := resolveBaseline(&state.RunRecord{SnapshotPath: filepath.Join(dir, "missing.json")}); err == nil {
		t.Fatalf("不存在的快照应报错")
	}
}

func TestLowIntegrityAdvice(t *testing.T) {
	msg := lowIntegrityAdvice(`D:\code\VbsSwitch\dist\VbsSwitch.exe`)
	if !strings.Contains(msg, "setintegritylevel High") || !strings.Contains(msg, "Low 完整性") {
		t.Fatalf("低完整性提示应包含修复命令: %s", msg)
	}
}

func TestValidateOptions(t *testing.T) {
	bad := []*options{
		{jsonOut: true},
		{check: true, dryRun: true},
		{check: true, restore: true},
		{check: true, restoreFrom: "x"},
		{check: true, deep: true},
		{check: true, yes: true},
		{restore: true, restoreFrom: "x"},
		{deep: true, restore: true},
		{deep: true, restoreFrom: "x"},
		{jsonOut: true, check: true, dryRun: true},
	}
	for _, o := range bad {
		if err := validateOptions(o); err == nil {
			t.Fatalf("组合应被拒绝: %+v", o)
		}
	}
	good := []*options{
		{check: true},
		{check: true, jsonOut: true},
		{dryRun: true},
		{dryRun: true, deep: true},
		{dryRun: true, restore: true},
		{dryRun: true, restoreFrom: "x"},
		{restore: true, yes: true},
		{restoreFrom: "x", yes: true},
		{deep: true},
		{deep: true, yes: true},
	}
	for _, o := range good {
		if err := validateOptions(o); err != nil {
			t.Fatalf("组合应合法: %+v: %v", o, err)
		}
	}
}

func TestEmptyDisableCode(t *testing.T) {
	running := &state.State{VBSKnown: true, VBSStatus: 2}
	if got := emptyDisableCode(running, &vbs.Plan{}); got != exitFailure {
		t.Fatalf("VBS 仍运行且计划为空应失败，实际 %d", got)
	}
	configured := &state.State{VBSKnown: true, VBSStatus: 1}
	if got := emptyDisableCode(configured, &vbs.Plan{}); got != exitFailure {
		t.Fatalf("VBS 已配置且计划为空应失败，实际 %d", got)
	}
	off := &state.State{VBSKnown: true, VBSStatus: 0}
	if got := emptyDisableCode(off, &vbs.Plan{}); got != exitOK {
		t.Fatalf("VBS 已关闭且计划为空应成功，实际 %d", got)
	}
	if got := emptyDisableCode(running, &vbs.Plan{WaitingReboot: true}); got != exitOK {
		t.Fatalf("等待重启确认应成功，实际 %d", got)
	}
}

func TestApplyDisableSuccess(t *testing.T) {
	r := &state.RunRecord{}
	applyDisableSuccess(r, &vbs.Plan{ModifiesConfig: true, WaitingReboot: true})
	if !r.StageA || !r.Deep {
		t.Fatalf("待重启的常规计划应保留 StageA/Deep: %+v", r)
	}
	r = &state.RunRecord{}
	applyDisableSuccess(r, &vbs.Plan{ModifiesConfig: true, Deep: true})
	if !r.StageA || !r.Deep {
		t.Fatalf("深度计划应写入 StageA/Deep: %+v", r)
	}
	r = &state.RunRecord{StageA: true, Deep: true}
	applyDisableSuccess(r, &vbs.Plan{ModifiesConfig: false})
	if r.StageA || r.Deep {
		t.Fatalf("纯清理成功应清除 StageA/Deep: %+v", r)
	}
}

func TestNewLogPathConcurrent(t *testing.T) {
	base := t.TempDir()
	const n = 16
	ch := make(chan string, n)
	for i := 0; i < n; i++ {
		go func() {
			p, err := newLogPath(base)
			if err != nil {
				ch <- "ERR:" + err.Error()
				return
			}
			ch <- p
		}()
	}
	seen := map[string]bool{}
	for i := 0; i < n; i++ {
		p := <-ch
		if strings.HasPrefix(p, "ERR:") {
			t.Fatal(p)
		}
		if seen[p] {
			t.Fatalf("并发分配了重复日志路径: %s", p)
		}
		seen[p] = true
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("日志路径应已占位: %s: %v", p, err)
		}
	}
}

func TestShouldPauseOnExit(t *testing.T) {
	cases := []struct {
		name        string
		code        int
		hasArgs     bool
		ownsConsole bool
		elevated    bool
		pauseFlag   bool
		jsonOut     bool
		want        bool
	}{
		{"双击带参数成功", exitOK, true, true, false, false, false, true},
		{"双击带参数失败", exitFailure, true, true, false, false, false, true},
		{"cmd 带参数", exitOK, true, false, false, false, false, false},
		{"双击无参数成功", exitOK, false, true, false, false, false, false},
		{"双击无参数失败", exitFailure, false, true, false, false, false, true},
		{"提权子进程无标志", exitOK, true, true, true, false, false, false},
		{"提权子进程有标志", exitOK, false, true, true, true, false, true},
		{"显式暂停标志", exitOK, false, false, false, true, false, true},
		{"双击带参数 JSON 成功", exitOK, true, true, false, false, true, false},
		{"双击带参数 JSON 失败", exitFailure, true, true, false, false, true, false},
		{"提权子进程 JSON 且带暂停标志", exitOK, false, true, true, true, true, false},
	}
	for _, c := range cases {
		if got := shouldPauseOnExit(c.code, c.hasArgs, c.ownsConsole, c.elevated, c.pauseFlag, c.jsonOut); got != c.want {
			t.Errorf("%s: shouldPauseOnExit(...) = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestFlagParsing(t *testing.T) {
	opts := &options{}
	fs, showVer := newFlagSet(opts)
	if err := fs.Parse([]string{"--check", "--json"}); err != nil {
		t.Fatalf("合法参数解析失败: %v", err)
	}
	if *showVer || !opts.check || !opts.jsonOut || fs.NArg() != 0 {
		t.Fatalf("参数解析结果不符: showVer=%v opts=%+v narg=%d", *showVer, opts, fs.NArg())
	}
	if err := fs.Parse([]string{"pos", "--version"}); err != nil {
		t.Fatalf("位置参数不应让 Parse 直接失败（由调用方统一拒绝）: %v", err)
	}
	if fs.NArg() != 2 {
		t.Fatalf("位置参数应被 NArg 检出，实际 %d", fs.NArg())
	}
	fs2, _ := newFlagSet(&options{})
	fs2.SetOutput(io.Discard)
	if err := fs2.Parse([]string{"--bogus"}); err == nil {
		t.Fatalf("未知参数应返回错误")
	}
	fs3, _ := newFlagSet(&options{})
	fs3.SetOutput(io.Discard)
	if err := fs3.Parse([]string{"-h"}); err == nil {
		t.Fatalf("-h 应返回 flag.ErrHelp")
	}
}
