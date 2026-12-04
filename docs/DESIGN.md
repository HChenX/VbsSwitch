# 设计说明

记录当前实现的状态判定、写入范围、关闭与还原流程、快照/中断处理以及官方依据。使用方式与命令见 [README.md](../README.md)。

## 1. 范围与安全模型

- VBS（基于虚拟化的安全性）依赖 Windows hypervisor，安全内核运行在 VTL1（虚拟信任级别 1）。
- 内存完整性（HVCI）、凭据保护（Credential Guard）、Secure Launch 都是 VBS 之上的场景，不是 VBS 本身。
- 关闭 VBS：关闭这些场景的开关、关闭 VBS 总开关、关闭 hypervisor 启动类型；带 UEFI 锁时再处理固件持久化配置。
- 不修改 Windows 可选功能、Secure Boot、TPM、BitLocker；不自动重启。
- 写入范围只包含第 3 节的注册表值、BCD 元素与 ESP 上的 SecConfig.efi；不接受用户提供的键路径或命令。

## 2. 状态判定

| 值 | 含义 | 来源 |
|---|---|---|
| VirtualizationBasedSecurityStatus | 0=未启用 1=已配置未运行 2=运行中 | Win32_DeviceGuard（WMI，Windows 管理规范） |
| SecurityServicesRunning / Configured | 1=Credential Guard，2=HVCI，3=Secure Launch，4=SMM Firmware Measurement，5/6=Kernel-mode Hardware-enforced Stack Protection，7=Hypervisor-Enforced Paging Translation | 同上 |
| DeviceGuard\EnableVirtualizationBasedSecurity | 0/1，VBS 总开关 | 注册表 |
| DeviceGuard\Locked | 0/1，VBS 根键是否带 UEFI 锁 | 注册表 |
| HVCI\Enabled / Locked | 0/1，内存完整性开关 / UEFI 锁 | 注册表 |
| CredentialGuard\Enabled | 未文档化场景键，补充检测；开启时写 0（补充措施） | 注册表 |
| Control\Lsa\LsaCfgFlags | 0=关，1=带 UEFI 锁，2=无锁，3=未配置 | 注册表 |
| 策略 LsaCfgFlags | 同上 | 注册表 |
| 策略 HypervisorEnforcedCodeIntegrity | 0=关，1=带 UEFI 锁，2=无锁，3=未配置 | 注册表 |
| 策略 EnableVirtualizationBasedSecurity | 0=关，1=启用 | 注册表 |
| hypervisorlaunchtype / vsmlaunchtype | Off / Auto | BCD `{current}` |

判定规则：

- 运行态以 WMI 运行位为准；配置态以注册表为准，只有注册表值缺失时才回退到运行位（应对默认启用）。
- “已配置”包括 VBSStatus=1、本地 VBS 总开关=1、WMI 已配置场景非空（任一大于 0 的服务位）。已配置状态也要处理，因为重启或策略刷新后可能恢复运行。
- 策略值按官方 ADMX（组策略管理模板）枚举解释：EnableVirtualizationBasedSecurity 的 1 为启用、0 为关闭；HypervisorEnforcedCodeIntegrity 与 LsaCfgFlags 的 1/2 为启用（带锁/无锁）、0 为关闭、3 为未配置。未配置值不写入；未知取值跳过并提示。
- 三类 UEFI 锁分别判定：凭据保护（LsaCfgFlags=1）、内存完整性（HVCI\Locked=1 或策略 HypervisorEnforcedCodeIntegrity=1）、VBS 根锁（DeviceGuard\Locked=1）。
- 任一影响判定的读取失败都中止状态采集：固件类型、安全启动、系统版本/build、待重启状态、注册表白名单、BCD 当前项/bootmgr/SecConfig 均如此，不把“读不到”写成“不存在”。
- WMI 查询使用 System32 下 Windows PowerShell 的绝对路径执行，20 秒超时；失败时降级为注册表推断，状态中标注“(推断)”。
- 快照或执行记录不可读/损坏时，修改类操作与 `--dry-run` 中止（`--dry-run` 需要读取执行记录）；`--check` 仍可查看状态，错误写入日志，不静默当成“没有记录”。

## 3. 写入白名单

| 键 | 值 | 写入条件 |
|---|---|---|
| 策略 DeviceGuard | EnableVirtualizationBasedSecurity | 值为 1 时写 0 |
| 策略 DeviceGuard | HypervisorEnforcedCodeIntegrity | 值为 1 或 2 时写 0 |
| 策略 DeviceGuard | LsaCfgFlags | 值为 1 或 2 时写 0 |
| DeviceGuard | EnableVirtualizationBasedSecurity | 需要关闭 VBS 时写 0 |
| DeviceGuard\Scenarios\HypervisorEnforcedCodeIntegrity | Enabled | 内存完整性启用或运行时写 0 |
| DeviceGuard\Scenarios\CredentialGuard | Enabled | 该未文档化场景键开启时写 0（补充措施） |
| Control\Lsa | LsaCfgFlags | 凭据保护启用时显式写 0 |
| BCD `{current}` | hypervisorlaunchtype | 非 off 或未设置时设为 off |
| BCD `{current}` | vsmlaunchtype | 原本存在且非 off 时设为 off |
| BCD SecConfig 条目 | path/device/loadoptions/bootsequence | 深度阶段按需写入 |
| ESP | SecConfig.efi | 深度阶段复制/备份/还原/删除 |

只读诊断值（DeviceGuard\RequirePlatformSecurityFeatures、DeviceGuard\Locked、DeviceGuard\WasEnabledBy、HVCI\Locked、HVCI\WasEnabledBy、HVCI\HVCIMATRequired、KernelShadowStacks\Enabled，以及策略键下的 RequirePlatformSecurityFeatures、ConfigureSystemGuardLaunch、ConfigureKernelShadowStacksLaunch、HVCIMATRequired、MachineIdentityIsolation）仅用于 `--check --json` 诊断输出，不参与写入和还原。

策略值不写的理由：

- ConfigureSystemGuardLaunch、ConfigureKernelShadowStacksLaunch 的 0 表示“未配置/未托管”，0 不代表关闭。
- MachineIdentityIsolation 的 0 是官方定义的 Disabled，但关闭本工具目标不需要改它；它属于凭据保护的子特性，保持只读。
- 未配置值（3）不是开关状态，不应改写。
- 本地 `DeviceGuard\EnableVirtualizationBasedSecurity` 的 0/1 语义与官方策略/ADMX 的关闭语义一致；官方文档对该本地键只给出启用示例，写 0 属工具推断。

## 4. 关闭流程

1. 采集状态，读取执行记录与可复用基线快照。
2. 计算计划（纯函数），只生成“尚未满足”的步骤；已有基线与待重启深度阶段会改变计划。计划为空时区分三种情况：已关闭、等待深度阶段重启确认、仍有目标未达成但无法生成改动（后者以退出码 1 结束）。
3. 打印计划并确认。
4. 需要修改配置且没有可复用基线时创建 pre-disable 基线快照，写后回读校验。
5. 写执行记录（InProgress），顺序执行计划；每一步写后回读。
6. 失败时先撤销失败步骤的部分写入，再逆序回滚已完成步骤，卸载 ESP，并把回滚失败项输出到控制台与日志。
7. 成功后更新执行记录（StageA/Deep），回读校验计划中的全部步骤；未达标时以退出码 1 结束。
8. 提示重启；仅清理遗留项的运行不提示重启。

深度阶段触发条件：

- 检测到任一类 UEFI 锁；
- 上一轮常规阶段或深度阶段已完成、已重启，VBS 仍在运行（自动升级/重试）；
- 显式 `--deep`。

其它规则：

- 不需要进入深度阶段时，只有执行记录表明深度阶段已写入（Deep=true）、尚未重启，且 {bootmgr} bootsequence 仍指向 SecConfig 时，才保留引导项；固件消费掉 bootsequence 后残留的 SecConfig 条目按遗留项清理。后续常规重试即使失败也不能抹掉 Deep 标记。
- 重启判定见 §6（BootId 优先，bootsequence 是最终标志）；bootsequence 仍指向 SecConfig 才保留引导项。
- 非 UEFI 固件不执行深度阶段，但仍清理遗留引导项并提示进 BIOS。

## 5. 深度阶段

顺序（不可调换）：挂载 ESP → 备份原有 SecConfig.efi（计划中始终包含；执行器在记录表明原文件不存在或已有可用备份时跳过，否则重新备份）→ 复制系统 SecConfig.efi → 创建 SecConfig 引导项（仅当不存在）→ 写 path/device/loadoptions（值已一致时跳过）→ 最后写 bootsequence（已一致时跳过）→ 卸载 ESP。

约束：

1. 先复制文件，否则 bootsequence 指向不存在的引导程序。
2. 不删除旧引导项：不存在才创建，存在则改写字段。
3. bootsequence 最后写；前面任何一步失败都不会留下指向半成品的启动序列。
4. device 使用当次挂载的 ESP 盘符；盘符不能跨时间复用。
5. 复制前比较内容，一致时跳过；执行记录声称原文件存在且有备份时，先确认备份位于 backup\ 下、是普通文件且非空，否则重新备份；记录声称原文件不存在时无需备份。
6. 任一步失败逆序回滚；ESP 复制有专门回滚（还原备份或删除新文件）；失败步骤自身的部分写入也会尝试撤销。
7. Ctrl+C 中断时卸载 ESP 并落盘执行记录。

## 6. 快照与执行记录

- 快照包含 schema、创建时间、kind、主机 build、注册表值与 BCD 状态。
- 写入使用同目录临时文件 + fsync + rename；临时文件名随机，进程内写操作串行化。
- 文件名 `snapshot-YYYYMMDD-HHmmss-kind.json`，同秒重名时在 kind 前追加序号（同时兼容旧命名中序号在 kind 后的文件）；默认还原选择时间最新的一份 pre-disable，同秒按序号取最新。
- 最新快照损坏或目录不可读时返回错误，不回退到更旧快照。
- 快照校验：版本、kind、创建时间格式、BCD 必需键（{current} 的 hypervisorlaunchtype/vsmlaunchtype、{bootmgr} 的 bootsequence）、值存在时不得为空、注册表项唯一且覆盖全部可还原目标、存在值必须带有对应类型的数据、SecConfig 存在时必须记录非空 path 且已标记存在的字段不得为空。
- 注册表值保留原始类型与数据（DWORD/字符串/二进制）；字符串按解析后的 UTF-16 值写回，二进制保留原始字节。
- SecConfig 字段记录“是否存在”，还原时可对关闭前不存在的字段执行删除。
- 执行记录包含 schema、更新时间、系统运行时长、BootId、StageA/Deep、InProgress/Completed、快照路径、ESP 原始状态（含卷序列号）。
- 重启判定优先比较 BootId（官方文档说明该计数在每次成功启动时递增）；BootId 相同但运行时长变小仍判为重启。BootId 不可读时回退到运行时长/记录时间。快速启动/混合关机可能不递增 BootId，此时依赖运行时长与 bootsequence；回退路径受墙钟跳变影响，不能声称完全不受墙钟影响。
- SchemaVersion=1 同时兼容旧字段：RegType=0 时按 Type/数据推断，SecEntry.*Set=nil 时按值非空推断；新增不兼容字段必须提升版本。
- 执行记录不存在 → 视为首次运行；存在但不可读/损坏/版本不符/更新时间无效 → 中止操作，不重建基线。
- 基线快照在还原成功前不会被后续关闭覆盖；还原成功后复位执行记录。

## 7. 还原语义

- 默认使用最新一份 pre-disable 快照；没有快照或最新快照损坏时拒绝还原。
- 只处理白名单中的注册表值；`exists:false` 表示删除。
- 还原项带撤销项：注册表按原类型/原值写回，BCD 按原值写回，删除 SecConfig 条目时带“重建条目 + 字段”撤销序列。
- 需要重建条目时：注册表 → BCD hypervisor/vsm → 挂载 ESP（需要时）→ 建条目并写字段 → 还原 ESP 文件 → 写 bootsequence → 卸载 ESP。
- 需要删除条目时：注册表 → BCD hypervisor/vsm → 挂载 ESP（需要时）→ 清 bootsequence → 删条目 → 删除/还原 ESP 文件 → 卸载 ESP。两条路径都不会留下悬空引用。
- device 字段使用当次挂载的 ESP 盘符；非 UEFI 固件只能按快照原值写回并提示。
- 快照自身 bootsequence 指向不存在的 SecConfig 条目时，不写回该引用，改为清除并提示。
- 用 `--restore-from` 指定与执行记录不匹配的旧快照时，ESP 原始状态不可用，工具不处理 ESP 文件；默认选择的最新快照与记录不匹配时同样如此。
- ESP 文件：本工具创建的删除；有备份的从 backup\ 还原；备份路径必须在程序目录 backup\ 下，否则拒绝还原。
- 还原前保存 pre-restore 快照；保存失败会中止还原。还原期间中断会落盘执行记录与 ESP 状态。
- 还原失败时保留执行记录（Completed=false），避免下一次关闭误判“上一轮已生效”；还原成功后复位执行记录。

## 8. 中断、单实例与错误处理

- 单实例：修改系统的操作使用 Global\VbsSwitch.Run 互斥体；同名对象存在但当前令牌无权打开时视为“其他用户会话正在运行”并退出 4；其它创建失败才退回 Local\VbsSwitch.Run。只读命令不占用互斥体。检测到已有实例时同时写 stderr 并弹出消息框，避免双击启动的第二实例无提示退出。
- 退出暂停：用 GetConsoleProcessList 判断控制台是否只属于当前进程。仅当窗口会随进程退出而关闭时（带参数或失败退出）等待回车；从 cmd/PowerShell/Windows Terminal 启动时控制台属于 shell，不暂停。`--check --json` 不暂停，避免提示污染 stdout。提权子进程由父进程通过内部参数 --pause-on-exit 决定是否暂停。
- Ctrl+C：除提权等待等极短窗口外，整个运行期都安装中断处理；执行阶段会卸载 ESP、落盘执行记录，随后恢复控制台并以 130 退出。提权等待期间中断只结束当前窗口，提权窗口可能继续运行。
- 回读校验：按计划步骤逐项核对；采集失败时判定为校验失败；ESP 步骤由执行器逐步校验，未卸载的 ESP 会作为未达标项报告。
- SecConfig 的 device 在 ESP 挂载时写为 partition=X:；卸载后 bcdedit 会把同一分区回读为 partition=\Device\HarddiskVolumeN。校验按“盘符与卷设备路径表示同一分区”处理，但两个不同盘符或两个不同设备路径仍判为不一致。
- 状态采集失败、BCD 读取失败、注册表读取失败、快照/执行记录不可用都会显式报错并以非 0 退出。退出码：执行/校验失败、计划为空但目标未达成 为 1；参数（含冲突组合）、所需快照或执行记录不可用为 2；权限不足为 3；单实例冲突为 4；中断为 130。
- 权限检测：读取令牌提升状态与完整性级别；已提升且完整性 >= High 视为充足。Low 会话在父进程非 High 时警告后继续，父进程 High 时提示文件完整性标签问题并退出 3。
- 提权：ShellExecuteExW(runas) 等待子进程并透传退出码；提权前把 --log/--restore-from 转为绝对路径，并附加 --elevated 防止重复提权。
- `--check --json` 的运行时状态/权限错误统一输出 `{"error","log","privilege"}` JSON 对象；参数解析和帮助错误仍为普通文本。
- `--diag` 只读；bcdedit 读取失败时返回 1。

## 9. bcdedit 行为约束

- /enum 一个不存在的 GUID 返回 0、输出中没有该 GUID → 存在性以输出内容判断。
- /delete 不存在的 GUID、/deletevalue 不存在的元素返回非 0 → 删除容忍“本来就不存在”，失败后回读复核。
- 输出本地化；本工具使用的字段名（path/device/loadoptions/bootsequence 等）是英文 ASCII。解析时丢弃分隔线前的本地化标题与非 ASCII 键名。
- 读取失败（超时、访问被拒、存储损坏）返回错误并附带 stderr，不当作不存在。
- bcdedit/mountvol 使用 System32 下的绝对路径执行，不使用裸命令名。

以上行为经本机 Windows 11 build 26300 实际运行验证，官方 BCDEdit 文档未规定退出码/输出格式细节。

官方示例顺序为 path → bootsequence → loadoptions → device；本工具调整为 path → device → loadoptions → bootsequence，最后写 bootsequence 回滚更安全。path/device/bootsequence 的目标值相同；loadoptions 额外加入 DISABLE-VBS（社区实践），与官方只写 DISABLE-LSA-ISO 不同。

## 10. 安全设计

- 写入白名单：注册表、BCD、ESP 路径全部来自计划常量。
- 系统程序与系统文件使用系统目录绝对路径；不依赖 WINDIR/PATH。
- ESP 挂载后校验 FAT/FAT32 与 EFI 目录；执行记录同时保存卷序列号。清理残留挂载前校验盘符、卷序列号与 FAT/EFI 目录；旧记录没有卷序列号时回退到盘符/卷类型校验，仍存在盘符复用风险。
- ESP 备份路径必须位于程序目录 backup\ 下；disable、还原和回滚路径复用同一校验；复制使用临时文件 + fsync + 大小校验后替换，替换失败保留原文件。
- 状态文件原子写入，临时文件名随机；启动时只清理本工具生成的临时文件名，不按 `.tmp-` 子串删除用户文件。
- 执行前写 InProgress；成功标记 Completed；中断/失败保留已落盘的 ESP 状态。
- 低完整性进程构建的 exe 会带 Low 完整性标签；Windows 按“令牌与文件标签取较低者”确定进程完整性。修复方式：用 High 进程重新构建/复制出新的 exe（继承 High 标签），或 `icacls <exe> /setintegritylevel High`（需 SeRelabelPrivilege）；设为 Medium 会把进程上限压到 Medium，不满足要求。
- 不自动重启，只打印建议命令。

## 11. 官方依据

| 声明 | 官方状态 | 依据 |
|---|---|---|
| 凭据保护依赖 VBS | 有依据 | Credential Guard overview |
| VBS 使用 Windows hypervisor、安全内核运行在 VTL1（虚拟信任级别 1） | 有依据（VSM/虚拟安全模式见 BCDEdit /set 的 Virtual Secure Mode 节） | Virtualization-based security；BCDEdit /set |
| HVCI/凭据保护/Secure Launch 是 VBS 之上的场景 | 有依据 | SecurityServicesRunning/Configured 表 |
| VirtualizationBasedSecurityStatus 0/1/2 | 有依据 | Enable memory integrity（Win32_DeviceGuard 节） |
| SecurityServicesRunning/Configured：1=凭据保护、2=HVCI、3=Secure Launch | 有依据 | Enable memory integrity |
| 删除注册表值可能关不掉凭据保护，必须写 0 | 有依据 | Configure Credential Guard |
| LsaCfgFlags 0=关、1=带 UEFI 锁、2=无锁 | 有依据 | Configure Credential Guard；本机 ADMX 一致 |
| 策略 EnableVirtualizationBasedSecurity 0=关、1=启用 | 有依据 | Policy CSP - DeviceGuard；本机 ADMX |
| 本地 DeviceGuard\EnableVirtualizationBasedSecurity 写 0 关闭 | 部分依据（官方对该本地键只给启用示例；写 0 属推断） | Enable memory integrity；Policy CSP - DeviceGuard |
| 策略 HypervisorEnforcedCodeIntegrity / LsaCfgFlags 0/1/2/3 语义 | 有依据 | Policy CSP - VirtualizationBasedTechnology / DeviceGuard；本机 ADMX |
| 内存完整性场景键 Enabled=0 的 Windows RE 恢复写法 | 有依据 | Enable memory integrity |
| 设备保护 Locked 值表示是否带 UEFI 锁 | 有依据 | Enable memory integrity |
| SecConfig 流程、GUID {0cb3b571-2f2e-4343-a879-d86a476d7215}、DebugTool、\EFI\Microsoft\Boot\SecConfig.efi、DISABLE-LSA-ISO、bootsequence | 有依据 | Configure Credential Guard（UEFI 锁章节）；mountvol |
| BCD device 盘符可能变化，写前需重新核对 | 部分依据（官方要求用 diskpart 确认系统分区，盘符变化属推断） | BCD system store settings for UEFI |
| 重启后需要人工在固件界面确认 | 有依据（官方只说 function key） | Configure Credential Guard |
| 内存完整性带 UEFI 锁时官方要求关闭 Secure Boot | 有依据（仅内存完整性） | Enable memory integrity |
| hypervisorlaunchtype / vsmlaunchtype 取值 Off/Auto | 有依据 | BCDEdit /set |
| 凭据保护在 Windows 11 22H2+/Server 2025 可能默认启用 | 有依据 | Credential Guard overview |
| 内存完整性在 Windows 11 干净安装上默认开启；App Control 策略可钉住 | 有依据 | OEM HVCI enablement；Enable memory integrity |
| BootId 在每次成功启动时递增，可用于判断是否重启 | 有依据 | Enable memory integrity（PrefetchParameters\BootId） |
| 进程完整性取令牌与文件标签较低者；icacls 修改标签需 SeRelabelPrivilege | 有依据 | Mandatory Integrity Control；icacls；Privilege constants |
| UEFI 锁设置持久化在固件变量中（变量名官方未公开） | 有依据 | Configure Credential Guard |
| 官方参考链接 | 有依据 | 见第 12 节 |

明确不属于官方文档的内容：`DISABLE-VBS`、F3 确认键、固件变量名 VbsPolicy、Scenarios\CredentialGuard\Enabled 键。VBS 根锁（DeviceGuard\Locked=1）没有官方关闭路径，深度阶段只是尽力尝试。

## 12. 官方参考

- [Configure Credential Guard](https://learn.microsoft.com/en-us/windows/security/identity-protection/credential-guard/configure?tabs=reg)
- [Credential Guard overview](https://learn.microsoft.com/en-us/windows/security/identity-protection/credential-guard/credential-guard)
- [Enable memory integrity](https://learn.microsoft.com/en-us/windows/security/hardware-security/enable-virtualization-based-protection-of-code-integrity)
- [Virtualization-based security](https://learn.microsoft.com/en-us/windows/security/hardware-security/virtualization-based-security)
- [Policy CSP - DeviceGuard](https://learn.microsoft.com/en-us/windows/client-management/mdm/policy-csp-deviceguard)
- [Policy CSP - VirtualizationBasedTechnology](https://learn.microsoft.com/en-us/windows/client-management/mdm/policy-csp-virtualizationbasedtechnology)
- [BCDEdit /set](https://learn.microsoft.com/en-us/windows-hardware/drivers/devtest/bcdedit--set)
- [BCD system store settings for UEFI](https://learn.microsoft.com/en-us/windows-hardware/manufacture/desktop/bcd-system-store-settings-for-uefi)
- [mountvol](https://learn.microsoft.com/en-us/windows-server/administration/windows-commands/mountvol)
- [Mandatory Integrity Control](https://learn.microsoft.com/en-us/windows/win32/secauthz/mandatory-integrity-control)
- [icacls](https://learn.microsoft.com/en-us/windows-server/administration/windows-commands/icacls)
- [Privilege constants](https://learn.microsoft.com/en-us/windows/win32/secauthz/privilege-constants)
- [OEM HVCI enablement](https://learn.microsoft.com/en-us/windows-hardware/design/device-experiences/oem-hvci-enablement)

## 13. 技术限制

- 代码不按 Windows 版本拒绝运行；设计与测试范围是 x64 Windows 10/11。
- UEFI 锁持久化在固件变量中，工具不能直接读写；深度阶段对内存完整性/VBS 的 UEFI 锁可能无效（官方路径见 §11），且可能清除固件中的 VBS/CG 持久化策略。快照不包含固件变量，还原无法恢复该策略。
- bcdedit 的退出码/本地化输出规则没有官方文档，解析基于本机实测（Windows 11 build 26300）。
