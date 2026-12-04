package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testSecGUID = "{0cb3b571-2f2e-4343-a879-d86a476d7215}"

// fullRegistry 返回包含全部可写目标的注册表快照（默认不存在）。
func fullRegistry() []RegValue {
	out := make([]RegValue, 0, len(WritableTargets()))
	for _, t := range WritableTargets() {
		out = append(out, RegValue{Key: t.Key, Name: t.Name, Exists: false})
	}
	return out
}

func setReg(vals []RegValue, key, name string, v RegValue) []RegValue {
	for i := range vals {
		if strings.EqualFold(vals[i].Key, key) && strings.EqualFold(vals[i].Name, name) {
			v.Key, v.Name = key, name
			vals[i] = v
			return vals
		}
	}
	v.Key, v.Name = key, name
	return append(vals, v)
}

func sampleSnapshot() *Snapshot {
	one := uint32(1)
	reg := fullRegistry()
	reg = setReg(reg, KeyDeviceGuard, "EnableVirtualizationBasedSecurity",
		RegValue{Exists: true, Type: "REG_DWORD", RegType: 4, Dword: &one})
	reg = setReg(reg, KeyLsa, "LsaCfgFlags", RegValue{Exists: false})
	return &Snapshot{
		Schema:    SchemaVersion,
		CreatedAt: "2026-12-02T20:40:11+08:00",
		Kind:      KindPreDisable,
		Host:      HostInfo{Build: 26300},
		Registry:  reg,
		BCD: BCDState{
			Current: map[string]BCDValue{
				"hypervisorlaunchtype": {Exists: false},
				"vsmlaunchtype":        {Exists: true, Value: "Auto"},
			},
			BootMgr:   map[string]BCDValue{"bootsequence": {Exists: true, Value: testSecGUID}},
			SecConfig: SecEntry{Exists: false},
		},
	}
}

func findReg(vals []RegValue, key, name string) (RegValue, bool) {
	for _, v := range vals {
		if strings.EqualFold(v.Key, key) && strings.EqualFold(v.Name, name) {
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
	if b := got.BCD.BootMgr["bootsequence"]; !b.Exists || b.Value != testSecGUID {
		t.Fatalf("BCD 往返失败: %+v", b)
	}
}

func TestNewSnapshotRejectsUnknownKind(t *testing.T) {
	if _, err := NewSnapshot(&State{}, "other"); err == nil {
		t.Fatalf("未知快照类型应报错")
	}
}

func TestLoadRejectsBadSnapshot(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		body string
	}{
		{"bad-schema", `{"schema": 99, "kind": "pre-disable"}`},
		{"bad-kind", `{"schema":1,"kind":"disable"}`},
		{"no-created", `{"schema":1,"kind":"pre-disable"}`},
		{"bad-created", `{"schema":1,"kind":"pre-disable","createdAt":"not-time"}`},
	}
	for _, c := range cases {
		path := filepath.Join(dir, c.name+".json")
		if err := os.WriteFile(path, []byte(c.body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadSnapshot(path); err == nil {
			t.Fatalf("%s: 应拒绝", c.name)
		}
	}
}

func TestLoadRejectsIncompleteBCD(t *testing.T) {
	dir := t.TempDir()
	base := sampleSnapshot()
	base.Registry = fullRegistry()
	body, _ := json.Marshal(map[string]any{
		"schema": 1, "kind": KindPreDisable, "createdAt": "2026-01-01T00:00:00Z",
		"bcd":      map[string]any{"current": map[string]any{}, "bootmgr": map[string]any{}},
		"registry": base.Registry,
	})
	path := filepath.Join(dir, "nobcd.json")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot(path); err == nil {
		t.Fatalf("缺少必需 BCD 键的快照应被拒绝")
	}
}

func TestLoadRejectsEmptyRegistry(t *testing.T) {
	dir := t.TempDir()
	base := sampleSnapshot()
	body, _ := json.Marshal(&Snapshot{Schema: 1, CreatedAt: "2026-01-01T00:00:00Z",
		Kind: KindPreDisable, Registry: []RegValue{}, BCD: base.BCD})
	path := filepath.Join(dir, "noreg.json")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot(path); err == nil {
		t.Fatalf("缺少注册表数据的快照应被拒绝")
	}
}

func TestLoadRejectsDuplicateAndMissingTargets(t *testing.T) {
	dir := t.TempDir()
	base := sampleSnapshot()
	dup := append([]RegValue{}, base.Registry...)
	dup = append(dup, dup[0])
	sn := *base
	sn.Registry = dup
	path := filepath.Join(dir, "dup.json")
	b, _ := json.Marshal(&sn)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot(path); err == nil {
		t.Fatalf("重复注册表项应被拒绝")
	}
	missing := []RegValue{{Key: KeyDeviceGuard, Name: "EnableVirtualizationBasedSecurity", Exists: false}}
	sn.Registry = missing
	path = filepath.Join(dir, "missing.json")
	b, _ = json.Marshal(&sn)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot(path); err == nil {
		t.Fatalf("缺少可还原注册表项应被拒绝")
	}
}

func TestLoadRejectsDwordWithoutData(t *testing.T) {
	sn := sampleSnapshot()
	sn.Registry = setReg(sn.Registry, KeyDeviceGuard, "EnableVirtualizationBasedSecurity",
		RegValue{Exists: true, Type: "REG_DWORD", RegType: 4})
	b, _ := json.Marshal(sn)
	path := filepath.Join(t.TempDir(), "dword-nodata.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot(path); err == nil {
		t.Fatalf("存在但缺少 DWORD 数据的快照应被拒绝")
	}
}

func TestLoadRejectsStringWithoutData(t *testing.T) {
	sn := sampleSnapshot()
	sn.Registry = setReg(sn.Registry, KeyDeviceGuard, "EnableVirtualizationBasedSecurity",
		RegValue{Exists: true, Type: "REG_SZ", RegType: 1})
	b, _ := json.Marshal(sn)
	path := filepath.Join(t.TempDir(), "str-nodata.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot(path); err == nil {
		t.Fatalf("存在但缺少字符串数据的快照应被拒绝")
	}
}

func TestLoadRejectsEmptySecConfigField(t *testing.T) {
	sn := sampleSnapshot()
	yes := true
	sn.BCD.SecConfig = SecEntry{Exists: true, Description: "DebugTool", Path: testSecGUID,
		Device: "", DeviceSet: &yes}
	b, _ := json.Marshal(sn)
	path := filepath.Join(t.TempDir(), "sec-empty-device.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot(path); err == nil {
		t.Fatalf("SecConfig 字段存在但为空应被拒绝")
	}
}

func TestLoadAcceptsEmptyBinary(t *testing.T) {
	sn := sampleSnapshot()
	sn.Registry = setReg(sn.Registry, KeyLsa, "LsaCfgFlags",
		RegValue{Exists: true, Type: "REG_BINARY", RegType: 3})
	b, _ := json.Marshal(sn)
	path := filepath.Join(t.TempDir(), "empty-binary.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot(path); err != nil {
		t.Fatalf("空二进制值应可加载: %v", err)
	}
}

func TestLoadRecordRejectsBadTime(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"missing": `{"schema":1}`,
		"bad":     `{"schema":1,"updatedAt":"not-time"}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, "runrecord.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadRecord(dir); err == nil {
			t.Fatalf("%s: 更新时间无效的记录应被拒绝", name)
		}
	}
}

func TestLoadRejectsSecConfigWithoutPath(t *testing.T) {
	dir := t.TempDir()
	sn := sampleSnapshot()
	sn.BCD.SecConfig = SecEntry{Exists: true}
	b, _ := json.Marshal(sn)
	path := filepath.Join(dir, "sec-nopath.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot(path); err == nil {
		t.Fatalf("SecConfig 缺少 path 应被拒绝")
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

func writeSnapshot(t *testing.T, dir, name string, sn *Snapshot) string {
	t.Helper()
	b, err := json.Marshal(sn)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLatestSnapshotPicksNewest(t *testing.T) {
	dir := t.TempDir()
	a := sampleSnapshot()
	a.CreatedAt = "2026-01-01T00:00:00Z"
	writeSnapshot(t, dir, "snapshot-20260101-000000-pre-disable.json", a)
	b := sampleSnapshot()
	b.CreatedAt = "2026-01-01T00:00:01Z"
	writeSnapshot(t, dir, "snapshot-20260101-000001-pre-disable.json", b)
	got, err := LatestSnapshot(dir)
	if err != nil {
		t.Fatalf("LatestSnapshot 失败: %v", err)
	}
	if filepath.Base(got) != "snapshot-20260101-000001-pre-disable.json" {
		t.Fatalf("应选中较新的快照，实际 %s", got)
	}
}

func TestLatestSnapshotSameSecondSequence(t *testing.T) {
	dir := t.TempDir()
	a := sampleSnapshot()
	writeSnapshot(t, dir, "snapshot-20260101-000000-pre-disable.json", a)
	b := sampleSnapshot()
	writeSnapshot(t, dir, "snapshot-20260101-000000-2-pre-disable.json", b)
	got, err := LatestSnapshot(dir)
	if err != nil {
		t.Fatalf("LatestSnapshot 失败: %v", err)
	}
	if filepath.Base(got) != "snapshot-20260101-000000-2-pre-disable.json" {
		t.Fatalf("同秒序号更大的快照应更新，实际 %s", got)
	}
}

func TestLatestSnapshotIgnoresPreRestore(t *testing.T) {
	dir := t.TempDir()
	sn := sampleSnapshot()
	sn.Kind = KindPreRestore
	writeSnapshot(t, dir, "snapshot-20260101-000000-pre-restore.json", sn)
	got, err := LatestSnapshot(dir)
	if err != nil || got != "" {
		t.Fatalf("默认还原不应选中 pre-restore 快照: %q %v", got, err)
	}
	writeSnapshot(t, dir, "snapshot-20260101-000000-pre-disable.json", sampleSnapshot())
	if got, err := LatestSnapshot(dir); err != nil || got == "" {
		t.Fatalf("应能找到 pre-disable 快照: %q %v", got, err)
	}
}

func TestLatestSnapshotCorruptNewestIsError(t *testing.T) {
	dir := t.TempDir()
	writeSnapshot(t, dir, "snapshot-20260101-000000-pre-disable.json", sampleSnapshot())
	writeSnapshot(t, dir, "snapshot-20260101-000001-pre-disable.json", sampleSnapshot())
	path := filepath.Join(dir, "snapshot-20260101-000001-pre-disable.json")
	if err := os.WriteFile(path, []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LatestSnapshot(dir); err == nil {
		t.Fatalf("最新快照损坏时必须报错，不能静默回退")
	}
}

func TestLatestSnapshotMissingDir(t *testing.T) {
	p, err := LatestSnapshot(filepath.Join(t.TempDir(), "nope"))
	if err != nil || p != "" {
		t.Fatalf("目录不存在时应返回空且无错误: %q %v", p, err)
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
	if r, err := LoadRecord(dir); err != nil || r != nil {
		t.Fatalf("没有记录时应返回 (nil,nil): %+v %v", r, err)
	}
	in := &RunRecord{StageA: true, Completed: true, ESPBackup: `D:\code\VbsSwitch\backup\x.bak`, ESPLetter: "X:", ESPVolumeSerial: 12345}
	if err := SaveRecord(dir, in); err != nil {
		t.Fatal(err)
	}
	r, err := LoadRecord(dir)
	if err != nil {
		t.Fatalf("读取记录失败: %v", err)
	}
	if r == nil || !r.StageA || !r.Completed || r.ESPLetter != "X:" || r.ESPBackup != in.ESPBackup ||
		r.ESPVolumeSerial != in.ESPVolumeSerial || r.UptimeSeconds == 0 {
		t.Fatalf("记录往返失败: %+v", r)
	}
}

func TestLoadRecordCorruptIsError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "runrecord.json"), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRecord(dir); err == nil {
		t.Fatalf("损坏的执行记录必须返回错误")
	}
	var bad RunRecord
	bad.Schema = 99
	b, _ := json.Marshal(&bad)
	if err := os.WriteFile(filepath.Join(dir, "runrecord.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRecord(dir); err == nil {
		t.Fatalf("版本不符的执行记录必须返回错误")
	}
}

func TestWriteAtomicConcurrent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runrecord.json")
	done := make(chan struct{})
	for i := 0; i < 32; i++ {
		i := i
		go func() {
			_ = WriteAtomic(path, []byte(strings.Repeat(string(rune('a'+i%26)), 100)))
			done <- struct{}{}
		}()
	}
	for i := 0; i < 32; i++ {
		<-done
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) != 100 {
		t.Fatalf("并发写后文件长度异常: %d", len(b))
	}
	for i := 1; i < len(b); i++ {
		if b[i] != b[0] {
			t.Fatalf("并发写产生了交错内容")
		}
	}
}

func TestCleanupTempFiles(t *testing.T) {
	dir := t.TempDir()
	temps := []string{
		"runrecord.json.tmp-123",
		"snapshot-20260101-000000-pre-disable.json.tmp-1",
		"snapshot-20260101-000000-2-pre-disable.json.tmp-2",
		"SecConfig.efi.123.456.bak.tmp-1",
	}
	for _, name := range temps {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	keep := []string{
		"keep.json",
		"notes.tmp-1",
		"snapshot-notes.json.tmp-1",
		"runrecord.json.tmp-abc",
		"SecConfig.efi.123.456.bak.tmp-abc",
	}
	for _, name := range keep {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if n := CleanupTempFiles(dir); n != len(temps) {
		t.Fatalf("应清理 %d 个工具临时文件，实际 %d", len(temps), n)
	}
	for _, name := range temps {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("工具临时文件未删除: %s", name)
		}
	}
	for _, name := range keep {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("无关文件不应被删除: %s: %v", name, err)
		}
	}
}

func TestSaveSnapshotSameSecondLatest(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for i := 0; i < 4; i++ {
		p, err := SaveSnapshot(dir, sampleSnapshot())
		if err != nil {
			t.Fatal(err)
		}
		if snapshotNamePattern.FindStringSubmatch(filepath.Base(p)) == nil {
			t.Fatalf("快照文件名不符合命名规则: %s", p)
		}
		paths = append(paths, p)
	}
	got, err := LatestSnapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != paths[len(paths)-1] {
		t.Fatalf("应选择最后写入的快照: got=%s want=%s", filepath.Base(got), filepath.Base(paths[len(paths)-1]))
	}
}

func TestLatestSnapshotLegacySequenceName(t *testing.T) {
	dir := t.TempDir()
	writeSnapshot(t, dir, "snapshot-20260101-000000-pre-disable.json", sampleSnapshot())
	writeSnapshot(t, dir, "snapshot-20260101-000000-pre-disable-2.json", sampleSnapshot())
	got, err := LatestSnapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(got) != "snapshot-20260101-000000-pre-disable-2.json" {
		t.Fatalf("旧格式序号快照应可识别且序号更大者更新，实际 %s", filepath.Base(got))
	}
	// 只剩带序号文件时也必须能识别。
	dir2 := t.TempDir()
	writeSnapshot(t, dir2, "snapshot-20260101-000000-2-pre-disable.json", sampleSnapshot())
	got, err = LatestSnapshot(dir2)
	if err != nil || got == "" {
		t.Fatalf("只有带序号快照时应能找到: %q %v", got, err)
	}
}

func TestSaveRecordDoesNotMutateCaller(t *testing.T) {
	dir := t.TempDir()
	in := &RunRecord{StageA: true}
	if err := SaveRecord(dir, in); err != nil {
		t.Fatal(err)
	}
	if in.Schema != 0 || in.UpdatedAt != "" || in.UptimeSeconds != 0 {
		t.Fatalf("SaveRecord 不应修改调用方结构体: %+v", in)
	}
	r, err := LoadRecord(dir)
	if err != nil || r == nil {
		t.Fatalf("读取失败: %v", err)
	}
	if r.Schema != SchemaVersion || r.UpdatedAt == "" || r.UptimeSeconds <= 0 {
		t.Fatalf("记录缺少必要字段: %+v", r)
	}
}
