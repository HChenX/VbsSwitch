package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SchemaVersion 是快照与执行记录的结构版本。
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

// writeMu 串行化本进程内对状态文件的写入，避免并发写同一目标文件。
var writeMu sync.Mutex

// WriteAtomic 先写临时文件、落盘（fsync）后再改名。
func WriteAtomic(path string, data []byte) error {
	writeMu.Lock()
	defer writeMu.Unlock()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmp)
	}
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
	if err := os.Chmod(tmp, 0o644); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// maxNameAttempts 限制快照/日志重名避让的尝试次数，避免异常情况下无限循环。
const maxNameAttempts = 1000

// SaveSnapshot 把快照写入目录并返回完整路径。同秒重名时在 kind 前追加序号。
func SaveSnapshot(dir string, sn *Snapshot) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(sn, "", "  ")
	if err != nil {
		return "", err
	}
	b = append(b, '\n')
	stamp := time.Now().Format("20060102-150405")
	for i := 1; i <= maxNameAttempts; i++ {
		name := fmt.Sprintf("snapshot-%s-%s.json", stamp, sn.Kind)
		if i > 1 {
			name = fmt.Sprintf("snapshot-%s-%d-%s.json", stamp, i, sn.Kind)
		}
		path := filepath.Join(dir, name)
		_, statErr := os.Stat(path)
		switch {
		case statErr == nil:
			continue
		case errors.Is(statErr, fs.ErrNotExist):
			if err := WriteAtomic(path, b); err != nil {
				return "", err
			}
			return path, nil
		default:
			return "", fmt.Errorf("检查快照文件名失败: %w", statErr)
		}
	}
	return "", fmt.Errorf("无法分配唯一快照文件名（尝试 %d 次）", maxNameAttempts)
}

// LoadSnapshot 读取并校验快照。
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
	if err := validateRegistry(sn.Registry); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := sn.BCD.SecConfig.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &sn, nil
}

func validateBCD(b BCDState) error {
	if b.Current == nil || b.BootMgr == nil {
		return fmt.Errorf("快照缺少 BCD 数据")
	}
	for _, name := range []string{"hypervisorlaunchtype", "vsmlaunchtype"} {
		v, ok := b.Current[name]
		if !ok {
			return fmt.Errorf("快照缺少 BCD {current} %s", name)
		}
		if v.Exists && strings.TrimSpace(v.Value) == "" {
			return fmt.Errorf("快照 BCD {current} %s 存在但值为空", name)
		}
	}
	if v, ok := b.BootMgr["bootsequence"]; !ok {
		return fmt.Errorf("快照缺少 BCD {bootmgr} bootsequence")
	} else if v.Exists && strings.TrimSpace(v.Value) == "" {
		return fmt.Errorf("快照 BCD {{bootmgr}} bootsequence 存在但值为空")
	}
	return nil
}

func validateRegistry(vals []RegValue) error {
	if len(vals) == 0 {
		return fmt.Errorf("快照缺少注册表数据")
	}
	seen := map[string]bool{}
	for _, v := range vals {
		if err := v.Validate(); err != nil {
			return fmt.Errorf("快照包含无效的注册表项: %w", err)
		}
		id := strings.ToLower(v.Key) + "|" + strings.ToLower(v.Name)
		if seen[id] {
			return fmt.Errorf("快照包含重复的注册表项: %s\\%s", v.Key, v.Name)
		}
		seen[id] = true
	}
	for _, t := range WritableTargets() {
		id := strings.ToLower(t.Key) + "|" + strings.ToLower(t.Name)
		if !seen[id] {
			return fmt.Errorf("快照缺少可还原的注册表项: %s\\%s", t.Key, t.Name)
		}
	}
	return nil
}

// 兼容两种历史命名：序号在 kind 前（当前）或在 kind 后（旧）。
var snapshotNamePattern = regexp.MustCompile(`^snapshot-(\d{8}-\d{6})(?:-(\d+))?-(pre-disable|pre-restore)(?:-(\d+))?\.json$`)

type snapshotCandidate struct {
	path string
	ts   time.Time
	seq  int
}

// LatestSnapshot 返回最新一份可用的关闭前快照；没有快照时返回空串。
// 目录读失败或最新快照损坏时返回错误，不静默退回到更旧的快照。
func LatestSnapshot(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("读取快照目录失败: %w", err)
	}
	var list []snapshotCandidate
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := snapshotNamePattern.FindStringSubmatch(e.Name())
		if m == nil || m[3] != KindPreDisable {
			continue
		}
		ts, err := time.ParseInLocation("20060102-150405", m[1], time.Local)
		if err != nil {
			continue
		}
		seq := 1
		for _, g := range []string{m[2], m[4]} {
			if g == "" {
				continue
			}
			n, err := strconv.Atoi(g)
			if err != nil {
				continue
			}
			if n > seq {
				seq = n
			}
		}
		list = append(list, snapshotCandidate{path: filepath.Join(dir, e.Name()), ts: ts, seq: seq})
	}
	if len(list) == 0 {
		return "", nil
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].ts.Equal(list[j].ts) {
			return list[i].seq > list[j].seq
		}
		return list[i].ts.After(list[j].ts)
	})
	best := list[0].path
	if _, err := LoadSnapshot(best); err != nil {
		return "", fmt.Errorf("最新快照不可用（%s）: %w", filepath.Base(best), err)
	}
	return best, nil
}

// RunRecord 记录执行状态，用于中断恢复与「上一轮是否无效」判断。
type RunRecord struct {
	Schema          int    `json:"schema"`
	UpdatedAt       string `json:"updatedAt"`
	UptimeSeconds   int64  `json:"uptimeSeconds,omitempty"`
	BootID          uint32 `json:"bootId,omitempty"`
	StageA          bool   `json:"stageAApplied"`
	Deep            bool   `json:"deepStageApplied"`
	InProgress      bool   `json:"inProgress,omitempty"`
	Completed       bool   `json:"completed,omitempty"`
	SnapshotPath    string `json:"snapshotPath,omitempty"`
	ESPFileCreated  bool   `json:"espFileCreated,omitempty"`
	ESPBackup       string `json:"espBackup,omitempty"`
	ESPLetter       string `json:"espLetter,omitempty"`
	ESPVolumeSerial uint32 `json:"espVolumeSerial,omitempty"`
}

// LoadRecord 读取执行记录。
// 返回 (nil,nil) 表示记录不存在；(nil,err) 表示记录存在但不可读/损坏/版本不符，
// 调用方不得把后者当成「没有记录」。
func LoadRecord(dir string) (*RunRecord, error) {
	b, err := os.ReadFile(filepath.Join(dir, "runrecord.json"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("读取执行记录失败: %w", err)
	}
	var r RunRecord
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("执行记录损坏: %w", err)
	}
	if r.Schema != SchemaVersion {
		return nil, fmt.Errorf("执行记录版本不支持: %d（本工具支持 %d）", r.Schema, SchemaVersion)
	}
	if r.UpdatedAt == "" {
		return nil, fmt.Errorf("执行记录缺少更新时间")
	}
	if _, err := time.Parse(time.RFC3339, r.UpdatedAt); err != nil {
		return nil, fmt.Errorf("执行记录更新时间格式错误: %w", err)
	}
	return &r, nil
}

// SaveRecord 写入执行记录。函数不修改调用方传入的结构体。
func SaveRecord(dir string, r *RunRecord) error {
	if r == nil {
		return fmt.Errorf("执行记录为空")
	}
	cp := *r
	cp.Schema = SchemaVersion
	cp.UpdatedAt = time.Now().Format(time.RFC3339)
	cp.UptimeSeconds = uptimeSeconds()
	cp.BootID = bootID()
	b, err := json.MarshalIndent(&cp, "", "  ")
	if err != nil {
		return err
	}
	return WriteAtomic(filepath.Join(dir, "runrecord.json"), append(b, '\n'))
}

// 本工具原子写产生的临时文件名。只按这些精确模式清理，避免删除用户文件。
var stateTempPatterns = []*regexp.Regexp{
	regexp.MustCompile(`^runrecord\.json\.tmp-[0-9]+$`),
	regexp.MustCompile(`^snapshot-\d{8}-\d{6}(?:-\d+)?-(?:pre-disable|pre-restore)(?:-\d+)?\.json\.tmp-[0-9]+$`),
	regexp.MustCompile(`^SecConfig\.efi\.[0-9]+\.[0-9]+\.bak\.tmp-[0-9]+$`),
}

func isStateTempFile(name string) bool {
	for _, p := range stateTempPatterns {
		if p.MatchString(name) {
			return true
		}
	}
	return false
}

// CleanupTempFiles 删除目录下由本工具原子写留下的临时文件。
func CleanupTempFiles(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if isStateTempFile(e.Name()) {
			if err := os.Remove(filepath.Join(dir, e.Name())); err == nil {
				n++
			}
		}
	}
	return n
}
