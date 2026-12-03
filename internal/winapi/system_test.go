package winapi

import (
	"os"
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

func TestDecodeOEMNeverPanics(t *testing.T) {
	for _, b := range [][]byte{{}, {0x00}, {0xFF, 0xFE, 0xFD}, {0x81, 0x40}, {0xE4, 0xB8, 0xAD}} {
		_ = DecodeOEM(b)
	}
}
