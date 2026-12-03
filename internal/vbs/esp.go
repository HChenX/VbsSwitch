package vbs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"vbsswitch/internal/winapi"
)

// findFreeDrive 找一个未占用的盘符（从 X 往回找，避开常见数据盘）。
func findFreeDrive() (string, error) {
	for _, letters := range []string{"XYZWVU", "TSRQPON"} {
		for _, c := range letters {
			if !winapi.LetterInUse(byte(c)) {
				return string(c) + ":", nil
			}
		}
	}
	return "", fmt.Errorf("找不到空闲盘符")
}

// MountESP 用 mountvol 把 EFI 系统分区挂到空闲盘符，返回盘符（如 "X:"）。
func MountESP(logf func(string, ...any)) (string, error) {
	d, err := findFreeDrive()
	if err != nil {
		return "", err
	}
	r := winapi.Run("mountvol.exe", d, "/s")
	if r.ExitCode != 0 {
		return "", fmt.Errorf("mountvol %s /s 失败: %s", d, strings.TrimSpace(r.Stderr+r.Stdout))
	}
	if _, statErr := os.Stat(d + BS + "EFI"); statErr != nil {
		_ = unmountESP(d)
		return "", fmt.Errorf("挂载 %s 成功但找不到 EFI 目录: %v", d, statErr)
	}
	if logf != nil {
		logf("已挂载 EFI 系统分区到 %s", d)
	}
	return d, nil
}

// unmountESP 卸载盘符。
func unmountESP(d string) error {
	r := winapi.Run("mountvol.exe", d, "/d")
	if r.ExitCode != 0 {
		return fmt.Errorf("mountvol %s /d 失败: %s", d, strings.TrimSpace(r.Stderr+r.Stdout))
	}
	return nil
}

// espJoin 把 ESP 相对路径（如 \EFI\Microsoft\Boot\SecConfig.efi）拼成绝对路径。
func espJoin(letter, rel string) string {
	return letter + rel
}

// ensureDir 确保目标目录存在。
func ensureDir(p string) error {
	return os.MkdirAll(filepath.Dir(p), 0o755)
}
