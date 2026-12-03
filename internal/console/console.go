package console

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

// ANSI 颜色。控制台未开启 VT 时会显示成乱码，因此 main 在重定向或开启失败时关闭。
var ColorEnabled = true

const (
	reset  = "\x1b[0m"
	bold   = "\x1b[1m"
	dim    = "\x1b[2m"
	red    = "\x1b[31m"
	green  = "\x1b[32m"
	yellow = "\x1b[33m"
	white  = "\x1b[97m"
)

func c(code, s string) string {
	if !ColorEnabled {
		return s
	}
	return code + s + reset
}

// C 是给外部用的着色工具。
func C(kind, s string) string {
	switch kind {
	case "ok":
		return c(green, s)
	case "warn":
		return c(yellow, s)
	case "err":
		return c(red, s)
	case "dim":
		return c(dim, s)
	case "head":
		return c(bold+white, s)
	}
	return s
}

// Line 输出一行。
func Line(format string, a ...any) {
	fmt.Fprintf(os.Stdout, format+"\n", a...)
}

// Blank 空行。
func Blank() { fmt.Fprintln(os.Stdout) }

// Rule 打印分隔线。
func Rule(width int) {
	if width <= 0 {
		width = 74
	}
	fmt.Fprintln(os.Stdout, c(dim, strings.Repeat("-", width)))
}

var reader = bufio.NewReader(os.Stdin)

// Ask 读一行输入并去掉首尾空白（EOF 与空行都返回空串，适合 y/n 这类场景）。
func Ask(prompt string) string {
	s, _ := AskLine(prompt)
	return strings.TrimSpace(s)
}

// AskLine 读一行输入，第二个返回值表示是否已到 EOF（stdin 关闭）。
// 必须和「用户按了空回车」区分开：前者要退出，后者应重新提示。
func AskLine(prompt string) (string, bool) {
	fmt.Fprint(os.Stdout, prompt)
	s, err := reader.ReadString('\n')
	if err != nil {
		return strings.TrimSpace(s), true
	}
	return strings.TrimSpace(s), false
}

// Pause 等待回车。
func Pause(prompt string) {
	if prompt == "" {
		prompt = "按回车继续……"
	}
	fmt.Fprint(os.Stdout, c(dim, prompt))
	_, _ = reader.ReadString('\n')
}

// Confirm 询问 y/n，默认按 no 处理。
func Confirm(prompt string) bool {
	s := strings.ToLower(Ask(prompt + " [y/N]: "))
	return s == "y" || s == "yes"
}
