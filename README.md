# VbsSwitch

关闭 / 还原 Windows 的 VBS（基于虚拟化的安全性）、内存完整性（HVCI）与凭据保护（Credential Guard）。按当前状态计算最小改动，关闭前写基线快照，可据此还原。凭据保护依赖 VBS，关闭 VBS 时会一并处理。

设计与官方依据见 [docs/DESIGN.md](docs/DESIGN.md)。

> 会修改注册表与启动配置（BCD）；UEFI 锁场景还会写 EFI 系统分区（ESP）并安排一次固件确认。执行前请创建系统还原点。

## 它改什么

**常规阶段**只写入需要处理的项（完整条件见 [DESIGN §3](docs/DESIGN.md)）：

| 目标 | 动作 |
|---|---|
| 策略键 `SOFTWARE\Policies\Microsoft\Windows\DeviceGuard` | 值为启用时写 0；0 与未配置值保持不动 |
| `DeviceGuard` 本地开关、内存完整性/凭据保护场景键 | 需要关闭时写 0 |
| BCD `{current}` `hypervisorlaunchtype` / `vsmlaunchtype` | 需要时设为 off |
| 遗留 SecConfig 引导项 / 悬空 bootsequence | 清理；上一轮深度阶段待重启确认时保留 |

**深度阶段**在检测到 UEFI 锁、上一轮常规/深度阶段完成后重启仍运行（自动重试）、或指定 `--deep` 时执行；上一轮深度阶段已完成但尚未重启确认时保留引导项。ESP 挂载到空闲盘符，命令中的盘符取当次挂载结果：

```
mountvol <空闲盘符>: /s
（先备份 ESP 上已有的 SecConfig.efi；执行记录里有可用备份时跳过）
copy %SystemRoot%\System32\SecConfig.efi <盘符>:\EFI\Microsoft\Boot\SecConfig.efi
bcdedit /create {0cb3b571-2f2e-4343-a879-d86a476d7215} /d "DebugTool" /application osloader   （仅当不存在）
bcdedit /set {0cb3b571-2f2e-4343-a879-d86a476d7215} path "\EFI\Microsoft\Boot\SecConfig.efi"    （值已有且一致时跳过）
bcdedit /set {0cb3b571-2f2e-4343-a879-d86a476d7215} device partition=<盘符>:
bcdedit /set {0cb3b571-2f2e-4343-a879-d86a476d7215} loadoptions DISABLE-LSA-ISO,DISABLE-VBS   （值已有且一致时跳过）
bcdedit /set {bootmgr} bootsequence {0cb3b571-2f2e-4343-a879-d86a476d7215}   （已是该值则跳过）
mountvol <盘符>: /d
```

顺序固定：先复制文件、最后写 bootsequence；任一步失败会回滚已完成的步骤并卸载盘符。ESP 上的文件与系统文件一致时不重复复制。

**官方依据范围**：SecConfig 流程、固定 GUID、`DebugTool`、`DISABLE-LSA-ISO` 有 Microsoft 官方文档，官方只将其用于凭据保护的 UEFI 锁；`DISABLE-VBS`、固件确认按键属社区实践。内存完整性的官方路径是进入 UEFI BIOS 关闭 Secure Boot；VBS 根锁没有官方关闭路径。因此深度阶段对内存完整性/VBS 的 UEFI 锁属于尽力尝试，可能无效。逐项依据以及与官方示例的顺序差异见 [DESIGN §9、§11](docs/DESIGN.md)。

**不做的事**：不关闭 Windows 可选功能，不改 Secure Boot / TPM / BitLocker，不自动重启，不自动退出（交互菜单模式）。

**副作用**：`hypervisorlaunchtype=off` 会让 Hyper-V / WSL2 / Windows 沙盒及依赖 Hyper-V 的第三方软件不可用，可用还原恢复。

## 使用方法

1. 以管理员身份运行 `dist\VbsSwitch.exe`（未提权会自动请求提升）。程序需要完整提升的令牌（完整性级别 High）。由低完整性进程/沙箱构建出的 exe 会带 Low 完整性标签，Windows 按“令牌与文件标签取较低者”确定进程完整性，此时即使用管理员窗口启动也会被降为 Low，无法访问启动配置：请在普通管理员控制台重新构建或复制出新的 exe，或执行 `icacls "<exe>" /setintegritylevel High`（不要设为 Medium）。
2. 菜单：

```
1) 关闭 VBS / 内存完整性 / 凭据保护
2) 还原到关闭前的状态（基于快照）
3) 退出
```

3. 关闭流程：选择 1 → 打印计划 → 确认 → 写基线快照 → 执行 → 提示重启。重启后再运行一次工具，确认状态并清理遗留的 SecConfig 引导项。计划为空时：VBS 已关闭则提示无需操作；VBS 仍在运行/已配置但无法生成改动时以退出码 1 结束；若只是在等待上一轮深度阶段重启确认，则提示先重启，不清理引导项。
4. 还原流程：选择 2 → 确认 → 写还原前快照 → 执行 → 提示重启。还原后需要重启生效。

### 命令行参数

| 参数 | 作用 |
|---|---|
| `--check` | 只读取并打印当前状态（不能与 `--dry-run`、`--restore`、`--restore-from`、`--deep`、`--yes` 组合） |
| `--check --json` | 以 JSON 输出状态（需要管理员权限） |
| `--json` | 只能与 `--check` 一起使用；其它组合以退出码 2 结束（帮助请求除外） |
| `--dry-run` | 只打印计划，不执行任何改动（不能与 `--check` 组合） |
| `--dry-run --deep` | 打印包含深度阶段的关闭计划 |
| `--deep` | 强制启用深度阶段，只能用于关闭动作（菜单 1、`--yes` 或 `--dry-run` 关闭计划）；不能与 `--check` 或还原组合 |
| `--restore` | 按最新关闭前快照还原（配合 `--yes` 可无人值守；不能与 `--restore-from`、`--deep` 组合） |
| `--restore-from <文件>` | 指定快照还原（仍需确认；加 `--yes` 可无人值守；不能与 `--restore`、`--deep` 组合） |
| `--yes` | 跳过确认；不带其它动作参数时直接执行关闭（不能与 `--check` 组合） |
| `--log <文件>` | 指定日志路径 |
| `--diag` | 输出令牌与 bcdedit 诊断信息（只读；bcdedit 读取失败时退出码为 1） |
| `--version` | 打印版本 |

`--restore` 与 `--restore-from` 互斥；`--deep` 不能与还原组合；`--dry-run` 可与还原组合，用于查看还原计划；上述冲突组合以退出码 2 结束。

> 由资源管理器双击、快捷方式或“运行”对话框带参数启动时，程序判断控制台窗口属于自己，结束前会等待回车，避免窗口自动关闭；`--check --json` 例外，不追加提示，保证 stdout 是纯 JSON。从 cmd、PowerShell 或 Windows Terminal 启动时不额外等待，方便脚本/自动化。已有 VbsSwitch 实例在运行时，新的实例会显示消息框提示，而不再无提示退出。

不支持位置参数；传入多余参数时打印用法并以退出码 2 结束。非交互场景使用 `--check` / `--dry-run` / `--yes` / `--restore --yes`。

### 退出码

| 退出码 | 含义 |
|---|---|
| 0 | 成功 |
| 1 | 执行失败、状态采集失败、回读校验未通过、计划为空但 VBS 仍未关闭，或用户取消确认 |
| 2 | 参数或输入错误、所需快照或执行记录不可用、菜单 stdin 已关闭等 |
| 3 | 权限不足或提权失败（含 High 父进程 + Low 文件标签的场景） |
| 4 | 已有另一个实例在运行 |
| 130 | 被 Ctrl+C 中断 |

## 日志、快照与状态文件

程序目录下生成：

- `logs\vbs-YYYYMMDD-HHmmss.log`：除 `--version` / `--diag` / 参数错误外的运行会生成（`--check` / `--dry-run` 也生成）；权限与单实例检查失败发生在创建日志之前，不会生成日志。UTF-8 带 BOM，记录运行头、执行步骤与命令、错误；`--check` / `--dry-run` 还会记录采集到的状态，`--check --json` 与菜单首次展示不写状态。错误信息可能包含外部命令的 stderr 摘要。
- `snapshots\snapshot-<时间>-pre-disable.json`：关闭前基线快照，默认还原依据。基线只在首次关闭时创建，直到还原成功前不会被后续关闭覆盖。
- `snapshots\snapshot-<时间>-pre-restore.json`：还原前状态，可用 `--restore-from` 指定它回退本次还原。
- `runrecord.json`：执行进度、ESP 原始状态（含卷序列号）、启动标识、是否需要升级深度阶段。记录损坏或不可读时，修改系统的操作与 `--dry-run` 会中止（退出码 2），不会把它当作“没有记录”继续；`--check` 仍可查看状态，错误会写入日志。
- `backup\`：ESP 上原有 SecConfig.efi 的备份。

运行约束：

- 同一时间只允许一个实例执行会修改系统的操作；只读命令不占用该互斥体。
- Ctrl+C 会尽力恢复控制台并以 130 退出；执行阶段中断时会卸载 ESP 并落盘执行记录。
- 启动时只清理本工具自己留下的临时文件；非只读模式会卸载上次残留的 ESP 挂载（先校验盘符、卷序列号与 FAT/EFI 目录；旧记录没有卷序列号时回退到盘符/卷类型校验），只读模式只提示。
- 日志、快照与执行记录位于程序目录，请把程序放在管理员可控制、非低权限用户可写的目录。

## 还原语义

- 默认以最新关闭前快照为还原目标；找不到快照或最新快照损坏时拒绝还原。
- 只处理工具可能写过的注册表值；`exists:false` 表示删除，注册表按原类型/原值写回。
- 还原前写 `pre-restore` 快照，写失败会中止；还原成功后复位执行记录，下一次关闭创建新基线。
- 还原顺序、撤销/回滚、ESP 文件规则与 SecConfig device 字段的处理见 [DESIGN §7](docs/DESIGN.md)。

## 构建

需要 Windows 与 PowerShell 5.1+。未安装指定版本 Go 时，脚本会下载官方工具链到 `.toolchain\`（仅解压，不修改系统环境），并按官方 SHA256 校验。构建使用固定的 Go 版本与 `-trimpath -buildvcs=false`，同环境产物可复现。

```
powershell -ExecutionPolicy Bypass -File .\build.ps1          # 构建
powershell -ExecutionPolicy Bypass -File .\build.ps1 -Test    # 构建 + go vet + 单元测试
```

- `-SkipHashCheck`：跳过官方 SHA256 校验，仅在无法访问官方清单时使用。
- 下载镜像顺序：go.dev、golang.google.cn、mirrors.aliyun.com、dl.google.com。
- 产物：`dist\VbsSwitch.exe`（单文件，无运行时依赖）。
- 若 `dist\` 中已有带 High 完整性标签的旧产物，低完整性会话无法覆盖；脚本会提示改在普通管理员控制台重新构建。

## 目录

```
build.ps1              构建脚本（获取并校验 Go 工具链）
go.mod                 module vbsswitch（零第三方依赖）
cmd/vbsswitch/         入口、参数、菜单、中断与退出码
internal/winapi/       注册表 / 提权 / 控制台 / 子进程 / 代码页 / 互斥体 / 卷信息
internal/bcd/          bcdedit 封装与解析
internal/state/        状态采集、快照、执行记录、注册表值编解码
internal/vbs/          计划（纯函数）、执行（含回滚）、ESP 操作、回读校验
internal/console/      控制台输出与交互
internal/logx/         日志
docs/DESIGN.md         设计与官方依据
```

## 已知限制

- 设计与测试范围：x64 的 Windows 10 / Windows 11（更早版本未验证，代码不会按版本拒绝运行）。
- UEFI 锁：凭据保护有官方 SecConfig 流程；内存完整性带 UEFI 锁时官方要求进入 BIOS 关闭 Secure Boot；VBS 根锁没有官方关闭路径，深度阶段可能无效。
- `DISABLE-VBS`、固件确认按键（社区常见 F3）、固件变量名（社区称 VbsPolicy）属于社区实践，不是官方文档内容。
- `Scenarios\CredentialGuard\Enabled` 是未文档化场景键，只作为补充检测/关闭；官方禁用凭据保护的依据是 `LsaCfgFlags=0`。
- 策略 `HypervisorEnforcedCodeIntegrity` / `LsaCfgFlags` 的 3（未配置）不会被写 0；策略值不在各自语义内时工具会跳过并提示。
- 内存完整性被 WDAC（Windows Defender 应用程序控制）/App Control 策略或默认启用钉住时，写 0 后重启仍可能被拉回，工具会报回读校验未通过。
- 基线快照固定为首次关闭前状态，直到还原成功；期间的其它系统改动也会在还原时回退。
- 程序目录中的 runrecord、快照与 backup 由管理员权限进程读写；请放在管理员可控制、非低权限用户可写的目录。
- 管理员账户不等于可用权限：完整性为 Low 且父进程不是 High 时，工具警告后继续尝试；父进程为 High（例如从管理员窗口启动低完整性文件）时，工具提示文件完整性标签问题并以退出码 3 结束。采集失败时请从资源管理器右键“以管理员身份运行”，或使用普通管理员控制台。可用 `--diag` 查看令牌完整性 SID。
- 未签名 exe 可能触发 SmartScreen 提示，选择“仍要运行”即可。
- 是否真正关闭只能在重启后验证；工具只保证“已写入并回读一致，待重启确认”。
- UEFI 锁/策略持久化在固件变量中，工具无法直接读写；快照只包含注册表、BCD 与 ESP，不包含固件变量。
- 深度阶段通过 SecConfig 写 `DISABLE-VBS`，可能一并清除固件中的 VBS/CG 持久化策略。还原只能恢复 Windows 配置，无法恢复该固件状态；因此深度关闭并还原后，后续普通关闭可能直接生效、不再需要深度阶段。若需恢复原有安全锁定，请在 Windows 安全中心/UEFI BIOS 重新启用。
- WMI（Windows 管理规范）状态查询在个别机器上可能较慢；超时后降级为注册表推断，并在状态中标注“(推断)”。

## 许可

MIT，见 `LICENSE`。
