package bcd

import (
	"errors"
	"strings"
	"testing"
)

// 中文 Windows 上 bcdedit /enum /v 的输出结构（标题 -> 分隔线 -> 字段）。
const bootMgrFixture = `Windows 启动管理器
--------------------
标识符                  {bootmgr}
device                  partition=\Device\HarddiskVolume1
path                    \EFI\MICROSOFT\BOOT\BOOTMGFW.EFI
description             Windows Boot Manager
locale                  zh-CN
inherit                 {globalsettings}
bootsequence            {0cb3b571-2f2e-4343-a879-d86a476d7215}`

const currentFixture = `Windows 启动加载器
-------------------
标识符                  {current}
device                  partition=C:
path                    \WINDOWS\system32\winload.efi
description             Windows 11
locale                  zh-CN
hypervisorlaunchtype    off
vsmlaunchtype           Auto`

func TestParseCurrentEntry(t *testing.T) {
	m := parse(currentFixture)
	if got := m["hypervisorlaunchtype"]; got != "off" {
		t.Fatalf("hypervisorlaunchtype = %q, 期望 off", got)
	}
	if got := m["vsmlaunchtype"]; got != "Auto" {
		t.Fatalf("vsmlaunchtype = %q, 期望 Auto", got)
	}
	if got := m["path"]; got != `\WINDOWS\system32\winload.efi` {
		t.Fatalf("path = %q", got)
	}
	// 本地化键名（标识符）不应进入结果，保证不同语言下行为一致。
	if _, ok := m["标识符"]; ok {
		t.Fatalf("本地化键名不应被解析")
	}
}

func TestParseBootMgrEntry(t *testing.T) {
	m := parse(bootMgrFixture)
	if got := m["bootsequence"]; got != SecGUID {
		t.Fatalf("bootsequence = %q", got)
	}
	if _, ok := m["hypervisorlaunchtype"]; ok {
		t.Fatalf("bootmgr 不应有 hypervisorlaunchtype")
	}
}

func TestParseDropsLocalizedTitle(t *testing.T) {
	m := parse(bootMgrFixture)
	if _, ok := m["windows"]; ok {
		t.Fatalf("分隔线前的本地化标题不应被当作键")
	}
}

func TestParseEmpty(t *testing.T) {
	if m := parse(""); len(m) != 0 {
		t.Fatalf("空输入应返回空 map")
	}
	if m := parse("no-key-here"); len(m) != 0 {
		t.Fatalf("没有分隔符的行应被忽略")
	}
}

func withRunner(t *testing.T, fn func(args ...string) Result) {
	t.Helper()
	old := runner
	runner = fn
	t.Cleanup(func() { runner = old })
}

func TestEnumErrorKeepsStderr(t *testing.T) {
	withRunner(t, func(args ...string) Result {
		return Result{Stderr: "The boot configuration data store could not be opened. Access is denied.",
			ExitCode: 1, Err: errors.New("exit status 1")}
	})
	_, _, err := Enum("{current}")
	if err == nil {
		t.Fatalf("读取失败应返回错误")
	}
	if !strings.Contains(err.Error(), "Access is denied") {
		t.Fatalf("错误信息应包含 stderr 内容，实际: %v", err)
	}
}

func TestExistsReturnsErrorOnReadFailure(t *testing.T) {
	withRunner(t, func(args ...string) Result {
		return Result{ExitCode: 1, Err: errors.New("exit status 1"), Stderr: "Access is denied."}
	})
	if _, err := Exists(SecGUID); err == nil {
		t.Fatalf("读取失败时 Exists 必须返回错误，不能返回「不存在」")
	}
}

func TestDeleteToleratesMissingEntry(t *testing.T) {
	calledDelete := false
	withRunner(t, func(args ...string) Result {
		if len(args) > 0 && args[0] == "/delete" {
			calledDelete = true
		}
		return Result{Raw: "There are no matching objects"}
	})
	if err := Delete(SecGUID); err != nil {
		t.Fatalf("不存在的引导项应视为删除成功: %v", err)
	}
	if calledDelete {
		t.Fatalf("条目不存在时不应调用 /delete")
	}
}

func TestDeletePropagatesReadFailure(t *testing.T) {
	withRunner(t, func(args ...string) Result {
		return Result{ExitCode: 1, Err: errors.New("exit status 1"), Stderr: "Access is denied."}
	})
	if err := Delete(SecGUID); err == nil {
		t.Fatalf("读取失败不能被当成「已经不存在」")
	}
}

func TestDeleteValueToleratesMissingValue(t *testing.T) {
	withRunner(t, func(args ...string) Result {
		if len(args) > 0 && args[0] == "/deletevalue" {
			return Result{ExitCode: 1, Err: errors.New("exit status 1"), Stderr: "element not found"}
		}
		return Result{Raw: "Windows Boot Manager\n--------------------\nidentifier              {current}\nlocale                  zh-CN"}
	})
	if err := DeleteValue("{current}", "vsmlaunchtype"); err != nil {
		t.Fatalf("元素本来就不存在时应视为成功: %v", err)
	}
}

func TestDeleteValuePropagatesReadFailure(t *testing.T) {
	withRunner(t, func(args ...string) Result {
		if len(args) > 0 && args[0] == "/deletevalue" {
			return Result{ExitCode: 1, Err: errors.New("exit status 1")}
		}
		return Result{ExitCode: 1, Err: errors.New("exit status 1"), Stderr: "Access is denied."}
	})
	if err := DeleteValue("{current}", "vsmlaunchtype"); err == nil {
		t.Fatalf("复核读取失败时必须返回错误")
	}
}
