package winapi

import (
	"os"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestShellExecuteInfoLayout(t *testing.T) {
	if got := unsafe.Sizeof(shellExecuteInfoW{}); got != 112 {
		t.Fatalf("SHELLEXECUTEINFOW 结构大小应为 112，实际 %d（amd64）", got)
	}
}

func TestSystemDirectory(t *testing.T) {
	dir, err := SystemDirectory()
	if err != nil {
		t.Fatalf("SystemDirectory 失败: %v", err)
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		t.Fatalf("SystemDirectory 返回的路径不存在: %s", dir)
	}
}

func TestSystemExecutable(t *testing.T) {
	p, err := SystemExecutable("bcdedit.exe")
	if err != nil {
		t.Fatalf("应能定位 bcdedit.exe: %v", err)
	}
	if st, err := os.Stat(p); err != nil || st.IsDir() {
		t.Fatalf("bcdedit.exe 路径无效: %s", p)
	}
	if _, err := SystemExecutable("definitely-not-exist-xyz.exe"); err == nil {
		t.Fatalf("不存在的系统程序应返回错误")
	}
}

func TestFirmware(t *testing.T) {
	fw, err := Firmware()
	if err != nil {
		t.Fatalf("固件类型读取失败: %v", err)
	}
	if fw != "UEFI" && fw != "BIOS" {
		t.Fatalf("固件类型取值异常: %q", fw)
	}
}

func TestLogicalDrives(t *testing.T) {
	mask, err := LogicalDrives()
	if err != nil {
		t.Fatalf("LogicalDrives 失败: %v", err)
	}
	if mask == 0 {
		t.Fatalf("至少应有一个盘符")
	}
	found := false
	for c := byte('A'); c <= 'Z'; c++ {
		if mask&(1<<(c-'A')) != 0 {
			found = true
			if !LetterInUse(c) {
				t.Fatalf("位图声明 %c: 已占用，但 LetterInUse 返回 false", c)
			}
			break
		}
	}
	if !found {
		t.Fatalf("未找到任何已占用盘符")
	}
}

func TestMutex(t *testing.T) {
	name := "Local\\VbsSwitch.Test." + time.Now().Format("150405.000000")
	m1, already, err := AcquireMutex(name)
	if err != nil || already {
		t.Fatalf("首次创建互斥体应成功且不重复: %v/%v", already, err)
	}
	defer m1.Close()
	m2, already2, err := AcquireMutex(name)
	if err != nil {
		t.Fatalf("打开已有互斥体失败: %v", err)
	}
	defer m2.Close()
	if !already2 {
		t.Fatalf("同名互斥体已存在时应报告重复实例")
	}
}

func TestDecodeOEMASCII(t *testing.T) {
	if got := DecodeOEM([]byte("identifier {current}\r\n")); got != "identifier {current}\r\n" {
		t.Fatalf("ASCII 解码不应改变内容: %q", got)
	}
}

func TestDecodeOEMLocalCodePage(t *testing.T) {
	if oemCP() != 936 {
		t.Skip("当前系统 OEM 代码页不是 936，跳过 GBK 用例")
	}
	gbk := []byte{0xD6, 0xD0, 0xCE, 0xC4, 0xB2, 0xE2, 0xCA, 0xD4}
	if got := DecodeOEM(gbk); got != "中文测试" {
		t.Fatalf("GBK 输出应按 OEM 代码页解码，实际 %q", got)
	}
}

func TestDecodeUTF8(t *testing.T) {
	in := "凭据保护"
	if got := DecodeUTF8([]byte(in)); got != in {
		t.Fatalf("UTF-8 中文应按 UTF-8 解码，实际 %q", got)
	}
	if got := DecodeUTF8([]byte("plain ascii")); got != "plain ascii" {
		t.Fatalf("ASCII 解码错误: %q", got)
	}
}

func TestDecodeOEMNeverPanics(t *testing.T) {
	for _, b := range [][]byte{{}, {0x00}, {0xFF, 0xFE, 0xFD}, {0x81, 0x40}, {0xE4, 0xB8, 0xAD}} {
		_ = DecodeOEM(b)
		_ = DecodeUTF8(b)
	}
}

func TestValidDriveLetter(t *testing.T) {
	for _, s := range []string{"C:", "x:", "Z:"} {
		if !ValidDriveLetter(s) {
			t.Fatalf("%q 应是合法盘符", s)
		}
	}
	for _, s := range []string{"", "C", "CC:", "1:", "C:\\", "C:\\dir"} {
		if ValidDriveLetter(s) {
			t.Fatalf("%q 不应是合法盘符", s)
		}
	}
}

func TestVolumeSerial(t *testing.T) {
	a, err := VolumeSerial("C:\\")
	if err != nil {
		t.Fatalf("读取 C: 序列号失败: %v", err)
	}
	b, err := VolumeSerial("C:\\")
	if err != nil {
		t.Fatalf("再次读取 C: 序列号失败: %v", err)
	}
	if a != b {
		t.Fatalf("同一卷的序列号不一致: %d != %d", a, b)
	}
}

func TestVolumeFileSystem(t *testing.T) {
	fs, err := VolumeFileSystem("C:\\")
	if err != nil {
		t.Fatalf("读取 C: 文件系统失败: %v", err)
	}
	if fs == "" {
		t.Fatalf("文件系统名不应为空")
	}
	if IsEFISystemPartition("C:") {
		t.Fatalf("C: 不应被识别为 EFI 系统分区")
	}
}

func TestConsoleToggleIdempotent(t *testing.T) {
	EnableConsole()
	EnableConsole()
	RestoreConsole()
	RestoreConsole()
}

func TestRealConsoleDetection(t *testing.T) {
	f, err := os.OpenFile("CONOUT$", os.O_RDWR, 0)
	if err != nil {
		t.Skip("当前环境没有可用的控制台")
	}
	defer f.Close()
	h := syscall.Handle(f.Fd())
	if !isConsole(h) {
		t.Fatalf("CONOUT$ 句柄应被识别为控制台")
	}
	var before uint32
	if r, _, _ := procGetConsoleOutputCP.Call(); r != 0 {
		before = uint32(r)
	}
	if !enableConsole(h, h) {
		t.Fatalf("真实控制台应能启用 VT")
	}
	defer RestoreConsole()
	if r, _, _ := procGetConsoleOutputCP.Call(); uint32(r) != cpUTF8 {
		t.Fatalf("启用后控制台代码页应为 UTF-8，实际 %d", r)
	}
	RestoreConsole()
	if before != 0 {
		if r, _, _ := procGetConsoleOutputCP.Call(); uint32(r) != before {
			t.Fatalf("恢复后控制台代码页应为 %d，实际 %d", before, r)
		}
	}
}
