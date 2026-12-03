package state

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// SchemaVersion 是快照与执行记录的结构版本。
// 版本 1 的快照仍可读取：新增校验只要求本工具一直都会写入的字段。
const SchemaVersion = 1

// 快照类型。
const (
	KindPreDisable = "pre-disable" // 关闭前状态，默认还原的依据
	KindPreRestore = "pre-restore" // 还原前状态，可用于手动回退
)

func validKind(kind string) bool {
	return kind == KindPreDisable || kind == KindPreRestore
}

// HostInfo 记录生成快照时的主机信息。
type HostInfo struct {
	Build int `json:"build"`
}

// Snapshot 是某一时刻的完整状态。
type Snapshot struct {
	Schema    int        `json:"schema"`
	CreatedAt string     `json:"createdAt"`
	Kind      string     `json:"kind"`
	Host      HostInfo   `json:"host"`
	Registry  []RegValue `json:"registry"`
	BCD       BCDState   `json:"bcd"`
}

// NewSnapshot 由当前状态生成快照。
func NewSnapshot(s *State, kind string) (*Snapshot, error) {
	if !validKind(kind) {
		return nil, fmt.Errorf("未知快照类型 %q", kind)
	}
	return &Snapshot{
		Schema:    SchemaVersion,
		CreatedAt: time.Now().Format(time.RFC3339),
		Kind:      kind,
		Host:      HostInfo{Build: s.Build},
		Registry:  append([]RegValue{}, s.Registry...),
		BCD:       s.BCD,
	}, nil
}

// WriteAtomic 先写临时文件、落盘（fsync）后再改名。
func WriteAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp-%d", path, os.Getpid())
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	cleanup := func() { _ = f.Close(); _ = os.Remove(tmp) }
	if _, err := f.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// SaveSnapshot 把快照写入目录并返回完整路径。同名文件已存在时追加序号。
func SaveSnapshot(dir string, sn *Snapshot) (string, error) {
	base := fmt.Sprintf("snapshot-%s-%s", time.Now().Format("20060102-150405"), sn.Kind)
	path := filepath.Join(dir, base+".json")
	for i := 2; ; i++ {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			break
		}
		path = filepath.Join(dir, fmt.Sprintf("%s-%d.json", base, i))
	}
	b, err := json.MarshalIndent(sn, "", "  ")
	if err != nil {
		return "", err
	}
	b = append(b, '\n')
	if err := WriteAtomic(path, b); err != nil {
		return "", err
	}
	return path, nil
}

// LoadSnapshot 读取并严格校验快照。
func LoadSnapshot(path string) (*Snapshot, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var sn Snapshot
	if err := json.Unmarshal(b, &sn); err != nil {
		return nil, fmt.Errorf("快照解析失败: %w", err)
	}
	if sn.Schema != SchemaVersion {
		return nil, fmt.Errorf("快照版本不支持: %d（本工具支持 %d）", sn.Schema, SchemaVersion)
	}
	if !validKind(sn.Kind) {
		return nil, fmt.Errorf("不是可用的快照（kind=%q）: %s", sn.Kind, path)
	}
	if sn.CreatedAt == "" {
		return nil, fmt.Errorf("快照缺少创建时间: %s", path)
	}
	if _, err := time.Parse(time.RFC3339, sn.CreatedAt); err != nil {
		return nil, fmt.Errorf("快照创建时间格式错误: %s", path)
	}
	if err := validateBCD(sn.BCD); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(sn.Registry) == 0 {
		return nil, fmt.Errorf("快照缺少注册表数据: %s", path)
	}
	for _, v := range sn.Registry {
		if v.Key == "" || v.Name == "" {
			return nil, fmt.Errorf("快照包含无效的注册表项: %s", path)
		}
	}
	return &sn, nil
}

func validateBCD(b BCDState) error {
	if b.Current == nil || b.BootMgr == nil {
		return fmt.Errorf("快照缺少 BCD 数据")
	}
	for _, name := range []string{"hypervisorlaunchtype", "vsmlaunchtype"} {
		if _, ok := b.Current[name]; !ok {
			return fmt.Errorf("快照缺少 BCD {current} %s", name)
		}
	}
	if _, ok := b.BootMgr["bootsequence"]; !ok {
		return fmt.Errorf("快照缺少 BCD {bootmgr} bootsequence")
	}
	return nil
}

// ListSnapshots 返回目录下按时间倒序排列的快照文件。
func ListSnapshots(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		n := e.Name()
		if len(n) > 13 && n[:9] == "snapshot-" && filepath.Ext(n) == ".json" {
			out = append(out, filepath.Join(dir, n))
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out
}

// LatestSnapshot 返回最新一份关闭前快照，没有则返回空串。
func LatestSnapshot(dir string) string {
	for _, p := range ListSnapshots(dir) {
		sn, err := LoadSnapshot(p)
		if err != nil {
			continue
		}
		if sn.Kind == KindPreDisable {
			return p
		}
	}
	return ""
}

// RunRecord 记录执行状态，用于中断恢复与「上一轮是否无效」判断。
type RunRecord struct {
	Schema         int    `json:"schema"`
	UpdatedAt      string `json:"updatedAt"`
	StageA         bool   `json:"stageAApplied"`
	Deep           bool   `json:"deepStageApplied"`
	InProgress     bool   `json:"inProgress,omitempty"`
	Completed      bool   `json:"completed,omitempty"`
	SnapshotPath   string `json:"snapshotPath,omitempty"`
	ESPFileCreated bool   `json:"espFileCreated,omitempty"`
	ESPBackup      string `json:"espBackup,omitempty"`
	ESPLetter      string `json:"espLetter,omitempty"`
}

// LoadRecord 读取执行记录；不存在或损坏时返回 nil。
func LoadRecord(dir string) *RunRecord {
	b, err := os.ReadFile(filepath.Join(dir, "runrecord.json"))
	if err != nil {
		return nil
	}
	var r RunRecord
	if err := json.Unmarshal(b, &r); err != nil {
		return nil
	}
	if r.Schema != SchemaVersion {
		return nil
	}
	return &r
}

// SaveRecord 写入执行记录。
func SaveRecord(dir string, r *RunRecord) error {
	r.Schema = SchemaVersion
	r.UpdatedAt = time.Now().Format(time.RFC3339)
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return WriteAtomic(filepath.Join(dir, "runrecord.json"), append(b, '\n'))
}
