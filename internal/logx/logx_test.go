package logx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoggerWritesBOMAndDetail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "logs", "test.log")
	l, err := New(path)
	if err != nil {
		t.Fatalf("创建日志失败: %v", err)
	}
	l.Quiet = true
	l.Info("hello %s", "world")
	l.Detail("raw command output")
	l.Close()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) < 3 || b[0] != 0xEF || b[1] != 0xBB || b[2] != 0xBF {
		t.Fatalf("日志应带 UTF-8 BOM")
	}
	text := string(b)
	if !strings.Contains(text, "hello world") || !strings.Contains(text, "raw command output") {
		t.Fatalf("日志内容缺失: %q", text)
	}
	// Close 可重复调用；关闭后写入不应 panic
	l.Close()
	l.Info("after close")
}

func TestLoggerAppend(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.log")
	l1, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	l1.Quiet = true
	l1.Info("first")
	l1.Close()
	l2, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	l2.Quiet = true
	l2.Info("second")
	l2.Close()
	b, _ := os.ReadFile(path)
	if strings.Count(string(b), "\uFEFF") != 1 {
		t.Fatalf("追加打开已有日志时不应重复写 BOM")
	}
	if !strings.Contains(string(b), "first") || !strings.Contains(string(b), "second") {
		t.Fatalf("追加内容缺失")
	}
}
