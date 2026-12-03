package winapi

import (
	"bytes"
	"os/exec"
	"time"
)

// Result 是一次子进程调用的结果，输出已由调用方选择的解码器转成字符串。
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
	Err      error
	TimedOut bool
}

// DefaultTimeout 是外部命令的默认超时。bcdedit / mountvol 在卷忙或存储被占用时可能长期不返回，
// 没有超时会让整个程序无输出地挂死。
const DefaultTimeout = 30 * time.Second

// Run 执行外部命令并等待结束（带默认超时），输出按控制台 OEM 代码页解码。
// 适用于 bcdedit、mountvol 等控制台程序。
func Run(name string, args ...string) Result {
	return RunTimeout(DefaultTimeout, name, args...)
}

// RunTimeout 执行外部命令；timeout<=0 表示不设超时。输出按控制台 OEM 代码页解码。
func RunTimeout(timeout time.Duration, name string, args ...string) Result {
	return runWithDecoder(timeout, DecodeOEM, name, args...)
}

// RunUTF8Timeout 执行输出为 UTF-8 的外部命令（pwsh / Windows PowerShell 的托管输出）。
// 失败时回退到 OEM 解码，避免非 ASCII 错误文本变成乱码。
func RunUTF8Timeout(timeout time.Duration, name string, args ...string) Result {
	return runWithDecoder(timeout, DecodeUTF8, name, args...)
}

func runWithDecoder(timeout time.Duration, decode func([]byte) string, name string, args ...string) Result {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = hideWindow()

	// 用 cmd.Stdout/Stderr 而不是自己拿管道：
	// os/exec 会在 Wait 期间等内部拷贝 goroutine 结束，避免「Wait 后管道被关，尾部输出丢失」。
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	// 若子进程遗留孙进程占住管道，最多再等 5 秒，不会永久阻塞。
	cmd.WaitDelay = 5 * time.Second

	if err := cmd.Start(); err != nil {
		return Result{Err: err, ExitCode: -1}
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	timedOut := false
	var waitErr error
	if timeout > 0 {
		select {
		case waitErr = <-done:
		case <-time.After(timeout):
			timedOut = true
			_ = cmd.Process.Kill()
			waitErr = <-done
		}
	} else {
		waitErr = <-done
	}

	res := Result{
		Stdout:   decode(outBuf.Bytes()),
		Stderr:   decode(errBuf.Bytes()),
		TimedOut: timedOut,
		Err:      waitErr,
	}
	switch {
	case timedOut:
		res.ExitCode = -2
	case waitErr == nil:
		res.ExitCode = 0
	default:
		if ee, ok := waitErr.(*exec.ExitError); ok {
			res.ExitCode = ee.ExitCode()
		} else {
			res.ExitCode = -1
		}
	}
	return res
}
