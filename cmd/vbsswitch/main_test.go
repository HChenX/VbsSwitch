package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vbsswitch/internal/state"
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
	p1 := newLogPath(base)
	if err := os.MkdirAll(filepath.Dir(p1), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p1, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	p2 := newLogPath(base)
	if p1 == p2 {
		t.Fatalf("已存在同名日志时应追加序号: %s", p1)
	}
	if !strings.HasSuffix(p1, ".log") || !strings.HasSuffix(p2, ".log") {
		t.Fatalf("日志路径后缀应为 .log")
	}
}

func TestToShape(t *testing.T) {
	zero := uint32(0)
	s := &state.State{
		OS: "Windows 11 Pro", Build: 26300, UBR: 10075, Firmware: "UEFI",
		VBSKnown: true, VBSStatus: 2, VBSSource: "Win32_DeviceGuard",
		SvcsRunning: []int{2},
		Registry: []state.RegValue{
			{Key: state.KeyDeviceGuard, Name: "EnableVirtualizationBasedSecurity", Exists: true, Dword: &zero},
			{Key: state.KeyHVCI, Name: "Enabled", Exists: true, Dword: &zero},
		},
		BCD: state.BCDState{
			Current: map[string]state.BCDValue{
				"hypervisorlaunchtype": {Exists: true, Value: "off"},
				"vsmlaunchtype":        {Exists: false},
			},
			BootMgr: map[string]state.BCDValue{"bootsequence": {Exists: false}},
		},
	}
	sh := toShape(s)
	if sh.OS != s.OS || sh.VBSStatus != 2 || sh.HypervisorLaunch != "off" || sh.VSMLaunch != "<unset>" {
		t.Fatalf("状态输出字段不符合预期: %+v", sh)
	}
	if !sh.HVCIRunning || sh.HVCIEnabled {
		t.Fatalf("HVCI 字段不符合预期: %+v", sh)
	}
}
func TestResolveBaseline(t *testing.T) {
	if p, err := resolveBaseline(nil); err != nil || p != "" {
		t.Fatalf("无记录时应返回空: %q %v", p, err)
	}
	dir := t.TempDir()
	st := &state.State{
		Registry: []state.RegValue{{Key: "k", Name: "n"}},
		BCD: state.BCDState{
			Current: map[string]state.BCDValue{
				"hypervisorlaunchtype": {Exists: false},
				"vsmlaunchtype":        {Exists: false},
			},
			BootMgr: map[string]state.BCDValue{"bootsequence": {Exists: false}},
		},
	}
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
