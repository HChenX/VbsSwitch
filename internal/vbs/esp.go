package vbs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"vbsswitch/internal/winapi"
)

// findFreeDrive 找一个未占用的盘符（先试 X/Y/Z/W/V/U，再试 T..N）。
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
// onMounted 在 mountvol 成功之后、EFI 目录校验之前调用，用于立即登记盘符并落盘执行记录。
// 失败时若卷可能仍挂载/登记，返回非空盘符；已确认卸载或从未挂载时返回空串。
func MountESP(onMounted func(string), logf func(string, ...any)) (string, error) {
	d, err := findFreeDrive()
	if err != nil {
		return "", err
	}
	exe, err := winapi.SystemExecutable("mountvol.exe")
	if err != nil {
		return "", err
	}
	r := winapi.Run(exe, d, "/s")
	if r.ExitCode != 0 {
		return "", fmt.Errorf("mountvol %s /s 失败: %s", d, strings.TrimSpace(r.Stderr+r.Stdout))
	}
	if onMounted != nil {
		onMounted(d)
	}
	if st, statErr := os.Stat(d + BS + "EFI"); statErr != nil || !st.IsDir() {
		if unmountErr := unmountESP(d); unmountErr != nil {
			return d, fmt.Errorf("挂载 %s 成功但找不到 EFI 目录（%v），且卸载失败: %v", d, statErr, unmountErr)
		}
		return "", fmt.Errorf("挂载 %s 成功但找不到 EFI 目录: %v", d, statErr)
	}
	if !winapi.IsEFISystemPartition(d) {
		if unmountErr := unmountESP(d); unmountErr != nil {
			return d, fmt.Errorf("挂载 %s 后校验发现不是 FAT/FAT32 的 EFI 系统分区，且卸载失败: %v", d, unmountErr)
		}
		return "", fmt.Errorf("挂载 %s 后校验发现不是 FAT/FAT32 的 EFI 系统分区", d)
	}
	if logf != nil {
		logf("已挂载 EFI 系统分区到 %s", d)
	}
	return d, nil
}

// unmountESP 卸载盘符。
func unmountESP(d string) error {
	exe, err := winapi.SystemExecutable("mountvol.exe")
	if err != nil {
		return err
	}
	r := winapi.Run(exe, d, "/d")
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
