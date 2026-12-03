package bcd

import (
	"fmt"
	"strings"

	"vbsswitch/internal/winapi"
)

// 本文件封装 bcdedit.exe。
//
// bcdedit 的行为约束（当前实现依赖）：
//   - /enum 一个不存在的 GUID 返回 0，输出里没有该 GUID。
//   - /delete 不存在的 GUID、/deletevalue 不存在的元素返回非 0。
//   - 输出本地化，但本工具使用的字段名（path/device/loadoptions/bootsequence 等）是英文 ASCII。
// 因此「存在性」必须解析输出判断，删除操作必须容忍「本来就不存在」，并读失败与不存在严格区分。

// SecGUID 是微软 SecConfig 工具使用的固定引导项 GUID。
const SecGUID = "{0cb3b571-2f2e-4343-a879-d86a476d7215}"

// SecDescription 是该引导项的描述。
const SecDescription = "DebugTool"

// SecLoadOptions 是关闭 Credential Guard / VBS 的启动参数。
// DISABLE-LSA-ISO 有官方文档；DISABLE-VBS 仅见社区实践，见 docs/DESIGN.md。
const SecLoadOptions = "DISABLE-LSA-ISO,DISABLE-VBS"

// SecPath 是 ESP 上的 SecConfig.efi 路径。
const SecPath = `\EFI\Microsoft\Boot\SecConfig.efi`

// Result 是一次 bcdedit 调用的结果。
type Result struct {
	Raw      string
	Stderr   string
	ExitCode int
	Err      error
	TimedOut bool
}

// runner 可被测试替换，便于覆盖错误路径。
var runner = func(args ...string) Result {
	exe, err := winapi.SystemExecutable("bcdedit.exe")
	if err != nil {
		return Result{Err: err, ExitCode: -1}
	}
	r := winapi.RunTimeout(winapi.DefaultTimeout, exe, args...)
	return Result{Raw: r.Stdout, Stderr: r.Stderr, ExitCode: r.ExitCode, Err: r.Err, TimedOut: r.TimedOut}
}

func detail(r Result) string {
	if d := strings.TrimSpace(r.Stderr); d != "" {
		return d
	}
	if d := strings.TrimSpace(r.Raw); d != "" {
		return d
	}
	if r.Err != nil {
		return r.Err.Error()
	}
	return "exit code " + fmt.Sprint(r.ExitCode)
}

func fail(args []string, r Result) error {
	return fmt.Errorf("bcdedit %s 失败: %s", strings.Join(args, " "), detail(r))
}

// Enum 解析某个引导项，返回 ASCII 键值对、原始输出与错误。
// 返回 error 表示「没读到」；这与「读到了但元素不存在」必须区分开，
// 否则一次偶发失败会被记成 exists:false 写进快照，还原时就会去删真实配置。
func Enum(entry string) (map[string]string, string, error) {
	args := []string{"/enum", entry, "/v"}
	r := runner(args...)
	raw := r.Raw + r.Stderr
	switch {
	case r.TimedOut:
		return nil, raw, fmt.Errorf("bcdedit /enum %s 超时", entry)
	case r.Err != nil:
		return nil, raw, fail(args, r)
	}
	return parse(r.Raw), raw, nil
}

// Exists 判断引导项是否存在（用输出里是否出现 GUID，而不是退出码）。
// 返回的错误表示读取失败，调用方不得把读取失败当成「不存在」。
func Exists(guid string) (bool, error) {
	_, raw, err := Enum(guid)
	if err != nil {
		return false, err
	}
	return strings.Contains(strings.ToLower(raw), strings.ToLower(guid)), nil
}

// parse 把 bcdedit 输出切成 键 -> 值。
// 规则：本地化标题行紧挨在分隔线之前，会被当作「上一行」丢弃；
// 其余行在第一个空白处切分，键必须是 ASCII（本地化的键名一律丢弃）。
func parse(raw string) map[string]string {
	out := map[string]string{}
	lastKey := ""
	haveLast := false
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			haveLast = false
			continue
		}
		if isRule(trimmed) {
			// 分隔线前一行是本地化标题（如 "Windows 启动管理器"），不是键值。
			if haveLast {
				delete(out, lastKey)
			}
			haveLast = false
			continue
		}
		idx := -1
		for i := 0; i < len(line); i++ {
			if line[i] == ' ' || line[i] == '\t' {
				idx = i
				break
			}
		}
		haveLast = false
		if idx <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:idx]))
		val := strings.TrimSpace(line[idx:])
		if key == "" || val == "" || !isASCIIKey(key) {
			continue
		}
		if _, dup := out[key]; !dup {
			out[key] = val
		}
		lastKey = key
		haveLast = true
	}
	return out
}

func isRule(s string) bool {
	if len(s) < 3 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] != '-' {
			return false
		}
	}
	return true
}

func isASCIIKey(s string) bool {
	for _, ch := range s {
		if ch <= 0x20 || ch > 0x7E {
			return false
		}
	}
	return true
}

// Set 设置某个引导项的键值。
func Set(entry, name, value string) error {
	args := []string{"/set", entry, name, value}
	if r := runner(args...); r.Err != nil || r.TimedOut || r.ExitCode != 0 {
		return fail(args, r)
	}
	return nil
}

// DeleteValue 删除某个引导项的键值；「本来就不存在」视为成功。
func DeleteValue(entry, name string) error {
	args := []string{"/deletevalue", entry, name}
	r := runner(args...)
	if r.Err == nil && !r.TimedOut && r.ExitCode == 0 {
		return nil
	}
	// 复核真实状态，不依赖本地化错误文案。
	_, ok, err := Value(entry, name)
	if err == nil && !ok {
		return nil
	}
	if err != nil {
		return fmt.Errorf("bcdedit /deletevalue %s %s 复核失败: %w", entry, name, err)
	}
	return fail(args, r)
}

// Create 创建引导项。
func Create(guid, description, application string) error {
	args := []string{"/create", guid, "/d", description, "/application", application}
	if r := runner(args...); r.Err != nil || r.TimedOut || r.ExitCode != 0 {
		return fail(args, r)
	}
	return nil
}

// Delete 删除引导项；「本来就不存在」视为成功。
func Delete(guid string) error {
	exists, err := Exists(guid)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	args := []string{"/delete", guid, "/f"}
	r := runner(args...)
	if r.Err == nil && !r.TimedOut && r.ExitCode == 0 {
		return nil
	}
	still, err2 := Exists(guid)
	if err2 != nil {
		return fmt.Errorf("bcdedit /delete %s 复核失败: %w", guid, err2)
	}
	if !still {
		return nil
	}
	return fail(args, r)
}

// Value 读取某个引导项的键值。
// 第三个返回值是「读取本身是否成功」——读取失败不能当成「值不存在」。
func Value(entry, name string) (string, bool, error) {
	m, _, err := Enum(entry)
	if err != nil {
		return "", false, err
	}
	v, ok := m[strings.ToLower(name)]
	return v, ok, nil
}
