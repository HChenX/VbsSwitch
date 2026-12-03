package state

import (
	"os"
	"path/filepath"
	"testing"
)

const braceGuid = "{0cb3b571-2f2e-4343-a879-d86a476d7215}"

func sampleSnapshot() *Snapshot {
	one := uint32(1)
	return &Snapshot{
		Schema:    SchemaVersion,
		CreatedAt: "2026-12-02T20:40:11+08:00",
		Kind:      KindPreDisable,
		Host:      HostInfo{Build: 26300},
		Registry: []RegValue{
			{Key: KeyDeviceGuard, Name: "EnableVirtualizationBasedSecurity", Exists: true, Type: "REG_DWORD", Dword: &one},
			{Key: KeyLsa, Name: "LsaCfgFlags", Exists: false},
		},
		BCD: BCDState{
			Current: map[string]BCDValue{
				"hypervisorlaunchtype": {Exists: false},
				"vsmlaunchtype":        {Exists: true, Value: "Auto"},
			},
			BootMgr:   map[string]BCDValue{"bootsequence": {Exists: true, Value: braceGuid}},
			SecConfig: SecEntry{Exists: false},
		},
	}
}

func findReg(vals []RegValue, key, name string) (RegValue, bool) {
	for _, v := range vals {
		if v.Key == key && v.Name == name {
			return v, true
		}
	}
	return RegValue{}, false
}

func TestSnapshotRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path, err := SaveSnapshot(dir, sampleSnapshot())
	if err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	got, err := LoadSnapshot(path)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if got.Kind != KindPreDisable || got.Schema != SchemaVersion {
		t.Fatalf("基本字段不一致: %+v", got)
	}
	v, ok := findReg(got.Registry, KeyDeviceGuard, "EnableVirtualizationBasedSecurity")
	if !ok || !v.Exists || v.DwordOr(0) != 1 {
		t.Fatalf("DWORD 值往返失败: %+v", v)
	}
	if b := got.BCD.BootMgr["bootsequence"]; !b.Exists || b.Value != braceGuid {
		t.Fatalf("BCD 往返失败: %+v", b)
	}
}

func TestNewSnapshotRejectsUnknownKind(t *testing.T) {
	if _, err := NewSnapshot(&State{}, "other"); err == nil {
		t.Fatalf("未知快照类型应报错")
	}
}

func TestLoadRejectsBadSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(path, []byte(`{"schema": 99, "kind": "pre-disable"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot(path); err == nil {
		t.Fatalf("不支持的 schema 应报错")
	}
}

func TestLoadRejectsInvalidKind(t *testing.T) {
	body := `{"schema":1,"kind":"disable"}`
	path := filepath.Join(t.TempDir(), "bad-kind.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot(path); err == nil {
		t.Fatalf("kind 非快照类型时应拒绝")
	}
}

func TestLoadAcceptsPreRestore(t *testing.T) {
	dir := t.TempDir()
	sn := sampleSnapshot()
	sn.Kind = KindPreRestore
	path, err := SaveSnapshot(dir, sn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot(path); err != nil {
		t.Fatalf("pre-restore 快照必须可以加载（用于手动回退）: %v", err)
	}
}

func TestLoadRejectsMissingBCD(t *testing.T) {
	body := `{"schema":1,"kind":"pre-disable","createdAt":"2026-01-01T00:00:00Z","registry":[{"key":"k","name":"n","exists":false}]}`
	path := filepath.Join(t.TempDir(), "nobcd.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot(path); err == nil {
		t.Fatalf("缺少 BCD 数据的快照应被拒绝")
	}
}

func TestLoadRejectsMissingBCDKeys(t *testing.T) {
	body := `{"schema":1,"kind":"pre-disable","createdAt":"2026-01-01T00:00:00Z","bcd":{"current":{},"bootmgr":{},"secConfig":{"exists":false}},"registry":[{"key":"k","name":"n","exists":false}]}`
	path := filepath.Join(t.TempDir(), "nokeys.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot(path); err == nil {
		t.Fatalf("缺少必需 BCD 键的快照应被拒绝")
	}
}

func TestLoadRejectsEmptyRegistry(t *testing.T) {
	body := `{"schema":1,"kind":"pre-disable","createdAt":"2026-01-01T00:00:00Z","bcd":{"current":{"hypervisorlaunchtype":{"exists":false},"vsmlaunchtype":{"exists":false}},"bootmgr":{"bootsequence":{"exists":false}},"secConfig":{"exists":false}}}`
	path := filepath.Join(t.TempDir(), "noreg.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot(path); err == nil {
		t.Fatalf("缺少注册表数据的快照应被拒绝")
	}
}

func TestLatestSnapshotIgnoresPreRestore(t *testing.T) {
	dir := t.TempDir()
	sn := sampleSnapshot()
	sn.Kind = KindPreRestore
	if _, err := SaveSnapshot(dir, sn); err != nil {
		t.Fatal(err)
	}
	if p := LatestSnapshot(dir); p != "" {
		t.Fatalf("默认还原不应选中 pre-restore 快照，实际: %s", p)
	}
	if _, err := SaveSnapshot(dir, sampleSnapshot()); err != nil {
		t.Fatal(err)
	}
	if p := LatestSnapshot(dir); p == "" {
		t.Fatalf("应能找到 pre-disable 快照")
	}
}

func TestSaveSnapshotAvoidsSameName(t *testing.T) {
	dir := t.TempDir()
	p1, err := SaveSnapshot(dir, sampleSnapshot())
	if err != nil {
		t.Fatal(err)
	}
	p2, err := SaveSnapshot(dir, sampleSnapshot())
	if err != nil {
		t.Fatal(err)
	}
	if p1 == p2 {
		t.Fatalf("同名快照不允许互相覆盖: %s", p1)
	}
}

func TestRunRecord(t *testing.T) {
	dir := t.TempDir()
	if r := LoadRecord(dir); r != nil {
		t.Fatalf("没有记录时应返回 nil")
	}
	in := &RunRecord{StageA: true, Completed: true, ESPBackup: `D:\code\VbsSwitch\backup\x.bak`, ESPLetter: "X:"}
	if err := SaveRecord(dir, in); err != nil {
		t.Fatal(err)
	}
	r := LoadRecord(dir)
	if r == nil || !r.StageA || !r.Completed || r.ESPLetter != "X:" || r.ESPBackup != in.ESPBackup {
		t.Fatalf("记录往返失败: %+v", r)
	}
}
