package main

import (
	"encoding/json"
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

const appVer = "1.0.7"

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
	diag        bool
}

type env struct {
	dir     string
	log     *logx.Logger
	opts    options
	runLog  string
	cached  *state.State
	lastErr error
	priv    winapi.PrivilegeInfo
	recMu   sync.Mutex
}

func main() { os.Exit(run()) }

func run() int {
	var opts options
	flag.BoolVar(&opts.check, "check", false, "只检查并打印当前状态")
	flag.BoolVar(&opts.jsonOut, "json", false, "与 --check 一起使用，输出 JSON")
	flag.BoolVar(&opts.dryRun, "dry-run", false, "只打印计划，不执行任何改动")
	flag.BoolVar(&opts.deep, "deep", false, "强制启用 SecConfig 深度阶段")
	flag.BoolVar(&opts.yes, "yes", false, "不询问确认；无其它动作参数时直接执行关闭")
	flag.BoolVar(&opts.restore, "restore", false, "按快照还原（配合 --yes 可全自动）")
	flag.StringVar(&opts.restoreFrom, "restore-from", "", "指定快照文件进行还原")
	flag.StringVar(&opts.logPath, "log", "", "指定日志文件路径")
	flag.BoolVar(&opts.elevated, "elevated", false, "内部使用：表示已经尝试过提权")
	flag.BoolVar(&opts.diag, "diag", false, "输出令牌与权限诊断信息后退出")
	showVer := flag.Bool("version", false, "打印版本后退出")
	flag.Parse()

	if *showVer {
		fmt.Println("VbsSwitch " + appVer)
		return exitOK
	}

	// 控制台代码页必须在任何中文输出前切到 UTF-8；退出时恢复。
	console.ColorEnabled = winapi.EnableConsole()
	defer winapi.RestoreConsole()

	if opts.diag {
		return runDiag()
	}

	base, err := exeDir()
	if err != nil {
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
				fmt.Fprintln(os.Stderr, lowIntegrityAdvice(exe))
				return exitPrivilege
			}
			// 父进程也是低完整性：通常是沙箱/受限终端；继续尝试并在失败时给出提示。
			fmt.Fprintf(os.Stderr, "警告：当前令牌完整性为 Low（%s），可能无法访问启动配置；将继续尝试。\n", priv)
			fmt.Fprintln(os.Stderr, "若采集失败，请从资源管理器右键「以管理员身份运行」，或使用普通管理员控制台。")
		case opts.elevated:
			fmt.Fprintf(os.Stderr, "已请求提权，但令牌仍不满足要求（%s）。\n", priv)
			fmt.Fprintln(os.Stderr, "请从资源管理器右键「以管理员身份运行」，或使用普通管理员控制台。")
			return exitPrivilege
		case opts.check && opts.jsonOut:
			fmt.Fprintf(os.Stderr, "需要管理员权限才能读取启动配置（%s）\n", priv)
			return exitPrivilege
		default:
			self, exErr := os.Executable()
			if exErr != nil {
				self = os.Args[0]
			}
			fmt.Printf("需要管理员权限（%s），正在请求提升……\n", priv)
			args := append(append([]string{}, absolutizeArgs(os.Args[1:])...), "--elevated")
			code, exErr := winapi.RunElevatedAndWait(self, args)
			if exErr != nil {
				fmt.Fprintln(os.Stderr, "提权失败:", exErr)
				fmt.Fprintln(os.Stderr, "请从资源管理器右键「以管理员身份运行」，或使用普通管理员控制台。")
				return exitPrivilege
			}
			if code == exitPrivilege {
				fmt.Fprintln(os.Stderr, "提权后的进程仍不满足权限要求；请从资源管理器右键「以管理员身份运行」。")
			}
			return code
		}
	}

	// 单实例：所有会改系统的操作互斥。命名互斥体随进程结束自动释放。
	// 优先使用 Global 命名空间（跨用户会话）；无权限时退回当前会话。
	mtx, already, err := winapi.AcquireMutex("Global\\VbsSwitch.Run")
	if err != nil {
		mtx, already, err = winapi.AcquireMutex("Local\\VbsSwitch.Run")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "创建单实例互斥体失败:", err)
		return exitFailure
	}
	defer mtx.Close()
	if already {
		fmt.Fprintln(os.Stderr, "已有另一个 VbsSwitch 实例在运行，请等待其结束。")
		return exitBusy
	}

	if opts.logPath != "" {
		if abs, err := filepath.Abs(opts.logPath); err == nil {
			opts.logPath = abs
		}
	}
	if opts.restoreFrom != "" {
		if abs, err := filepath.Abs(opts.restoreFrom); err == nil {
			opts.restoreFrom = abs
		}
	}
	if opts.logPath == "" {
		opts.logPath = newLogPath(base)
	}
	lg, err := logx.New(opts.logPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "无法创建日志文件:", err)
		return exitFailure
	}
	defer lg.Close()
	if opts.jsonOut {
		lg.Quiet = true
	}

	e := &env{dir: base, log: lg, opts: opts, runLog: opts.logPath, priv: priv}
	lg.Section("VbsSwitch " + appVer)
	lg.Info("权限: %s", priv)
	lg.Info("日志文件: %s", opts.logPath)
	lg.Info("工作目录: %s", base)

	switch {
	case opts.check:
		return e.runCheck()
	case opts.dryRun:
		return e.runDryRun()
	case opts.restoreFrom != "" || opts.restore:
		if !e.cleanupLeftoverESP(true) {
			return exitFailure
		}
		return e.runRestoreAction()
	case opts.yes:
		if !e.cleanupLeftoverESP(true) {
			return exitFailure
		}
		return e.runDisableAction()
	default:
		if !e.cleanupLeftoverESP(true) {
			return exitFailure
		}
		return e.menu()
	}
}

func exeDir() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Dir(exe), nil
}

// newLogPath 生成不会与已有日志重名的路径。
func newLogPath(base string) string {
	prefix := filepath.Join(base, "logs", "vbs-"+time.Now().Format("20060102-150405"))
	p := prefix + ".log"
	for i := 2; ; i++ {
		if _, err := os.Stat(p); os.IsNotExist(err) {
			return p
		}
		p = fmt.Sprintf("%s-%d.log", prefix, i)
	}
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

// cleanupLeftoverESP 处理上一次执行被打断后残留的 ESP 挂载。
// apply 为 false 时只记录警告，不改动系统（用于只读模式）。
func (e *env) cleanupLeftoverESP(apply bool) bool {
	rec := state.LoadRecord(e.dir)
	if rec == nil {
		return true
	}
	if rec.InProgress && apply {
		e.log.Warn("检测到上次执行未正常结束，本轮会按当前状态重新计算计划")
	}
	if rec.ESPLetter == "" {
		return true
	}
	if !apply {
		e.log.Warn("检测到上次残留的 ESP 挂载 %s（只读模式不处理）", rec.ESPLetter)
		return true
	}
	e.log.Warn("检测到上次残留的 ESP 挂载 %s，正在卸载", rec.ESPLetter)
	r := winapi.Run("mountvol.exe", rec.ESPLetter, "/d")
	if r.ExitCode != 0 {
		// 可能已经卸载（例如重启过）：盘符上没有 EFI 目录时视为已清理。
		if _, statErr := os.Stat(rec.ESPLetter + "\\EFI"); os.IsNotExist(statErr) {
			e.log.Info("盘符 %s 已不再挂载，清理执行记录", rec.ESPLetter)
		} else {
			e.log.Error("卸载 %s 失败: %s", rec.ESPLetter, strings.TrimSpace(r.Stderr+r.Stdout))
			console.Line("  %s", console.C("err", "上次残留的 ESP 挂载无法卸载，请重启后再运行本工具。"))
			return false
		}
	} else {
		e.log.Info("已卸载残留的 EFI 系统分区 %s", rec.ESPLetter)
	}
	rec.ESPLetter = ""
	if err := state.SaveRecord(e.dir, rec); err != nil {
		e.log.Warn("写执行记录失败: %v", err)
	}
	return true
}

// persistExecution 把执行进度（尤其 ESP 状态）落盘，供中断后恢复与还原使用。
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

// watchInterrupt 在操作流程中处理 Ctrl+C：卸载 ESP、记录中断状态后退出。
// 返回的函数用于停止监听并等待协程退出，避免与主流程并发写执行记录。
func (e *env) watchInterrupt(rec *state.RunRecord, ex *vbs.Env) func() {
	sig := make(chan os.Signal, 1)
	stop := make(chan struct{})
	done := make(chan struct{})
	signal.Notify(sig, os.Interrupt)
	go func() {
		defer close(done)
		select {
		case <-sig:
			e.log.Warn("收到中断信号，正在卸载 ESP 并保存执行记录")
			ex.ReleaseESP()
			e.persistExecution(rec, ex)
			winapi.RestoreConsole()
			e.log.Close()
			os.Exit(exitInterrupted)
		case <-stop:
			signal.Stop(sig)
		}
	}()
	return func() {
		close(stop)
		<-done
	}
}

// printCollectHint 在状态采集失败时给出可操作的权限/环境提示。
func (e *env) printCollectHint() {
	console.Line("  %s", console.C("warn", "权限: "+e.priv.String()))
	console.Line("  %s", console.C("warn", "提示：需要以完整提升的管理员令牌运行；沙箱/低完整性终端无法访问启动配置。"))
	console.Line("  %s", console.C("dim", "可运行 --diag 输出令牌与 bcdedit 诊断信息（排障用）。"))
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
	r := winapi.Run("bcdedit.exe", "/enum", "{current}", "/v")
	fmt.Printf("bcdedit /enum {current} /v 退出码: %d\n", r.ExitCode)
	if out := strings.TrimSpace(r.Stderr + r.Stdout); out != "" {
		fmt.Println(out)
	}
	return exitOK
}

// ---------- 状态展示 ----------

type stateJSONShape struct {
	OS               string           `json:"os"`
	Build            int              `json:"build"`
	UBR              int              `json:"ubr"`
	Firmware         string           `json:"firmware"`
	SecureBoot       bool             `json:"secureBoot"`
	PendingReboot    bool             `json:"pendingReboot"`
	VBSKnown         bool             `json:"vbsKnown"`
	VBSStatus        int              `json:"vbsStatus"`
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
		VBSSource: s.VBSSource, ServicesRunning: s.SvcsRunning,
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
	fw := s.Firmware
	if fw == "UNKNOWN" {
		fw = "固件未知"
	}

	console.Line("  系统        %s (build %s)  %s  SecureBoot:%s",
		s.OS, s.BuildText(), fw, boolText(s.SecureBoot, "开", "关"))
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

// ---------- 计划展示 ----------

func (e *env) printPlan(p *vbs.Plan) {
	if p == nil || len(p.Items) == 0 {
		console.Line("  %s", console.C("ok", "计划为空：当前状态已满足目标，不会执行任何命令。"))
	} else {
		deepNote := ""
		if p.Deep {
			deepNote = "（含深度阶段）"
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

// ---------- 关闭 ----------

// resolveBaseline 返回可复用的关闭前基线快照路径；没有记录或记录无效时返回空。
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

func (e *env) doDisable() bool {
	e.log.Section("关闭 VBS")
	s := e.collect()
	if s == nil {
		e.printCollectHint()
		return false
	}
	state.LogState(s, e.log)

	rec := state.LoadRecord(e.dir)
	baseline, baseErr := resolveBaseline(rec)
	if baseErr != nil {
		e.log.Warn("既有基线快照不可用（%v），将创建新基线", baseErr)
	}
	if baseline != "" {
		e.log.Info("沿用既有基线快照: %s", baseline)
	}

	p := vbs.PlanDisable(s, rec, e.opts.deep)
	console.Blank()
	e.printPlan(p)
	console.Blank()

	if p.Empty() {
		if s.Running() {
			e.log.Warn("VBS 仍在运行，但计划为空")
			console.Line("  %s", console.C("warn", "VBS 仍在运行，但没有可执行的改动；请检查策略或固件锁（详见日志）。"))
		} else {
			e.log.OK("当前已是关闭状态")
			console.Line("  %s", console.C("ok", "当前 VBS 已关闭，无需操作。"))
		}
		return true
	}
	if e.opts.dryRun {
		e.log.Info("dry-run：不执行任何改动")
		return true
	}
	if !e.opts.yes {
		if !console.Confirm("确认执行以上改动？") {
			e.log.Info("用户取消")
			return false
		}
	}

	snapPath := baseline
	if snapPath == "" && p.ModifiesConfig {
		snap, err := state.NewSnapshot(s, state.KindPreDisable)
		if err != nil {
			e.log.Error("生成快照失败: %v", err)
			console.Line("  %s", console.C("err", "生成快照失败，已中止（不做任何改动）"))
			return false
		}
		snapPath, err = state.SaveSnapshot(filepath.Join(e.dir, "snapshots"), snap)
		if err != nil {
			e.log.Error("写快照失败，已中止: %v", err)
			console.Line("  %s", console.C("err", "写快照失败，已中止（不做任何改动）"))
			return false
		}
		if _, err := state.LoadSnapshot(snapPath); err != nil {
			e.log.Error("快照回读校验失败: %v", err)
			console.Line("  %s", console.C("err", "快照回读校验失败，已中止（不做任何改动）"))
			return false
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
	intent.StageA = false
	intent.Deep = false
	intent.InProgress = true
	intent.Completed = false
	intent.ESPLetter = ""
	if err := state.SaveRecord(e.dir, intent); err != nil {
		e.log.Warn("写执行记录失败: %v", err)
	}

	ex := &vbs.Env{Log: e.log, BackupDir: filepath.Join(e.dir, "backup")}
	ex.OnProgress = func() { e.persistExecution(intent, ex) }
	stopWatch := e.watchInterrupt(intent, ex)

	err := vbs.Execute(p, ex)
	stopWatch()

	e.updateRecord(intent, func(r *state.RunRecord) {
		r.InProgress = false
		r.Completed = err == nil
		r.ESPFileCreated = ex.ESPCreated()
		r.ESPBackup = ex.ESPBackupPath()
		r.ESPLetter = ex.ESPLetter()
	})
	if err != nil {
		e.log.Error("执行失败: %v", err)
		_ = state.SaveRecord(e.dir, intent)
		console.Blank()
		console.Line("  %s", console.C("err", "执行失败："+err.Error()))
		console.Line("  %s", console.C("dim", "已完成的部分已尝试回滚；详情见日志 "+e.runLog))
		return false
	}
	e.updateRecord(intent, func(r *state.RunRecord) {
		r.StageA = p.ModifiesConfig
		r.Deep = p.Deep
	})
	if err := state.SaveRecord(e.dir, intent); err != nil {
		e.log.Warn("写执行记录失败: %v", err)
	}

	after := e.collect()
	bad, pending := vbs.VerifyPlan(after, p)
	if letter := ex.ESPLetter(); letter != "" {
		bad = append(bad, "EFI 系统分区 "+letter+" 未能卸载（已记录，重启后运行本工具会重试）")
	}
	console.Blank()
	if len(bad) > 0 {
		e.log.Warn("回读校验未通过: %v", bad)
		console.Line("  %s", console.C("warn", "回读校验未达标："))
		for _, b := range bad {
			console.Line("    - %s", b)
		}
		console.Line("  %s", console.C("dim", "快照已保留，可直接还原或重试；详情见日志 "+e.runLog))
	} else {
		e.log.OK("回读校验通过：计划中的改动均已写入目标值")
		console.Line("  %s", console.C("ok", "配置已写入并通过回读校验。"))
	}
	for _, pn := range pending {
		console.Line("  %s", console.C("dim", "· 待重启确认："+pn))
	}
	e.printRebootAdvice(p.Deep)
	return len(bad) == 0
}

func (e *env) printRebootAdvice(deep bool) {
	console.Blank()
	console.Line("  需要重启才会生效：手动重启，或执行  shutdown /r /t 0")
	if deep {
		console.Line("  %s", console.C("warn", "深度阶段会在重启时进入固件确认界面，按屏幕提示确认（常见按键为 F3）。"))
		console.Line("  %s", console.C("warn", "该流程仅对 Credential Guard 有官方文档；内存完整性/VBS 的 UEFI 锁可能仍需在 BIOS 中关闭 Secure Boot。"))
	}
	console.Line("  重启后再运行一次本工具确认状态。")
	console.Line("  %s", console.C("dim", "注意：hypervisorlaunchtype=off 会让 Hyper-V / WSL2 / Docker / Windows 沙盒不可用，可用菜单 2 还原。"))
}

// ---------- 还原 ----------

func (e *env) loadRestoreTarget() (*state.Snapshot, vbs.ESPPlan, error) {
	snapPath := e.opts.restoreFrom
	if snapPath == "" {
		snapPath = state.LatestSnapshot(filepath.Join(e.dir, "snapshots"))
	}
	if snapPath == "" {
		return nil, vbs.ESPPlan{}, fmt.Errorf("没有可用的快照")
	}
	sn, err := state.LoadSnapshot(snapPath)
	if err != nil {
		return nil, vbs.ESPPlan{}, err
	}
	e.log.Info("使用快照: %s（kind=%s，创建于 %s）", snapPath, sn.Kind, sn.CreatedAt)

	rec := state.LoadRecord(e.dir)
	esp := vbs.ESPPlan{}
	if rec != nil && rec.SnapshotPath != "" && samePath(rec.SnapshotPath, snapPath) {
		esp = vbs.ESPPlan{Known: rec.ESPFileCreated || rec.ESPBackup != "",
			Created: rec.ESPFileCreated, Backup: rec.ESPBackup}
		if esp.Backup != "" {
			if err := validateBackup(e.dir, esp.Backup); err != nil {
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
	abs, err := filepath.Abs(p)
	if err != nil {
		return err
	}
	root, err := filepath.Abs(filepath.Join(base, "backup"))
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("备份路径不在程序目录 backup\\ 下: %s", p)
	}
	st, err := os.Stat(abs)
	if err != nil {
		return err
	}
	if st.IsDir() {
		return fmt.Errorf("备份路径是目录: %s", p)
	}
	return nil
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
	if e.opts.dryRun {
		e.log.Info("dry-run：不执行任何改动")
		return exitOK
	}
	if !e.opts.yes {
		if !console.Confirm("确认按快照还原？") {
			e.log.Info("用户取消")
			return exitFailure
		}
	}

	// 还原前保存一份 pre-restore 快照；可用 --restore-from 指定它回退本次还原。
	if pre, err := state.NewSnapshot(s, state.KindPreRestore); err != nil {
		e.log.Warn("生成还原前快照失败（继续）: %v", err)
	} else if prePath, err := state.SaveSnapshot(filepath.Join(e.dir, "snapshots"), pre); err != nil {
		e.log.Warn("写还原前快照失败（继续）: %v", err)
	} else {
		e.log.Info("还原前状态已保存: %s", prePath)
	}

	ex := &vbs.Env{Log: e.log, BackupDir: filepath.Join(e.dir, "backup")}
	stopWatch := e.watchInterrupt(nil, ex)
	err = vbs.Execute(p, ex)
	stopWatch()
	if err != nil {
		e.log.Error("还原失败: %v", err)
		console.Line("  %s", console.C("err", "还原失败："+err.Error()))
		return exitFailure
	}

	// 还原成功后复位执行记录：下一次关闭会创建新的基线快照。
	// 若 ESP 未能卸载，保留盘符供下次启动清理。
	leftover := &state.RunRecord{ESPLetter: ex.ESPLetter()}
	if err := state.SaveRecord(e.dir, leftover); err != nil {
		e.log.Warn("复位执行记录失败: %v", err)
	}

	after := e.collect()
	bad, _ := vbs.VerifyPlan(after, p)
	if ex.ESPLetter() != "" {
		bad = append(bad, "EFI 系统分区 "+ex.ESPLetter()+" 未能卸载（已记录，重启后运行本工具会重试）")
	}
	e.log.OK("还原完成")
	console.Blank()
	console.Line("  %s", console.C("ok", "已按快照还原，需要重启才会生效。"))
	if len(bad) > 0 {
		e.log.Warn("还原后回读校验未通过: %v", bad)
		console.Line("  %s", console.C("warn", "还原后回读校验未达标："))
		for _, b := range bad {
			console.Line("    - %s", b)
		}
	}
	console.Line("  重启后请再运行一次本工具确认状态。")
	if len(bad) > 0 {
		return exitFailure
	}
	return exitOK
}

// ---------- 单次模式 ----------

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
				"log":       e.runLog,
				"privilege": e.priv.String(),
			})
			fmt.Println(string(b))
		} else {
			fmt.Fprintln(os.Stderr, "状态采集失败:", errText)
			fmt.Fprintln(os.Stderr, "权限:", e.priv.String())
			fmt.Fprintln(os.Stderr, "提示：需要以完整提升的管理员令牌运行；沙箱/低完整性终端无法访问启动配置。")
			fmt.Fprintln(os.Stderr, "可运行 --diag 输出令牌与 bcdedit 诊断信息（排障用）。")
			fmt.Fprintln(os.Stderr, "详见日志:", e.runLog)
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
	console.Line("  日志: %s", e.runLog)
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
		return exitOK
	}

	rec := state.LoadRecord(e.dir)
	p := vbs.PlanDisable(s, rec, e.opts.deep)
	fmt.Println("[计划] 关闭 VBS（dry-run，不执行）")
	e.printPlan(p)
	return exitOK
}

func (e *env) runRestoreAction() int { return e.doRestore() }

func (e *env) runDisableAction() int {
	if e.doDisable() {
		return exitOK
	}
	return exitFailure
}

// ---------- 菜单 ----------

func (e *env) menu() int {
	var s *state.State
	for {
		if s == nil {
			s = e.collect()
		}
		console.Blank()
		console.Line("%s", console.C("head", "VbsSwitch "+appVer+"  ·  仅关闭/还原 VBS 与内存完整性"))
		console.Line("%s", strings.Repeat("=", 74))
		if s != nil {
			e.printState(s)
		} else {
			console.Line("  %s", console.C("err", "状态采集失败，请查看日志"))
			e.printCollectHint()
		}
		last := state.LatestSnapshot(filepath.Join(e.dir, "snapshots"))
		if last != "" {
			console.Line("  上次快照    %s", filepath.Base(last))
		} else {
			console.Line("  上次快照    <无>")
		}
		console.Line("  日志        %s", e.runLog)
		console.Rule(74)
		console.Line("  1) 关闭 VBS / 内存完整性")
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
			e.doDisable()
			console.Pause("按回车返回菜单……")
			s = e.cached
		case "2":
			s = nil
			e.doRestore()
			console.Pause("按回车返回菜单……")
			s = e.cached
		case "3", "q", "exit":
			e.log.Info("用户退出")
			console.Line("日志已保存: %s", e.runLog)
			return exitOK
		case "":
			console.Line("%s", console.C("warn", "没有输入，请输入 1、2 或 3。"))
		default:
			console.Line("%s", console.C("warn", "无效输入，请输入 1、2 或 3。"))
		}
	}
}
