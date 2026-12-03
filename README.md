# VbsSwitch

关闭 / 还原 Windows 的 VBS（基于虚拟化的安全）与内存完整性（HVCI）。纯命令行，按真实状态做最小改动，基于快照还原。凭据保护（Credential Guard）依赖 VBS，关闭 VBS 时会一并处理。

设计与官方依据见 [docs/DESIGN.md](docs/DESIGN.md)。

> 会修改注册表与启动配置（BCD）；UEFI 锁场景还会写 EFI 系统分区并安排一次固件确认。执行前请创建系统还原点。

## 它改什么

**常规阶段**（只对需要处理的项写入）：

| 目标 | 动作 |
|---|---|
| 策略键 `SOFTWARE\Policies\Microsoft\Windows\DeviceGuard` 的 `EnableVirtualizationBasedSecurity` / `HypervisorEnforcedCodeIntegrity` / `LsaCfgFlags` | 值存在且非 0 时写 0 |
| `DeviceGuard\EnableVirtualizationBasedSecurity` | 写 0 |
| `Scenarios\HypervisorEnforcedCodeIntegrity\Enabled` | 内存完整性启用时写 0 |
| `Control\Lsa\LsaCfgFlags` | 凭据保护启用时写 0（官方要求显式 0，不能删除） |
| `Scenarios\CredentialGuard\Enabled` | 仅当该未文档化场景键已开启时写 0（补充措施） |
| BCD `{current}` `hypervisorlaunchtype` | 设为 off |
| BCD `{current}` `vsmlaunchtype` | 原本存在且非 off 时设为 off |
| 遗留 SecConfig 引导项 / 悬空 bootsequence | 清理 |

**深度阶段**（检测到 UEFI 锁、上一轮完成后重启 VBS 仍在运行、或指定 `--deep` 时）：

```
mountvol <空闲盘符>: /s
（ESP 上已有 SecConfig.efi 时先备份到 backup\）
copy %SystemRoot%\System32\SecConfig.efi <盘符>:\EFI\Microsoft\Boot\SecConfig.efi
bcdedit /create {0cb3b571-2f2e-4343-a879-d86a476d7215} /d "DebugTool" /application osloader   （仅当不存在）
bcdedit /set {0cb3b571-2f2e-4343-a879-d86a476d7215} path "\EFI\Microsoft\Boot\SecConfig.efi"
bcdedit /set {0cb3b571-2f2e-4343-a879-d86a476d7215} device partition=<盘符>:
bcdedit /set {0cb3b571-2f2e-4343-a879-d86a476d7215} loadoptions DISABLE-LSA-ISO,DISABLE-VBS
bcdedit /set {bootmgr} bootsequence {0cb3b571-...}
mountvol <盘符>: /d
```

顺序固定：先复制文件、最后写 bootsequence；任一步失败会回滚已完成的步骤并卸载盘符。

**官方依据范围**：上述流程、GUID、`DebugTool`、`DISABLE-LSA-ISO` 有 Microsoft 官方文档，但官方只将其用于 Credential Guard 的 UEFI 锁。内存完整性/VBS 的 UEFI 锁，官方建议进入 UEFI BIOS 关闭 Secure Boot 后处理；本工具的深度阶段对这类锁属于尽力尝试，可能无效。`DISABLE-VBS` 仅见社区实践。

**不做的事**：不关闭 Windows 可选功能，不改 Secure Boot / TPM / BitLocker，不自动重启，不自动退出（交互菜单模式）。

**副作用**：`hypervisorlaunchtype=off` 会让 Hyper-V / WSL2 / Docker / Windows 沙盒一起不可用，可用还原恢复。

## 使用方法

1. 右键 `dist\VbsSwitch.exe` 选择「以管理员身份运行」（未提权会自动请求提升）。程序要求**完整提升的管理员令牌**（完整性级别 High）；在沙箱/低完整性终端中运行会被 Windows 拒绝访问启动配置。

   **构建产物的完整性标签**：由低完整性进程/沙箱终端构建出的 exe 会带 Low 完整性标签，Windows 按「令牌与文件标签取较低者」确定进程完整性，因此即使从管理员窗口启动也会被降为 Low，导致无法访问 BCD。请用普通管理员控制台重新构建（新产物继承 High 标签），或在 High 控制台把 exe 复制成新文件后运行；也可尝试 `icacls "<exe路径>" /setintegritylevel High`。不要设为 Medium：进程上限会被压到 Medium。
2. 菜单：

```
1) 关闭 VBS / 内存完整性
2) 还原到关闭前的状态（基于快照）
3) 退出
```

3. 选择 1 会先打印计划，确认后自动写基线快照再执行；完成后需要手动重启。
4. 重启后再运行一次工具确认状态（同时清理遗留的 SecConfig 引导项）。
5. 需要恢复时选择 2，按快照还原后再重启。

### 命令行参数

| 参数 | 作用 |
|---|---|
| `--check` | 只读取并打印当前状态 |
| `--check --json` | 以 JSON 输出状态（需要管理员权限） |
| `--dry-run` | 只打印计划，不执行任何改动 |
| `--dry-run --deep` | 打印包含深度阶段的计划 |
| `--deep` | 强制执行深度阶段 |
| `--restore` | 按最新关闭前快照还原（配合 `--yes` 可无人值守） |
| `--restore-from <文件>` | 指定快照还原（单独使用即执行还原） |
| `--yes` | 跳过确认；不带其它动作参数时直接执行关闭 |
| `--log <文件>` | 指定日志路径 |
| `--diag` | 输出令牌与 bcdedit 诊断信息（排障用，不修改系统） |
| `--version` | 打印版本 |

非交互场景使用 `--check` / `--dry-run` / `--yes` / `--restore --yes`；只写 `--restore` 会因无法确认而取消。

### 退出码

| 退出码 | 含义 |
|---|---|
| 0 | 成功 |
| 1 | 执行失败、状态采集失败，或回读校验未通过 |
| 2 | 参数 / 输入错误（快照不可用、stdin 已关闭等） |
| 3 | 权限不足、提权失败，或当前会话为低完整性/受限终端 |
| 4 | 已有另一个实例在运行 |
| 130 | 被 Ctrl+C 中断（已卸载 ESP 并记录中断状态） |

## 日志、快照与状态文件

程序目录下生成：

- `logs\vbs-YYYYMMDD-HHmmss.log`：每次运行一份（同秒重名时追加序号），UTF-8 带 BOM，记录状态、计划、命令和错误；外部命令的原始输出不写入日志。
- `snapshots\snapshot-<时间>-pre-disable.json`：关闭前基线快照，还原的依据。基线只在首次关闭时创建，直到还原成功前不会被后续关闭覆盖。
- `snapshots\snapshot-<时间>-pre-restore.json`：还原前状态，可用 `--restore-from` 指定它回退本次还原。
- `runrecord.json`：执行进度、ESP 原始状态、是否需要升级深度阶段。
- `backup\`：ESP 上原有 SecConfig.efi 的备份。

运行约束：同一时间只允许一个实例执行操作；Ctrl+C 会卸载 ESP 并记录中断状态，下次启动会清理残留挂载。

## 还原语义

- 默认使用最新一份关闭前快照；没有快照时拒绝还原。
- 按「当前状态 → 快照」逐项求差，只处理工具可能写过的注册表值。
- `exists:false` 表示关闭前没有该值：还原时删除该值，而不是写默认值。
- 还原步骤带撤销项，失败时自动逆序回滚已完成步骤；先清 bootsequence 再删除引导项。
- 还原前写 `pre-restore` 快照；还原成功后复位执行记录，下一次关闭创建新基线。
- ESP 文件：关闭前不存在的删除；有备份的从 `backup\` 还原；备份不在程序目录 `backup\` 下时拒绝还原。
- 还原后需要重启生效。

## 构建

需要 Windows 与 PowerShell 5.1+。未安装可用的 Go 时，脚本会下载官方工具链到 `.toolchain\`（仅解压，不修改系统环境），默认按官方 SHA256 校验。

```
powershell -ExecutionPolicy Bypass -File .\build.ps1          # 构建
powershell -ExecutionPolicy Bypass -File .\build.ps1 -Test    # 构建 + go vet + 单元测试
```

- `-SkipHashCheck`：跳过官方 SHA256 校验，仅在无法访问官方清单时使用。
- 下载镜像顺序：go.dev、golang.google.cn、mirrors.aliyun.com、dl.google.com。
- 产物：`dist\VbsSwitch.exe`（单文件，无运行时依赖）。

## 目录

```
build.ps1              构建脚本（自动获取并校验 Go 工具链）
go.mod                 module vbsswitch（零第三方依赖）
cmd/vbsswitch/         入口、参数、菜单
internal/winapi/       注册表 / 提权 / 控制台 / 子进程 / 代码页 / 互斥体
internal/bcd/          bcdedit 封装与解析
internal/state/        状态采集、快照与执行记录
internal/vbs/          计划（纯函数）、执行（含回滚）、ESP 操作
internal/console/      控制台输出与交互
internal/logx/         日志
docs/DESIGN.md         设计与官方依据
```

## 已知限制

- 仅支持 x64 Windows 10 1809+ / Windows 11。
- `hypervisorlaunchtype=off` 会让 Hyper-V / WSL2 / Docker / Windows 沙盒不可用，这是关闭 VBS 的代价。
- UEFI 锁：Credential Guard 有官方 SecConfig 流程；内存完整性/VBS 的 UEFI 锁通常需要进入 UEFI BIOS 关闭 Secure Boot。
- `Scenarios\CredentialGuard\Enabled` 是未文档化的场景键，只作为补充检测/关闭；官方禁用 Credential Guard 的依据是 `LsaCfgFlags=0`。
- Credential Guard 在 Windows 11 22H2+/Server 2025 可能默认启用；检测到启用时工具会显式写 `LsaCfgFlags=0`。
- 内存完整性被 WDAC/App Control 策略或默认启用钉住时，写 0 后重启仍可能被拉回，工具会报回读校验未通过。
- 基线快照固定为首次关闭前的状态，直到还原成功；期间手工修改的系统设置在还原时也会一并回退。
- 用 `--restore-from` 指定旧快照时，如果执行记录已指向其他快照，ESP 原始状态不可用，工具不会处理 ESP 文件。
- 程序目录中的 runrecord、快照与 backup 会被管理员权限进程使用；请把程序放在管理员可控制、非低权限用户可写的目录。
- 管理员账户不等于可用权限：若终端处于低完整性（Low Integrity，例如某些沙箱/受限终端），工具会给出警告并继续尝试；若 bcdedit 读取失败，请从资源管理器右键「以管理员身份运行」，或使用普通管理员控制台。可用 `--diag` 查看当前令牌的完整性 SID。
- 由低完整性进程构建的 exe 会带 Low 完整性标签，Windows 会强制以 Low 权限运行；需在普通管理员控制台构建（产物为 High 标签），或在 High 控制台复制成新文件运行，或执行 `icacls "<exe路径>" /setintegritylevel High`。Medium 标签会把进程上限压到 Medium，工具会拒绝运行。
- 未签名 exe 可能触发 SmartScreen「无法识别的应用」提示，选择「仍要运行」即可，与权限问题无关。
- 是否真正关闭只能重启后验证；工具只保证「已写入并回读一致，待重启确认」。
- UEFI 锁配置持久化在固件变量中（官方未公开变量名，社区称 VbsPolicy），工具无法直接读写。
- WMI 状态查询在个别机器上可能较慢；超时后降级为注册表推断并在状态中标注「(推断)」。

## 许可

MIT，见 `LICENSE`。