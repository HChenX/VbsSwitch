package logx

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Logger 双通道日志：控制台只显示摘要，文件记录全部。
type Logger struct {
	mu      sync.Mutex
	file    *os.File
	console io.Writer
	Quiet   bool
}

// New 创建日志文件（UTF-8 BOM，记事本可直接打开中文）。
func New(path string) (*Logger, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err == nil && st.Size() == 0 {
		_, _ = f.Write([]byte{0xEF, 0xBB, 0xBF})
	}
	return &Logger{file: f, console: os.Stdout}, nil
}

// Close 关闭文件（可重复调用）。
func (l *Logger) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
}

func (l *Logger) raw(level, msg string, toConsole bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	line := time.Now().Format("15:04:05.000") + " [" + level + "] " + msg + "\n"
	if l.file != nil {
		_, _ = l.file.WriteString(line)
	}
	if toConsole && !l.Quiet && l.console != nil {
		_, _ = io.WriteString(l.console, line)
	}
}

// Info 普通信息。
func (l *Logger) Info(format string, a ...any) { l.raw("INFO ", fmt.Sprintf(format, a...), true) }

// OK 成功。
func (l *Logger) OK(format string, a ...any) { l.raw("OK   ", fmt.Sprintf(format, a...), true) }

// Warn 警告。
func (l *Logger) Warn(format string, a ...any) { l.raw("WARN ", fmt.Sprintf(format, a...), true) }

// Error 错误。
func (l *Logger) Error(format string, a ...any) { l.raw("ERROR", fmt.Sprintf(format, a...), true) }

// Detail 只写文件（命令原文、计划细节）。
func (l *Logger) Detail(format string, a ...any) { l.raw("TRACE", fmt.Sprintf(format, a...), false) }

// Section 打印分隔标题。
func (l *Logger) Section(title string) {
	l.raw("-----", "== "+title+" ==", true)
}
