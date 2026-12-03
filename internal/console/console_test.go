package console

import (
	"strings"
	"testing"
)

func TestColorToggle(t *testing.T) {
	old := ColorEnabled
	defer func() { ColorEnabled = old }()
	ColorEnabled = false
	if got := C("ok", "x"); got != "x" {
		t.Fatalf("关闭颜色后不应包含转义序列: %q", got)
	}
	ColorEnabled = true
	if got := C("err", "x"); !strings.Contains(got, "\x1b[31m") {
		t.Fatalf("开启颜色后应包含 ANSI 序列: %q", got)
	}
	if got := C("unknown", "x"); got != "x" {
		t.Fatalf("未知类型应原样返回")
	}
}

func TestRuleWidth(t *testing.T) {
	old := ColorEnabled
	defer func() { ColorEnabled = old }()
	ColorEnabled = false
	// 仅验证不 panic 且宽度参数被接受
	Rule(0)
	Rule(10)
}
