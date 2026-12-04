package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"vbsswitch/internal/console"
	"vbsswitch/internal/logx"
	"vbsswitch/internal/state"
	"vbsswitch/internal/vbs"
	"vbsswitch/internal/winapi"
)

const appVer = "1.1.3"

// 退出码。
const (
	exitOK          = 0
	exitFailure     = 1
	exitUsage       = 2
	exitPrivilege   = 3
	exitBusy        = 4
	exitInterrupted = 130
)

type options struct {
	check       bool
	jsonOut     bool
	dryRun      bool
	deep        bool
	yes         bool
	restore     bool
	restoreFrom string
	logPath     string
	elevated    bool
	pauseOnExit bool
	diag        bool
}

type env struct {
	dir     string
	log     *logx.Logger
	opts    options
	cached  *state.State
	lastErr error
	priv    winapi.PrivilegeInfo

	recMu     sync.Mutex
	activeRec *state.RunRecord
	activeEx  *vbs.Env
}

func main() { os.Exit(run()) }

func run() (code int) {
	// 控制台代码页必须在任何中文输出（含 -h / 参数错误）前切到 UTF-8；退出时恢复。
	console.ColorEnabled = winapi.EnableConsole()
	defer winapi.RestoreConsole()

	opts := &options{}
	// 双击/快捷方式启动时控制台只属于本进程，退出后窗口会立即消失。
	// 从 cmd/PowerShell/Windows Terminal 启动时控制台里还有 shell，不需要暂停。
	ownsConsole := winapi.OwnsConsole()
	suppressExitPause := false
	defer func() {
		if suppressExitPause {
			return
		}
		if shouldPauseOnExit(code, len(os.Args) > 1, ownsConsole, opts.elevated, opts.pauseOnExit, opts.jsonOut) {
			pauseAtExit(code)
		}
	}()

	fs, showVer := newFlagSet(opts)
	basicStop := installBasicInterrupt()
	if err := fs.Parse(os.Args[1:]); err != nil {
		basicStop()
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() > 0 {
		basicStop()
		fmt.Fprintf(os.Stderr, "不支持的位置参数: %s\n", strings.Join(fs.Args(), " "))
		fs.Usage()
		return exitUsage
	}
	if err := validateOptions(opts); err != nil {
		basicStop()
		fmt.Fprintln(os.Stderr, err)
		return exitUsage
	}
	if *showVer {
		basicStop()
		fmt.Println("VbsSwitch " + appVer)
		return exitOK
	}
	if opts.diag {
		code := runDiag()
		basicStop()
		return code
	}
	base, err := exeDir()
	if err != nil {
		basicStop()
		fmt.Fprintln(os.Stderr, "无法确定程序目录:", err)
		return exitFailure
	}

	priv := winapi.CurrentPrivilege()
	if !priv.Sufficient() {
		switch {
		case priv.IntegrityLevel == winapi.IntegrityLow:
			exe, _ := os.Executable()
			parentHigh := false
			if ppid, _ := winapi.ParentProcess(); ppid != 0 {
				if ppriv, err := winapi.ProcessPrivilegeInfo(ppid); err == nil && ppriv.Sufficient() {
					parentHigh = true
				}
			}
			if parentHigh {
				basicStop()
				if opts.check && opts.jsonOut {
					emitJSONError("需要以完整提升的管理员令牌运行", priv, "")
				}
				fmt.Fprintln(os.Stderr, lowIntegrityAdvice(exe))
				return exitPrivilege
			}
			// 父进程也是低完整性：通常是沙箱/受限终端；继续尝试并在失败时给出提示。
			fmt.Fprintf(os.Stderr, "警告：当前令牌完整性为 Low（%s），可能无法访问启动配置；将继续尝试。\n", priv)
			fmt.Fprintln(os.Stderr, "若采集失败，请从资源管理器右键「以管理员身份运行」，或使用普通管理员控制台。")
		case opts.elevated:
			basicStop()
			if opts.check && opts.jsonOut {
				emitJSONError("已请求提权，但令牌仍不满足要求", priv, "")
			}
			fmt.Fprintf(os.Stderr, "已请求提权，但令牌仍不满足要求（%s）。\n", priv)
			fmt.Fprintln(os.Stderr, "请从资源管理器右键「以管理员身份运行」，或使用普通管理员控制台。")
			return exitPrivilege
		case opts.check && opts.jsonOut:
			basicStop()
			emitJSONError("需要管理员权限才能读取启动配置", priv, "")
			fmt.Fprintf(os.Stderr, "需要管理员权限才能读取启动配置（%s）\n", priv)
			return exitPrivilege
		default:
			self, exErr := os.Executable()
			if exErr != nil {
				self = os.Args[0]
			}
			fmt.Printf("需要管理员权限（%s），正在请求提升……\n", priv)
			args := append(append([]string{}, absolutizeArgs(os.Args[1:])...), "--elevated")
			// 子进程使用独立控制台；由父进程决定是否让它暂停。
			if ownsConsole {
				args = append(args, "--pause-on-exit")
			}
			childCode, exErr := winapi.RunElevatedAndWait(self, args)
			basicStop()
			if exErr != nil {
				fmt.Fprintln(os.Stderr, "提权失败:", exErr)
				fmt.Fprintln(os.Stderr, "请从资源管理器右键「以管理员身份运行」，或使用普通管理员控制台。")
				return exitPrivilege
			}
			// 子进程已完成提示（或父进程本身没有可关闭的控制台），父进程不再重复暂停。
			suppressExitPause = true
			if childCode == exitPrivilege {
				fmt.Fprintln(os.Stderr, "提权后的进程仍不满足权限要求；请从资源管理器右键「以管理员身份运行」。")
			}
			return childCode
		}
	}

	// 只读模式不需要执行互斥体；会修改系统的模式才占用单实例锁。
	mutating := !(opts.check || opts.dryRun)
	if mutating {
		mtx, code := acquireInstanceMutex()
		if code != exitOK {
			basicStop()
			if code == exitBusy {
				// 已经用消息框明确提示过，不再追加“按回车退出”。
				suppressExitPause = true
			}
			return code
		}
		defer mtx.Close()
	}

	if opts.logPath == "" {
		p, err := newLogPath(base)
		if err != nil {
			basicStop()
			fmt.Fprintln(os.Stderr, "无法生成日志文件路径:", err)
			return exitFailure
		}
		opts.logPath = p
	}
	if abs, err := filepath.Abs(opts.logPath); err == nil {
		opts.logPath = abs
	}
	if opts.restoreFrom != "" {
		if abs, err := filepath.Abs(opts.restoreFrom); err == nil {
			opts.restoreFrom = abs
		}
	}
	lg, err := logx.New(opts.logPath)
	if err != nil {
		basicStop()
		fmt.Fprintln(os.Stderr, "无法创建日志文件:", err)
		return exitFailure
	}
	defer lg.Close()
	if opts.jsonOut {
		lg.Quiet = true
	}

	e := &env{dir: base, log: lg, opts: *opts, priv: priv}
	lg.Section("VbsSwitch " + appVer)
	lg.Info("权限: %s", priv)
	lg.Info("日志文件: %s", opts.logPath)
	lg.Info("工作目录: %s", base)

	basicStop()
	stopInterrupt := e.startInterrupt()
	defer stopInterrupt()

	for _, d := range []string{base, filepath.Join(base, "snapshots"), filepath.Join(base, "backup")} {
		if n := state.CleanupTempFiles(d); n > 0 {
			lg.Warn("清理临时文件 %d 个: %s", n, d)
		}
	}

	if mutating {
		if code := e.cleanupLeftoverESP(); code != exitOK {
			return code
		}
	} else {
		e.warnLeftoverESP()
	}

	switch {
	case opts.check:
		return e.runCheck()
	case opts.dryRun:
		return e.runDryRun()
	case opts.restoreFrom != "" || opts.restore:
		return e.doRestore()
	case opts.yes:
		return e.doDisable()
	default:
		return e.menu()
	}
}

func newFlagSet(opts *options) (*flag.FlagSet, *bool) {
	fs := flag.NewFlagSet("VbsSwitch", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.BoolVar(&opts.check, "check", false, "只检查并打印当前状态")
	fs.BoolVar(&opts.jsonOut, "json", false, "与 --check 一起使用，输出 JSON")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "只打印计划，不执行任何改动")
	fs.BoolVar(&opts.deep, "deep", false, "强制启用 SecConfig 深度阶段")
	fs.BoolVar(&opts.yes, "yes", false, "不询问确认；无其它动作参数时直接执行关闭")
	fs.BoolVar(&opts.restore, "restore", false, "按快照还原（配合 --yes 可全自动）")
	fs.StringVar(&opts.restoreFrom, "restore-from", "", "指定快照文件进行还原")
	fs.StringVar(&opts.logPath, "log", "", "指定日志文件路径")
	fs.BoolVar(&opts.elevated, "elevated", false, "内部使用：表示已经尝试过提权")
	fs.BoolVar(&opts.pauseOnExit, "pause-on-exit", false, "内部使用：退出前等待用户确认")
	fs.BoolVar(&opts.diag, "diag", false, "输出令牌与权限诊断信息后退出")
	showVer := fs.Bool("version", false, "打印版本后退出")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "用法: VbsSwitch [参数]")
		fmt.Fprintln(fs.Output(), "不带参数时进入交互菜单。可用参数：")
		fs.PrintDefaults()
	}
	return fs, showVer
}

// validateOptions 校验参数组合，避免互斥/无意义的组合被静默接受。
func validateOptions(o *options) error {
	if o.jsonOut && !o.check {
		return errors.New("--json 只能与 --check 一起使用")
	}
	if o.check {
		switch {
		case o.dryRun, o.restore, o.restoreFrom != "":
			return errors.New("--check 不能与 --dry-run、--restore 或 --restore-from 组合")
		case o.deep:
			return errors.New("--deep 只能用于关闭动作，不能与 --check 组合")
		case o.yes:
			return errors.New("--yes 不能与 --check 组合")
		}
	}
	if o.restore && o.restoreFrom != "" {
		return errors.New("--restore 与 --restore-from 只能选一个")
	}
	if o.deep && (o.restore || o.restoreFrom != "") {
		return errors.New("--deep 只能用于关闭动作，不能与还原组合")
	}
	return nil
}

// shouldPauseOnExit 判断退出前是否必须等待用户确认。
// ownsConsole 为 true 表示窗口由本进程独占，退出后就会消失；从 cmd/PowerShell
// 启动时窗口属于 shell，不需要暂停。带参数或非 0 退出码时必须保留窗口。
func shouldPauseOnExit(code int, hasArgs, ownsConsole, elevated, pauseOnExit, jsonOut bool) bool {
	if jsonOut {
		// JSON 输出必须保持纯文本，退出暂停提示会污染 stdout；
		// 该判断必须早于 --pause-on-exit，提权父进程也可能附加这个参数。
		return false
	}
	if pauseOnExit {
		return true
	}
	if elevated {
		// 提权子进程由父进程通过 --pause-on-exit 明确控制，避免命令行自动化被阻塞。
		return false
	}
	if !ownsConsole {
		return false
	}
	return hasArgs || code != exitOK
}

// pauseAtExit 在独占控制台时等待回车。stdin 不是交互式控制台（管道、重定向、
// 无桌面会话）时不阻塞，避免命令行自动化被看不见的模态框卡住。
func pauseAtExit(code int) {
	st, err := os.Stdin.Stat()
	if err != nil || st.Mode()&os.ModeCharDevice == 0 {
		return
	}
	prompt := "按回车键退出……"
	if code != exitOK {
		prompt = fmt.Sprintf("执行结束（退出码 %d），按回车键退出……", code)
	}
	console.Pause(prompt)
}

// showInstanceBusy 用控制台 + 消息框双重提示，避免双击启动的第二实例一闪而退。
func showInstanceBusy(text string) {
	fmt.Fprintln(os.Stderr, text)
	winapi.MessageBox("VbsSwitch 已在运行",
		text+"\n\n请切换到已打开的 VbsSwitch 窗口完成当前操作；\n如果找不到窗口，它可能正在执行系统修改，请等待其结束后再试。",
		winapi.MBOK|winapi.MBIconWarning|winapi.MBSetForeground|winapi.MBTopMost)
}

// acquireInstanceMutex 获取单实例互斥体。返回退出码；exitOK 表示已持有。
func acquireInstanceMutex() (*winapi.Mutex, int) {
	mtx, already, err := winapi.AcquireMutex(`Global\VbsSwitch.Run`)
	if errors.Is(err, winapi.ErrMutexAccessDenied) {
		showInstanceBusy("已有另一个用户会话在运行 VbsSwitch。")
		return nil, exitBusy
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "无法创建全局互斥体（%v），退回当前会话互斥体。\n", err)
		mtx, already, err = winapi.AcquireMutex(`Local\VbsSwitch.Run`)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "创建单实例互斥体失败:", err)
		return nil, exitFailure
	}
	if already {
		mtx.Close()
		showInstanceBusy("已有另一个 VbsSwitch 实例在运行。")
		return nil, exitBusy
	}
	return mtx, exitOK
}

// installBasicInterrupt 在日志/执行环境就绪前提供 Ctrl+C 的 130 退出与代码页恢复。
func installBasicInterrupt() func() {
	ch := make(chan os.Signal, 1)
	stop := make(chan struct{})
	done := make(chan struct{})
	signal.Notify(ch, os.Interrupt)
	go func() {
		defer close(done)
		select {
		case <-ch:
			winapi.RestoreConsole()
			fmt.Fprintln(os.Stderr, "已中断。")
			os.Exit(exitInterrupted)
		case <-stop:
			signal.Stop(ch)
		}
	}()
	return func() {
		close(stop)
		<-done
	}
}

// startInterrupt 安装统一中断处理：卸载 ESP、落盘执行记录、恢复控制台后以 130 退出。
func (e *env) startInterrupt() func() {
	ch := make(chan os.Signal, 1)
	stop := make(chan struct{})
	done := make(chan struct{})
	signal.Notify(ch, os.Interrupt)
	go func() {
		defer close(done)
		select {
		case <-ch:
			e.handleInterrupt()
		case <-stop:
			signal.Stop(ch)
		}
	}()
	return func() {
		close(stop)
		<-done
	}
}

func (e *env) handleInterrupt() {
	if e.log != nil {
		e.log.Warn("收到中断信号，正在停止并保存状态")
	}
	e.recMu.Lock()
	rec := e.activeRec
	ex := e.activeEx
	e.recMu.Unlock()
	if ex != nil {
		ex.ReleaseESP()
		e.persistExecution(rec, ex)
	}
	winapi.RestoreConsole()
	if e.log != nil {
		e.log.Close()
	}
	os.Exit(exitInterrupted)
}

func (e *env) setActive(rec *state.RunRecord, ex *vbs.Env) {
	e.recMu.Lock()
	e.activeRec = rec
	e.activeEx = ex
	e.recMu.Unlock()
}

func (e *env) clearActive() { e.setActive(nil, nil) }

func exeDir() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Dir(exe), nil
}

// newLogPath 以 O_EXCL 创建并占用唯一日志文件，再把路径交给 logx.New。
// 先占位再打开可以避免两个并发实例同时选中同一路径后交错写入。
func newLogPath(base string) (string, error) {
	dir := filepath.Join(base, "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	stem := filepath.Join(dir, "vbs-"+time.Now().Format("20060102-150405"))
	for i := 1; i <= 1000; i++ {
		p := stem + ".log"
		if i > 1 {
			p = fmt.Sprintf("%s-%d.log", stem, i)
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_ = f.Close()
			return p, nil
		}
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if st, statErr := os.Stat(p); statErr == nil && st.IsDir() {
			continue
		}
		return "", err
	}
	return "", fmt.Errorf("无法分配唯一日志文件名")
}

// absolutizeArgs 在提权前把相对路径参数转成绝对路径，避免子进程工作目录不同导致解析差异。
func absolutizeArgs(args []string) []string {
	out := make([]string, len(args))
	copy(out, args)
	names := []string{"--log", "-log", "--restore-from", "-restore-from"}
	for i := 0; i < len(out); i++ {
		a := out[i]
		for _, name := range names {
			if a == name && i+1 < len(out) && out[i+1] != "" {
				if abs, err := filepath.Abs(out[i+1]); err == nil {
					out[i+1] = abs
				}
				i++
				break
			}
			if strings.HasPrefix(a, name+"=") {
				v := strings.TrimPrefix(a, name+"=")
				if v == "" {
					break
				}
				if abs, err := filepath.Abs(v); err == nil {
					out[i] = name + "=" + abs
				}
				break
			}
		}
	}
	return out
}

func (e *env) collect() *state.State {
	s, err := state.Collect(e.log)
	if err != nil {
		e.lastErr = err
		e.log.Error("采集系统状态失败: %v", err)
		e.cached = nil
		return nil
	}
	e.lastErr = nil
	e.cached = s
	return s
}

// warnLeftoverESP 在只读模式下提示上次残留的 ESP 挂载，不做任何改动。
func (e *env) warnLeftoverESP() {
	rec, err := state.LoadRecord(e.dir)
	if err != nil {
		e.log.Error("%v", err)
		return
	}
	if rec == nil || rec.ESPLetter == "" {
		return
	}
	if !winapi.ValidDriveLetter(rec.ESPLetter) {
		e.log.Warn("执行记录中的 ESP 盘符非法: %q（只读模式不处理）", rec.ESPLetter)
		return
	}
	e.log.Warn("检测到上次残留的 ESP 挂载 %s（只读模式不处理）", rec.ESPLetter)
}

// cleanupLeftoverESP 处理上一次执行被打断后残留的 ESP 挂载。
func (e *env) cleanupLeftoverESP() int {
	rec, err := state.LoadRecord(e.dir)
	if err != nil {
		e.log.Error("%v", err)
		console.Line("  %s", console.C("err", "执行记录不可读，已中止。请检查或移除 runrecord.json 后重试。"))
		return exitUsage
	}
	if rec == nil {
		return exitOK
	}
	if rec.InProgress {
		e.log.Warn("检测到上次执行未正常结束，本轮会按当前状态重新计算计划")
	}
	if rec.ESPLetter == "" {
		return exitOK
	}
	if !winapi.ValidDriveLetter(rec.ESPLetter) {
		e.log.Warn("执行记录中的 ESP 盘符非法（%q），已清除该字段", rec.ESPLetter)
		rec.ESPLetter = ""
		rec.ESPVolumeSerial = 0
		if err := state.SaveRecord(e.dir, rec); err != nil {
			e.log.Warn("写执行记录失败: %v", err)
		}
		return exitOK
	}
	if rec.ESPVolumeSerial != 0 {
		serial, serialErr := winapi.VolumeSerial(rec.ESPLetter + "\\")
		if serialErr != nil {
			if !winapi.IsEFISystemPartition(rec.ESPLetter) {
				e.log.Warn("记录盘符 %s 已不可用或不是 EFI 系统分区（%v），清理记录", rec.ESPLetter, serialErr)
				rec.ESPLetter = ""
				rec.ESPVolumeSerial = 0
				if err := state.SaveRecord(e.dir, rec); err != nil {
					e.log.Warn("写执行记录失败: %v", err)
				}
				return exitOK
			}
			e.log.Error("读取记录盘符 %s 的卷序列号失败: %v", rec.ESPLetter, serialErr)
			console.Line("  %s", console.C("err", "无法确认上次残留的 ESP 卷身份，请重启后再运行本工具。"))
			return exitFailure
		}
		if serial != rec.ESPVolumeSerial {
			e.log.Warn("记录中的盘符 %s 已属于其它卷（序列号 %d != %d），跳过卸载并清理记录",
				rec.ESPLetter, serial, rec.ESPVolumeSerial)
			rec.ESPLetter = ""
			rec.ESPVolumeSerial = 0
			if err := state.SaveRecord(e.dir, rec); err != nil {
				e.log.Warn("写执行记录失败: %v", err)
			}
			return exitOK
		}
	}
	if !winapi.IsEFISystemPartition(rec.ESPLetter) {
		e.log.Warn("记录中的盘符 %s 已不再是 EFI 系统分区（可能已被其它卷占用），跳过卸载并清理记录", rec.ESPLetter)
		rec.ESPLetter = ""
		rec.ESPVolumeSerial = 0
		if err := state.SaveRecord(e.dir, rec); err != nil {
			e.log.Warn("写执行记录失败: %v", err)
		}
		return exitOK
	}
	e.log.Warn("检测到上次残留的 ESP 挂载 %s，正在卸载", rec.ESPLetter)
	exe, err := winapi.SystemExecutable("mountvol.exe")
	if err != nil {
		e.log.Error("%v", err)
		return exitFailure
	}
	r := winapi.Run(exe, rec.ESPLetter, "/d")
	if r.ExitCode != 0 {
		// 可能已经卸载（例如重启过）：盘符上不再有 EFI 目录时视为已清理。
		if !winapi.IsEFISystemPartition(rec.ESPLetter) {
			e.log.Info("盘符 %s 已不再挂载，清理执行记录", rec.ESPLetter)
		} else {
			e.log.Error("卸载 %s 失败: %s", rec.ESPLetter, strings.TrimSpace(r.Stderr+r.Stdout))
			console.Line("  %s", console.C("err", "上次残留的 ESP 挂载无法卸载，请重启后再运行本工具。"))
			return exitFailure
		}
	} else {
		e.log.Info("已卸载残留的 EFI 系统分区 %s", rec.ESPLetter)
	}
	rec.ESPLetter = ""
	rec.ESPVolumeSerial = 0
	if err := state.SaveRecord(e.dir, rec); err != nil {
		e.log.Warn("写执行记录失败: %v", err)
	}
	return exitOK
}

// persistExecution 把执行进度（尤其 ESP 状态）落盘，供中断恢复与还原使用。
func (e *env) persistExecution(rec *state.RunRecord, ex *vbs.Env) {
	if rec == nil {
		return
	}
	e.recMu.Lock()
	cp := *rec
	e.recMu.Unlock()
	cp.InProgress = true
	if ex != nil {
		cp.ESPFileCreated = ex.ESPCreated()
		cp.ESPBackup = ex.ESPBackupPath()
		cp.ESPLetter = ex.ESPLetter()
		cp.ESPVolumeSerial = ex.ESPVolumeSerial()
	}
	if err := state.SaveRecord(e.dir, &cp); err != nil {
		e.log.Warn("写执行记录失败: %v", err)
	}
}

func (e *env) updateRecord(rec *state.RunRecord, fn func(*state.RunRecord)) {
	e.recMu.Lock()
	defer e.recMu.Unlock()
	fn(rec)
}

// printCollectHint 在状态采集失败时给出可操作的权限/环境提示。
func (e *env) printCollectHint() {
	console.Line("  %s", console.C("warn", "权限: "+e.priv.String()))
	console.Line("  %s", console.C("warn", "提示：需要以完整提升的管理员令牌运行；沙箱/低完整性终端无法访问启动配置。"))
	console.Line("  %s", console.C("dim", "可运行 --diag 输出令牌与 bcdedit 诊断信息（排障用）。"))
	console.Line("  %s", console.C("dim", "详见日志: "+e.opts.logPath))
}

// lowIntegrityAdvice 说明「文件带 Low 完整性标签」这一常见根因与修复方式。
func lowIntegrityAdvice(exe string) string {
	return fmt.Sprintf("检测到本程序以 Low 完整性运行，而启动它的窗口是 High 完整性。\n"+
		"原因：%s 文件带有 Low 完整性标签（通常由低完整性进程/沙箱构建产生）。Windows 按「令牌与文件标签取较低者」确定进程完整性，因此本进程被强制为 Low，无法访问启动配置。\n"+
		"解决（在 High 管理员控制台执行其一）：\n"+
		"  1) 用 High 进程重新构建或复制出新文件（新文件继承 High 标签）：\n"+
		"     重新运行 build.ps1，或 copy /y \"%s\" %%TEMP%%\\VbsSwitch.high.exe 后运行该副本\n"+
		"  2) 尝试提升文件标签：icacls \"%s\" /setintegritylevel High\n"+
		"     若报 Access denied（缺少 SeRelabelPrivilege），改用方案 1\n"+
		"不要设为 Medium：进程上限会被压到 Medium，工具仍会拒绝。", exe, exe, exe)
}

// runDiag 输出令牌与 bcdedit 诊断信息，不做任何修改。
// bcdedit 读取失败时返回 1，便于脚本判断诊断结果是否完整。
func runDiag() int {
	exe, _ := os.Executable()
	priv := winapi.CurrentPrivilege()
	fmt.Printf("VbsSwitch %s 诊断\n", appVer)
	fmt.Printf("exe: %s\n", exe)
	fmt.Printf("pid: %d\n", os.Getpid())
	if sid, err := winapi.ProcessSessionID(uint32(os.Getpid())); err == nil {
		fmt.Printf("会话: %d\n", sid)
	}
	fmt.Printf("权限: %s\n", priv)
	if ppid, pname := winapi.ParentProcess(); ppid != 0 {
		fmt.Printf("父进程: %s (pid=%d)\n", pname, ppid)
		if psid, err := winapi.ProcessSessionID(ppid); err == nil {
			fmt.Printf("父进程会话: %d\n", psid)
		}
		if ppriv, err := winapi.ProcessPrivilegeInfo(ppid); err == nil {
			fmt.Printf("父进程令牌: %s\n", ppriv)
		} else {
			fmt.Printf("父进程令牌: 读取失败（通常是更高完整性进程）: %v\n", err)
		}
	}
	bcdExe, err := winapi.SystemExecutable("bcdedit.exe")
	if err != nil {
		fmt.Printf("bcdedit 不可用: %v\n", err)
		return exitFailure
	}
	r := winapi.Run(bcdExe, "/enum", "{current}", "/v")
	fmt.Printf("bcdedit /enum {current} /v 退出码: %d\n", r.ExitCode)
	if out := strings.TrimSpace(r.Stderr + r.Stdout); out != "" {
		fmt.Println(out)
	}
	if r.ExitCode != 0 {
		return exitFailure
	}
	return exitOK
}

type stateJSONShape struct {
	OS               string           `json:"os"`
	Build            int              `json:"build"`
	UBR              int              `json:"ubr"`
	Firmware         string           `json:"firmware"`
	SecureBoot       bool             `json:"secureBoot"`
	PendingReboot    bool             `json:"pendingReboot"`
	VBSKnown         bool             `json:"vbsKnown"`
	VBSStatus        int              `json:"vbsStatus"`
	VBSConfigured    bool             `json:"vbsConfigured"`
	VBSSource        string           `json:"vbsSource"`
	ServicesRunning  []int            `json:"servicesRunning"`
	HVCIEnabled      bool             `json:"hvciEnabled"`
	HVCIRunning      bool             `json:"hvciRunning"`
	CredGuard        bool             `json:"credentialGuard"`
	UEFILocked       bool             `json:"uefiLocked"`
	LockKinds        []string         `json:"uefiLockKinds"`
	HypervisorLaunch string           `json:"hypervisorlaunchtype"`
	VSMLaunch        string           `json:"vsmlaunchtype"`
	BootSequence     string           `json:"bootsequence"`
	SecConfigEntry   bool             `json:"secConfigEntry"`
	Registry         []state.RegValue `json:"registry"`
}

func toShape(s *state.State) stateJSONShape {
	hp := "<unset>"
	if v, ok := s.BCD.Current["hypervisorlaunchtype"]; ok && v.Exists {
		hp = v.Value
	}
	vsm := "<unset>"
	if v, ok := s.BCD.Current["vsmlaunchtype"]; ok && v.Exists {
		vsm = v.Value
	}
	bs := "<unset>"
	if v, ok := s.BCD.BootMgr["bootsequence"]; ok && v.Exists {
		bs = v.Value
	}
	return stateJSONShape{
		OS: s.OS, Build: s.Build, UBR: s.UBR, Firmware: s.Firmware, SecureBoot: s.SecureBoot,
		PendingReboot: s.Pending, VBSKnown: s.VBSKnown, VBSStatus: s.VBSStatus,
		VBSConfigured: s.VBSConfigured(), VBSSource: s.VBSSource, ServicesRunning: s.SvcsRunning,
		HVCIEnabled: s.HVCIEnabled(), HVCIRunning: s.HVCIRunning(),
		CredGuard: s.CredGuardEnabled(), UEFILocked: s.UEFILocked(), LockKinds: s.LockKinds(),
		HypervisorLaunch: hp, VSMLaunch: vsm, BootSequence: bs,
		SecConfigEntry: s.BCD.SecConfig.Exists, Registry: s.Registry,
	}
}

func (e *env) printState(s *state.State) {
	label, running := s.VBSLabel()
	vbsText := label
	if running {
		vbsText = console.C("err", label+"  ← 仍在运行")
	} else if !s.VBSKnown {
		vbsText = console.C("warn", label)
	} else if s.VBSConfigured() {
		vbsText = console.C("warn", label+"  ← 已配置")
	} else {
		vbsText = console.C("ok", label)
	}
	if s.VBSKnown {
		vbsText += fmt.Sprintf(" (%d)", s.VBSStatus)
	}

	hvci := console.C("ok", "未运行")
	if s.HVCIRunning() {
		hvci = console.C("err", "运行中")
	} else if s.HVCIEnabled() {
		hvci = console.C("warn", "已配置，待重启")
	}
	cg := "未配置"
	if s.CredGuardEnabled() {
		cg = "已配置"
	}
	lock := "未检测到"
	if kinds := s.LockKinds(); len(kinds) > 0 {
		lock = console.C("warn", "已锁定（"+strings.Join(kinds, "、")+"）")
	}
	console.Line("  系统        %s (build %s)  %s  SecureBoot:%s",
		s.OS, s.BuildText(), s.Firmware, boolText(s.SecureBoot, "开", "关"))
	console.Line("  VBS         %s", vbsText)
	console.Line("  内存完整性  %s      凭据保护  %s", hvci, cg)
	console.Line("  UEFI 锁     %s", lock)
	console.Line("  hypervisorlaunchtype  %s", bcdVal(s.BCD.Current["hypervisorlaunchtype"]))
	console.Line("  vsmlaunchtype         %s", bcdVal(s.BCD.Current["vsmlaunchtype"]))
	console.Line("  bootsequence          %s", bcdVal(s.BCD.BootMgr["bootsequence"]))
	if s.BCD.SecConfig.Exists {
		console.Line("  %s", console.C("warn", "检测到遗留 SecConfig 引导项（上次可能没走完）"))
	}
	if s.Pending {
		console.Line("  %s", console.C("warn", "存在待处理重启：部分操作可能失败或返回 3010"))
	}
}

func boolText(v bool, t, f string) string {
	if v {
		return t
	}
	return f
}

func bcdVal(v state.BCDValue) string {
	if !v.Exists {
		return "<未设置>"
	}
	return v.Value
}

func (e *env) printPlan(p *vbs.Plan) {
	if len(p.Items) == 0 {
		if p.WaitingReboot {
			console.Line("  %s", console.C("warn", "计划为空：等待重启完成固件确认，不会执行任何命令。"))
		} else {
			console.Line("  %s", console.C("ok", "计划为空：不会执行任何命令。"))
		}
	} else {
		deepNote := ""
		if p.Deep {
			deepNote = "（含深度阶段）"
		} else if p.WaitingReboot {
			deepNote = "（等待重启确认）"
		}
		console.Line("  共 %d 步%s", len(p.Items), deepNote)
		for i, it := range p.Items {
			console.Line("   %2d. %-30s %s", i+1, it.ID, it.Title)
			if it.Detail != "" {
				console.Line("       %s", console.C("dim", it.Detail))
			}
		}
	}
	for _, n := range p.Notes {
		console.Line("  %s", console.C("warn", "· "+n))
	}
}

// resolveBaseline 返回可复用的关闭前基线快照路径；没有记录时返回空。
func resolveBaseline(rec *state.RunRecord) (string, error) {
	if rec == nil || rec.SnapshotPath == "" {
		return "", nil
	}
	sn, err := state.LoadSnapshot(rec.SnapshotPath)
	if err != nil {
		return "", err
	}
	if sn.Kind != state.KindPreDisable {
		return "", fmt.Errorf("记录中的快照不是关闭前快照（kind=%s）", sn.Kind)
	}
	return rec.SnapshotPath, nil
}

func (e *env) doDisable() int {
	e.log.Section("关闭 VBS")
	s := e.collect()
	if s == nil {
		e.printCollectHint()
		return exitFailure
	}
	state.LogState(s, e.log)

	rec, recErr := state.LoadRecord(e.dir)
	if recErr != nil {
		e.log.Error("%v", recErr)
		console.Line("  %s", console.C("err", "执行记录不可读，已中止（不做任何改动）。请检查或移除 runrecord.json 后重试。"))
		return exitUsage
	}
	if err := validateRecordESPBackup(e.dir, rec); err != nil {
		e.log.Error("执行记录中的 ESP 备份不可用: %v", err)
		console.Line("  %s", console.C("err", "执行记录中的 ESP 备份不可用，已中止（不做任何改动）。请恢复备份或移除 runrecord.json 后重试。"))
		return exitUsage
	}
	baseline, baseErr := resolveBaseline(rec)
	if baseErr != nil {
		e.log.Error("既有基线快照不可用: %v", baseErr)
		console.Line("  %s", console.C("err", "既有基线快照不可用，已中止（不做任何改动）。请检查快照或移除 runrecord.json 后重试。"))
		return exitUsage
	}
	if baseline != "" {
		e.log.Info("沿用既有基线快照: %s", baseline)
	}

	p := vbs.PlanDisable(s, rec, e.opts.deep)
	console.Blank()
	e.printPlan(p)
	console.Blank()

	if p.Empty() {
		if p.WaitingReboot {
			e.log.OK("上一轮深度阶段已写入，等待重启完成固件确认")
			console.Line("  %s", console.C("warn", "上一轮深度阶段已写入，等待重启完成固件确认；请先重启，勿在重启前清理引导项。"))
			return emptyDisableCode(s, p)
		}
		if s.Running() || s.VBSConfigured() {
			e.log.Error("VBS 仍在运行或已配置，但无法生成可执行的改动")
			console.Line("  %s", console.C("err", "无法生成可执行的改动：VBS 仍在运行/已配置。请检查策略、固件锁或日志。"))
			return emptyDisableCode(s, p)
		}
		e.log.OK("当前已是关闭状态")
		console.Line("  %s", console.C("ok", "当前 VBS 已关闭，无需操作。"))
		return emptyDisableCode(s, p)
	}
	if !e.opts.yes {
		if !console.Confirm("确认执行以上改动？") {
			e.log.Info("用户取消")
			return exitFailure
		}
	}

	snapPath := baseline
	if snapPath == "" && p.ModifiesConfig {
		snap, err := state.NewSnapshot(s, state.KindPreDisable)
		if err != nil {
			e.log.Error("生成快照失败: %v", err)
			console.Line("  %s", console.C("err", "生成快照失败，已中止（不做任何改动）"))
			return exitFailure
		}
		snapPath, err = state.SaveSnapshot(filepath.Join(e.dir, "snapshots"), snap)
		if err != nil {
			e.log.Error("写快照失败，已中止: %v", err)
			console.Line("  %s", console.C("err", "写快照失败，已中止（不做任何改动）"))
			return exitFailure
		}
		if _, err := state.LoadSnapshot(snapPath); err != nil {
			e.log.Error("快照回读校验失败: %v", err)
			console.Line("  %s", console.C("err", "快照回读校验失败，已中止（不做任何改动）"))
			return exitFailure
		}
		e.log.OK("快照已保存并校验: %s", snapPath)
	}
	if snapPath != "" {
		console.Line("  快照: %s", snapPath)
	} else {
		e.log.Info("本次仅清理遗留项，不创建快照")
	}

	intent := &state.RunRecord{}
	if rec != nil {
		*intent = *rec
	}
	intent.SnapshotPath = snapPath
	intent.InProgress = true
	intent.Completed = false
	intent.ESPLetter = ""
	intent.ESPVolumeSerial = 0
	if err := state.SaveRecord(e.dir, intent); err != nil {
		e.log.Error("写执行记录失败，已中止: %v", err)
		console.Line("  %s", console.C("err", "写执行记录失败，已中止（不做任何改动）"))
		return exitFailure
	}

	ex := &vbs.Env{Log: e.log, BackupDir: filepath.Join(e.dir, "backup")}
	ex.OnProgress = func() { e.persistExecution(intent, ex) }
	e.setActive(intent, ex)
	err := vbs.Execute(p, ex)
	e.clearActive()

	e.updateRecord(intent, func(r *state.RunRecord) {
		r.InProgress = false
		r.Completed = err == nil
		r.ESPFileCreated = ex.ESPCreated()
		r.ESPBackup = ex.ESPBackupPath()
		r.ESPLetter = ex.ESPLetter()
		r.ESPVolumeSerial = ex.ESPVolumeSerial()
		if err == nil {
			applyDisableSuccess(r, p)
		}
	})
	if saveErr := state.SaveRecord(e.dir, intent); saveErr != nil {
		e.log.Warn("写执行记录失败: %v", saveErr)
	}
	if err != nil {
		e.log.Error("执行失败: %v", err)
		console.Blank()
		console.Line("  %s", console.C("err", "执行失败："+err.Error()))
		for _, f := range ex.RollbackFailures() {
			console.Line("  %s", console.C("err", "回滚未完成，需要人工处理："+f))
		}
		console.Line("  %s", console.C("dim", "详情见日志 "+e.opts.logPath))
		return exitFailure
	}

	after := e.collect()
	bad, pending := vbs.VerifyPlan(after, p)
	if uerr := ex.UnmountError(); uerr != nil {
		bad = append(bad, "EFI 系统分区卸载失败："+uerr.Error()+"（已记录，重启后运行本工具会重试）")
	} else if letter := ex.ESPLetter(); letter != "" {
		bad = append(bad, "EFI 系统分区 "+letter+" 未能卸载（已记录，重启后运行本工具会重试）")
	}
	for _, f := range ex.RollbackFailures() {
		bad = append(bad, "回滚未完成，需要人工处理: "+f)
	}
	console.Blank()
	if len(bad) > 0 {
		e.log.Warn("回读校验未通过: %v", bad)
		console.Line("  %s", console.C("warn", "回读校验未达标："))
		for _, b := range bad {
			console.Line("    - %s", b)
		}
		console.Line("  %s", console.C("dim", "快照已保留，可直接还原或重试；详情见日志 "+e.opts.logPath))
	} else {
		e.log.OK("回读校验通过：计划中的改动均已写入目标值")
		console.Line("  %s", console.C("ok", "配置已写入并通过回读校验。"))
	}
	for _, pn := range pending {
		console.Line("  %s", console.C("dim", "· 待重启确认："+pn))
	}
	if p.ModifiesConfig {
		e.printRebootAdvice(p.Deep || p.WaitingReboot)
	} else {
		console.Line("  %s", console.C("ok", "本次仅清理遗留项，无需重启。"))
	}
	if len(bad) > 0 {
		return exitFailure
	}
	return exitOK
}

// emptyDisableCode 返回空计划的退出码：等待重启确认或已经关闭为成功；
// 仍有目标未达成、但无法生成改动时为失败。
func emptyDisableCode(s *state.State, p *vbs.Plan) int {
	if p.WaitingReboot {
		return exitOK
	}
	if s.Running() || s.VBSConfigured() {
		return exitFailure
	}
	return exitOK
}

// applyDisableSuccess 把一次成功关闭的结果写入执行记录。
// 处于“等待重启确认”状态时，Deep 必须保留为 true，避免下一次运行把
// 待确认的 bootsequence/SecConfig 当作遗留项清理。
func applyDisableSuccess(r *state.RunRecord, p *vbs.Plan) {
	r.StageA = p.ModifiesConfig
	r.Deep = p.Deep || p.WaitingReboot
}

func (e *env) printRebootAdvice(deep bool) {
	console.Blank()
	console.Line("  需要重启才会生效：手动重启，或执行  shutdown /r /t 0")
	if deep {
		console.Line("  %s", console.C("warn", "深度阶段会在重启时进入固件确认界面，按屏幕提示确认（常见按键为 F3）。"))
		console.Line("  %s", console.C("warn", "该流程仅对 Credential Guard 有官方文档；内存完整性 UEFI 锁的官方路径是在 BIOS 中关闭 Secure Boot；VBS 根锁没有官方关闭路径，深度阶段可能无效。"))
	}
	console.Line("  重启后再运行一次本工具确认状态。")
	console.Line("  %s", console.C("dim", "注意：hypervisorlaunchtype=off 会让 Hyper-V / WSL2 / Docker / Windows 沙盒不可用，可用菜单 2 还原。"))
}

func (e *env) loadRestoreTarget() (*state.Snapshot, vbs.ESPPlan, error) {
	snapPath := e.opts.restoreFrom
	if snapPath == "" {
		p, err := state.LatestSnapshot(filepath.Join(e.dir, "snapshots"))
		if err != nil {
			return nil, vbs.ESPPlan{}, err
		}
		snapPath = p
	}
	if snapPath == "" {
		return nil, vbs.ESPPlan{}, fmt.Errorf("没有可用的快照")
	}
	sn, err := state.LoadSnapshot(snapPath)
	if err != nil {
		return nil, vbs.ESPPlan{}, err
	}
	e.log.Info("使用快照: %s（kind=%s，创建于 %s）", snapPath, sn.Kind, sn.CreatedAt)

	rec, recErr := state.LoadRecord(e.dir)
	if recErr != nil {
		return nil, vbs.ESPPlan{}, fmt.Errorf("执行记录不可用，已拒绝还原: %w", recErr)
	}
	esp := vbs.ESPPlan{}
	if rec != nil && rec.SnapshotPath != "" && samePath(rec.SnapshotPath, snapPath) {
		backup := rec.ESPBackup
		if rec.ESPFileCreated {
			// 原始 ESP 上没有文件时不需要备份；忽略异常/陈旧的备份路径。
			backup = ""
		}
		esp = vbs.ESPPlan{Known: rec.ESPFileCreated || backup != "",
			Created: rec.ESPFileCreated, Backup: backup}
		if backup != "" {
			if err := validateBackup(e.dir, backup); err != nil {
				return nil, vbs.ESPPlan{}, fmt.Errorf("ESP 备份不可用，已拒绝还原: %w", err)
			}
		}
	}
	return sn, esp, nil
}

func samePath(a, b string) bool {
	aa, err1 := filepath.Abs(a)
	bb, err2 := filepath.Abs(b)
	if err1 != nil || err2 != nil {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return strings.EqualFold(filepath.Clean(aa), filepath.Clean(bb))
}

func validateBackup(base, p string) error {
	return vbs.ValidateBackupPath(filepath.Join(base, "backup"), p)
}

// validateRecordESPBackup 只校验执行记录声明的、确实需要的 ESP 备份。
// ESPFileCreated=true 表示原始 ESP 上没有文件，备份路径无意义，应忽略。
func validateRecordESPBackup(base string, rec *state.RunRecord) error {
	if rec == nil || rec.ESPFileCreated || rec.ESPBackup == "" {
		return nil
	}
	return validateBackup(base, rec.ESPBackup)
}

func (e *env) doRestore() int {
	e.log.Section("还原到快照状态")
	sn, esp, err := e.loadRestoreTarget()
	if err != nil {
		e.log.Error("读取快照失败: %v", err)
		console.Line("  %s", console.C("err", "读取快照失败："+err.Error()))
		return exitUsage
	}

	s := e.collect()
	if s == nil {
		e.printCollectHint()
		return exitFailure
	}
	state.LogState(s, e.log)
	// 深度阶段会改固件里的 VBS/CG 持久化策略，快照不包含固件状态。
	// 在改动前记录证据，还原完成后提示这一层无法回退。
	deepEvidence := s.BCD.SecConfig.Exists || esp.Created || esp.Backup != ""
	if s.Build != 0 && sn.Host.Build != 0 && s.Build != sn.Host.Build {
		e.log.Warn("系统 build 与快照不同（快照 %d，当前 %d），还原结果可能与关闭前不完全一致", sn.Host.Build, s.Build)
	}

	p := vbs.PlanRestore(s, sn, esp)
	console.Blank()
	e.printPlan(p)
	console.Blank()

	if p.Empty() {
		e.log.OK("当前状态与快照一致")
		console.Line("  %s", console.C("ok", "当前状态与快照一致，无需还原。"))
		return exitOK
	}
	if !e.opts.yes {
		if !console.Confirm("确认按快照还原？") {
			e.log.Info("用户取消")
			return exitFailure
		}
	}

	// 还原前保存一份 pre-restore 快照；它是回退安全网，失败必须中止。
	prePath := ""
	if pre, snapErr := state.NewSnapshot(s, state.KindPreRestore); snapErr != nil {
		e.log.Error("生成还原前快照失败，已中止: %v", snapErr)
		console.Line("  %s", console.C("err", "生成还原前快照失败，已中止（不做任何改动）"))
		return exitFailure
	} else if prePath, snapErr = state.SaveSnapshot(filepath.Join(e.dir, "snapshots"), pre); snapErr != nil {
		e.log.Error("写还原前快照失败，已中止: %v", snapErr)
		console.Line("  %s", console.C("err", "写还原前快照失败，已中止（不做任何改动）"))
		return exitFailure
	} else {
		e.log.Info("还原前状态已保存: %s", prePath)
	}

	rec, recErr := state.LoadRecord(e.dir)
	if recErr != nil {
		e.log.Error("%v", recErr)
		console.Line("  %s", console.C("err", "执行记录不可读，已中止（不做任何改动）。请检查或移除 runrecord.json 后重试。"))
		return exitUsage
	}
	if rec == nil {
		rec = &state.RunRecord{}
	}
	rec.InProgress = true
	rec.Completed = false
	if err := state.SaveRecord(e.dir, rec); err != nil {
		e.log.Error("写执行记录失败，已中止: %v", err)
		console.Line("  %s", console.C("err", "写执行记录失败，已中止（不做任何改动）"))
		return exitFailure
	}

	ex := &vbs.Env{Log: e.log, BackupDir: filepath.Join(e.dir, "backup")}
	ex.OnProgress = func() { e.persistExecution(rec, ex) }
	e.setActive(rec, ex)
	err = vbs.Execute(p, ex)
	e.clearActive()
	if err != nil {
		e.log.Error("还原失败: %v", err)
		e.updateRecord(rec, func(r *state.RunRecord) {
			r.InProgress = false
			r.Completed = false
			r.ESPFileCreated = ex.ESPCreated()
			r.ESPBackup = ex.ESPBackupPath()
			r.ESPLetter = ex.ESPLetter()
			r.ESPVolumeSerial = ex.ESPVolumeSerial()
		})
		_ = state.SaveRecord(e.dir, rec)
		console.Line("  %s", console.C("err", "还原失败："+err.Error()))
		for _, f := range ex.RollbackFailures() {
			console.Line("  %s", console.C("err", "回滚未完成，需要人工处理："+f))
		}
		return exitFailure
	}

	after := e.collect()
	bad, _ := vbs.VerifyPlan(after, p)
	if uerr := ex.UnmountError(); uerr != nil {
		bad = append(bad, "EFI 系统分区卸载失败："+uerr.Error()+"（已记录，重启后运行本工具会重试）")
	} else if letter := ex.ESPLetter(); letter != "" {
		bad = append(bad, "EFI 系统分区 "+letter+" 未能卸载（已记录，重启后运行本工具会重试）")
	}
	for _, f := range ex.RollbackFailures() {
		bad = append(bad, "回滚未完成，需要人工处理: "+f)
	}
	if len(bad) == 0 {
		// 只有回读校验通过后才复位执行记录：下一次关闭会创建新的基线快照。
		leftover := &state.RunRecord{ESPLetter: ex.ESPLetter(), ESPVolumeSerial: ex.ESPVolumeSerial()}
		if err := state.SaveRecord(e.dir, leftover); err != nil {
			e.log.Warn("复位执行记录失败: %v", err)
			// 至少清掉旧基线路径与阶段标记，避免下一次关闭误用旧记录。
			e.updateRecord(rec, func(r *state.RunRecord) {
				r.InProgress = false
				r.Completed = true
				r.StageA = false
				r.Deep = false
				r.SnapshotPath = ""
				r.ESPFileCreated = ex.ESPCreated()
				r.ESPBackup = ex.ESPBackupPath()
				r.ESPLetter = ex.ESPLetter()
				r.ESPVolumeSerial = ex.ESPVolumeSerial()
			})
			if err := state.SaveRecord(e.dir, rec); err != nil {
				e.log.Error("写回退执行记录失败: %v", err)
			}
		}
		e.log.OK("还原完成")
		console.Blank()
		console.Line("  %s", console.C("ok", "已按快照还原，需要重启才会生效。"))
	} else {
		// 保留基线与 ESP 状态，便于重试或使用 --restore-from 回退。
		e.updateRecord(rec, func(r *state.RunRecord) {
			r.InProgress = false
			r.Completed = false
			r.ESPFileCreated = ex.ESPCreated()
			r.ESPBackup = ex.ESPBackupPath()
			r.ESPLetter = ex.ESPLetter()
			r.ESPVolumeSerial = ex.ESPVolumeSerial()
		})
		if err := state.SaveRecord(e.dir, rec); err != nil {
			e.log.Warn("写执行记录失败: %v", err)
		}
		e.log.Warn("还原后回读校验未通过: %v", bad)
		console.Blank()
		console.Line("  %s", console.C("err", "还原步骤已执行，但回读校验未达标；执行记录已保留，可修复后重试。"))
		for _, b := range bad {
			console.Line("    - %s", b)
		}
	}
	if deepEvidence {
		e.log.Warn("本次还原涉及深度阶段：快照只还原注册表/BCD/ESP，无法恢复 SecConfig 改写的固件 VBS/CG 持久化策略")
		console.Line("  %s", console.C("warn", "注意：深度阶段可能已改写固件中的 VBS/CG 持久化策略；快照无法恢复该固件状态。"))
		console.Line("  %s", console.C("dim", "这通常表现为之后普通关闭可直接生效；如需恢复原安全策略，请在 Windows 安全中心/BIOS 重新启用。"))
	}
	if len(bad) > 0 {
		console.Line("  修复或重试后再重启确认。")
		return exitFailure
	}
	console.Line("  重启后请再运行一次本工具确认状态。")
	return exitOK
}

func emitJSONError(msg string, priv winapi.PrivilegeInfo, logPath string) {
	b, _ := json.Marshal(map[string]string{
		"error":     msg,
		"log":       logPath,
		"privilege": priv.String(),
	})
	fmt.Println(string(b))
}

func (e *env) runCheck() int {
	s := e.collect()
	if s == nil {
		errText := "状态采集失败"
		if e.lastErr != nil {
			errText = e.lastErr.Error()
		}
		if e.opts.jsonOut {
			b, _ := json.Marshal(map[string]string{
				"error":     errText,
				"log":       e.opts.logPath,
				"privilege": e.priv.String(),
			})
			fmt.Println(string(b))
		} else {
			fmt.Fprintln(os.Stderr, "状态采集失败:", errText)
			e.printCollectHint()
		}
		return exitFailure
	}
	if e.opts.jsonOut {
		b, err := json.MarshalIndent(toShape(s), "", "  ")
		if err != nil {
			fmt.Fprintln(os.Stderr, "输出 JSON 失败:", err)
			return exitFailure
		}
		fmt.Println(string(b))
		return exitOK
	}
	state.LogState(s, e.log)
	console.Blank()
	e.printState(s)
	console.Blank()
	console.Line("  日志: %s", e.opts.logPath)
	return exitOK
}

func (e *env) runDryRun() int {
	s := e.collect()
	if s == nil {
		e.printCollectHint()
		return exitFailure
	}
	state.LogState(s, e.log)

	if e.opts.restoreFrom != "" || e.opts.restore {
		sn, esp, err := e.loadRestoreTarget()
		if err != nil {
			e.log.Error("读取快照失败: %v", err)
			console.Line("  %s", console.C("err", "读取快照失败："+err.Error()))
			return exitUsage
		}
		p := vbs.PlanRestore(s, sn, esp)
		fmt.Println("[计划] 还原到快照状态（dry-run，不执行）")
		e.printPlan(p)
		e.log.Info("dry-run：不执行任何改动")
		return exitOK
	}

	rec, recErr := state.LoadRecord(e.dir)
	if recErr != nil {
		e.log.Error("%v", recErr)
		console.Line("  %s", console.C("err", "执行记录不可读："+recErr.Error()))
		return exitUsage
	}
	p := vbs.PlanDisable(s, rec, e.opts.deep)
	fmt.Println("[计划] 关闭 VBS（dry-run，不执行）")
	e.printPlan(p)
	e.log.Info("dry-run：不执行任何改动")
	return exitOK
}

func (e *env) menu() int {
	var s *state.State
	lastResult := exitOK
	for {
		if s == nil {
			s = e.collect()
		}
		console.Blank()
		console.Line("%s", console.C("head", "VbsSwitch "+appVer+"  ·  关闭/还原 VBS、内存完整性与凭据保护"))
		console.Line("%s", strings.Repeat("=", 74))
		if s != nil {
			e.printState(s)
		} else {
			console.Line("  %s", console.C("err", "状态采集失败，请查看日志"))
			e.printCollectHint()
		}
		last, lastErr := state.LatestSnapshot(filepath.Join(e.dir, "snapshots"))
		switch {
		case lastErr != nil:
			console.Line("  上次快照    %s", console.C("warn", "不可用: "+lastErr.Error()))
		case last != "":
			console.Line("  上次快照    %s", filepath.Base(last))
		default:
			console.Line("  上次快照    <无>")
		}
		console.Line("  日志        %s", e.opts.logPath)
		console.Rule(74)
		console.Line("  1) 关闭 VBS / 内存完整性 / 凭据保护")
		console.Line("  2) 还原到关闭前的状态（基于快照）")
		console.Line("  3) 退出")
		console.Blank()

		choice, eof := console.AskLine("请选择 [1/2/3]: ")
		if eof && choice == "" {
			// 非交互/管道场景：不能以 0 退出，否则脚本会以为操作成功
			e.log.Error("没有读到输入（stdin 已关闭）")
			fmt.Fprintln(os.Stderr, "没有读到输入。非交互场景请使用 --check / --dry-run / --yes / --restore。")
			return exitUsage
		}
		switch choice {
		case "1":
			s = nil
			lastResult = e.doDisable()
			console.Pause("按回车返回菜单……")
			s = e.cached
		case "2":
			s = nil
			lastResult = e.doRestore()
			console.Pause("按回车返回菜单……")
			s = e.cached
		case "3", "q", "exit":
			e.log.Info("用户退出")
			console.Line("日志已保存: %s", e.opts.logPath)
			return lastResult
		case "":
			console.Line("%s", console.C("warn", "没有输入，请输入 1、2 或 3。"))
		default:
			console.Line("%s", console.C("warn", "无效输入，请输入 1、2 或 3。"))
		}
	}
}
