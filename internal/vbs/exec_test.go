package vbs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vbsswitch/internal/bcd"
	"vbsswitch/internal/logx"
)

func TestCopyFile(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.efi")
	content := []byte("SecConfig-binary-content")
	if err := os.WriteFile(src, content, 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "sub", "dst.efi")
	if err := copyFile(src, dst); err != nil {
		t.Fatalf("复制失败: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(content) {
		t.Fatalf("复制内容不一致: %q", got)
	}
	// 覆盖已有文件
	content2 := []byte("second")
	if err := os.WriteFile(src, content2, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(src, dst); err != nil {
		t.Fatalf("覆盖复制失败: %v", err)
	}
	got, _ = os.ReadFile(dst)
	if string(got) != string(content2) {
		t.Fatalf("覆盖后内容不一致: %q", got)
	}
	// 源不存在时报错
	if err := copyFile(filepath.Join(dir, "missing"), dst); err == nil {
		t.Fatalf("源不存在应报错")
	}
	// 不应残留临时文件
	entries, _ := os.ReadDir(filepath.Dir(dst))
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") || strings.Contains(e.Name(), ".old-") {
			t.Fatalf("残留临时文件: %s", e.Name())
		}
	}
}

func TestCopyFileReadOnlyTarget(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	dst := filepath.Join(dir, "dst.bin")
	if err := os.WriteFile(src, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dst, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(src, dst); err != nil {
		t.Fatalf("只读目标的覆盖复制失败: %v", err)
	}
	got, _ := os.ReadFile(dst)
	if string(got) != "new" {
		t.Fatalf("覆盖后内容不一致: %q", got)
	}
}

func TestSameFileContent(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.bin")
	b := filepath.Join(dir, "b.bin")
	if err := os.WriteFile(a, []byte("same"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte("same"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !sameFileContent(a, b) {
		t.Fatalf("内容相同应返回 true")
	}
	if err := os.WriteFile(b, []byte("diff"), 0o644); err != nil {
		t.Fatal(err)
	}
	if sameFileContent(a, b) {
		t.Fatalf("内容不同应返回 false")
	}
}

func TestKeyAliasDistinguishesPolicy(t *testing.T) {
	local := keyAlias(`SYSTEM\CurrentControlSet\Control\DeviceGuard`)
	policy := keyAlias(`SOFTWARE\Policies\Microsoft\Windows\DeviceGuard`)
	if local == policy {
		t.Fatalf("本地键与策略键的别名不能相同: %s", local)
	}
	if policy != "policy.DeviceGuard" {
		t.Fatalf("策略键别名 = %q", policy)
	}
}

func TestPointsToSec(t *testing.T) {
	if !pointsToSec("{0cb3b571-2f2e-4343-a879-d86a476d7215}") {
		t.Fatalf("应识别 SecConfig GUID")
	}
	if pointsToSec("{current}") {
		t.Fatalf("普通条目不应识别为 SecConfig GUID")
	}
	if pointsToSec("") {
		t.Fatalf("空值不应识别为 SecConfig GUID")
	}
	_ = bcd.SecGUID
}

func newTestEnv(t *testing.T) *Env {
	t.Helper()
	dir := t.TempDir()
	l, err := logx.New(filepath.Join(dir, "test.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	return &Env{Log: l, BackupDir: filepath.Join(dir, "backup")}
}

func TestExecuteRollsBackFailedStep(t *testing.T) {
	old := applyItem
	defer func() { applyItem = old }()
	env := newTestEnv(t)
	var calls []string
	applyItem = func(it *Item, env *Env) error {
		calls = append(calls, it.ID)
		if it.ID == "fail" {
			return errors.New("boom")
		}
		return nil
	}
	p := &Plan{Items: []Item{
		{ID: "ok1", Action: ActRegSet, Undo: []Item{{ID: "undo1"}}},
		{ID: "fail", Action: ActRegSet, Undo: []Item{{ID: "undo2"}}},
	}}
	if err := Execute(p, env); err == nil {
		t.Fatalf("失败步骤应返回错误")
	}
	want := []string{"ok1", "fail", "undo2", "undo1"}
	if strings.Join(calls, ",") != strings.Join(want, ",") {
		t.Fatalf("回滚顺序不符: got=%v want=%v", calls, want)
	}
	if len(env.RollbackFailures()) != 0 {
		t.Fatalf("回滚成功时不应记录失败: %v", env.RollbackFailures())
	}
}

func TestExecuteRecordsRollbackFailure(t *testing.T) {
	old := applyItem
	defer func() { applyItem = old }()
	env := newTestEnv(t)
	applyItem = func(it *Item, env *Env) error {
		if strings.HasPrefix(it.ID, "undo") {
			return errors.New("undo failed")
		}
		if it.ID == "fail" {
			return errors.New("boom")
		}
		return nil
	}
	p := &Plan{Items: []Item{
		{ID: "ok1", Action: ActRegSet, Undo: []Item{{ID: "undo1", Title: "撤销 ok1"}}},
		{ID: "fail", Action: ActRegSet, Undo: []Item{{ID: "undo2", Title: "撤销 fail"}}},
	}}
	if err := Execute(p, env); err == nil {
		t.Fatalf("失败步骤应返回错误")
	}
	if failures := env.RollbackFailures(); len(failures) != 2 {
		t.Fatalf("两个回滚失败都应被记录，实际 %v", failures)
	}
}

func TestRestoreESPKnownStateRefusesMissingBackup(t *testing.T) {
	env := newTestEnv(t)
	env.espLetter = "X:"
	env.espHadFile = true
	env.espBackup = ""
	restoreESPKnownState(env, `\EFI\Microsoft\Boot\SecConfig.efi`)
	if got := env.RollbackFailures(); len(got) != 1 {
		t.Fatalf("缺少备份时应记录回滚失败，实际 %v", got)
	}
}

func TestActESPRestoreRejectsOutsideBackup(t *testing.T) {
	env := newTestEnv(t)
	env.espLetter = "X:"
	outside := filepath.Join(t.TempDir(), "outside.bak")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	it := &Item{Action: ActESPRestore, Name: `\EFI\Microsoft\Boot\SecConfig.efi`, Value: outside}
	if err := runItem(it, env); err == nil {
		t.Fatalf("备份目录外的路径必须拒绝")
	}
}

func TestResolveItemValue(t *testing.T) {
	if got := resolveItemValue("partition={{ESP}}:", "X:"); got != "partition=X:" {
		t.Fatalf("占位符替换错误: %q", got)
	}
	if got := resolveItemValue("off", "X:"); got != "off" {
		t.Fatalf("无占位符时不应改变: %q", got)
	}
}

func TestBackupRecordUsable(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.bak")
	if !backupRecordUsable(dir, true, "") {
		t.Fatalf("created=true 时应可跳过备份")
	}
	if backupRecordUsable(dir, false, "") {
		t.Fatalf("空备份路径不应可跳过")
	}
	if backupRecordUsable(dir, false, missing) {
		t.Fatalf("备份缺失时不应跳过")
	}
	empty := filepath.Join(dir, "empty.bak")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if backupRecordUsable(dir, false, empty) {
		t.Fatalf("0 字节备份不应视为可用")
	}
	ok := filepath.Join(dir, "ok.bak")
	if err := os.WriteFile(ok, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !backupRecordUsable(dir, false, ok) {
		t.Fatalf("有效备份应可跳过")
	}
	if backupRecordUsable(dir, false, dir) {
		t.Fatalf("目录不应视为可用备份")
	}
	outside := filepath.Join(t.TempDir(), "outside.bak")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if backupRecordUsable(dir, false, outside) {
		t.Fatalf("备份目录外的文件不应视为可用")
	}
}

func TestValidateBackupPath(t *testing.T) {
	root := t.TempDir()
	ok := filepath.Join(root, "SecConfig.efi.1.2.bak")
	if err := os.WriteFile(ok, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateBackupPath(root, ok); err != nil {
		t.Fatalf("备份目录内文件应通过: %v", err)
	}
	if err := ValidateBackupPath(root, filepath.Join(root, "missing.bak")); err == nil {
		t.Fatalf("不存在的备份应拒绝")
	}
	empty := filepath.Join(root, "empty.bak")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateBackupPath(root, empty); err == nil {
		t.Fatalf("0 字节备份应拒绝")
	}
	outside := filepath.Join(t.TempDir(), "outside.bak")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateBackupPath(root, outside); err == nil {
		t.Fatalf("备份目录外文件应拒绝")
	}
	if err := ValidateBackupPath(root, root); err == nil {
		t.Fatalf("目录应拒绝")
	}
}
