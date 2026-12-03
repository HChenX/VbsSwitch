# 设计说明

记录当前实现的状态判定、写入范围、还原语义与官方依据。

## 1. VBS 与关闭方式

- VBS（基于虚拟化的安全）依赖 Windows 自带的 hypervisor，在 VTL1 中运行安全内核（VSM）。
- HVCI（内存完整性）、Credential Guard、Secure Launch 都是 VBS 之上的场景，不是 VBS 本身。
- 关闭 VBS = 关闭这些场景的开关 + 关闭 VBS 总开关 + 关闭 hypervisor 启动类型；带 UEFI 锁时还需要处理固件持久化配置。
- 关闭 Hyper-V 可选功能不会关闭 VBS；本工具不修改任何 Windows 可选功能。
- 删除注册表值不等于关闭：官方对 Credential Guard 明确「删除可能关不掉，必须写 0」（Configure Credential Guard）。
- UEFI 锁：官方为 Credential Guard 给出一条 SecConfig 流程；内存完整性带 UEFI 锁时，官方要求进入 UEFI BIOS 关闭 Secure Boot。

## 2. 状态判定

| 值 | 含义 | 来源 |
|---|---|---|
| VirtualizationBasedSecurityStatus | 0=未启用 1=已配置未运行 2=运行中 | Win32_DeviceGuard（WMI） |
| SecurityServicesRunning / Configured | 场景编号数组：1=Credential Guard，2=HVCI，3=Secure Launch | 同上 |
| DeviceGuard\EnableVirtualizationBasedSecurity | 0/1，VBS 总开关 | 注册表 |
| DeviceGuard\Locked | 0/1，VBS 是否带 UEFI 锁 | 注册表（官方文档示例） |
| HVCI\Enabled / Locked | 0/1，内存完整性开关 / UEFI 锁 | 注册表 |
| CredentialGuard\Enabled | 未文档化的场景键，仅用于检测 | 注册表 |
| Control\Lsa\LsaCfgFlags | 0=关，1=带 UEFI 锁，2=无锁 | 注册表 |
| 策略 LsaCfgFlags | 语义同上 | 注册表 |
| 策略 HypervisorEnforcedCodeIntegrity | 0=关（无 UEFI 锁时），1=带锁，2=无锁 | 注册表 |
| hypervisorlaunchtype / vsmlaunchtype | Off / Auto | BCD {current} |

判定原则：

- 运行态只看 WMI 运行位；配置态以注册表为准，只有注册表值缺失时才回退到运行位（应对默认启用）。
- 任一项读取失败都会中止状态采集，绝不把「读不到」记录成「不存在」。
- WMI 查询优先使用 pwsh 并设 20 秒超时；超时后降级为注册表推断，状态中标注「(推断)」。
- 「已配置」也算需要处理：策略下发、UEFI 锁、场景被配置为开启时，VBS 可能在重启或策略刷新后恢复运行。
- UEFI 锁分类保存为 Credential Guard / 内存完整性 / VBS 三类，用于区分官方依据与提示。

## 3. 注册表与策略白名单

写入集合：

| 键 | 值 | 角色 |
|---|---|---|
| DeviceGuard | EnableVirtualizationBasedSecurity | 写 0 |
| DeviceGuard\Scenarios\HypervisorEnforcedCodeIntegrity | Enabled | 写 0（启用时） |
| DeviceGuard\Scenarios\CredentialGuard | Enabled | 写 0（仅当已开启；未文档化场景键） |
| Control\Lsa | LsaCfgFlags | 写 0（凭据保护启用时） |
| 策略 DeviceGuard | EnableVirtualizationBasedSecurity / HypervisorEnforcedCodeIntegrity / LsaCfgFlags | 值存在且非 0 时写 0 |

只读诊断集合：DeviceGuard\RequirePlatformSecurityFeatures、DeviceGuard\Locked、DeviceGuard\WasEnabledBy、HVCI\Locked、HVCI\WasEnabledBy、HVCI\HVCIMATRequired、KernelShadowStacks\Enabled，以及策略键下的 RequirePlatformSecurityFeatures、ConfigureSystemGuardLaunch、ConfigureKernelShadowStacksLaunch、HVCIMATRequired、MachineIdentityIsolation。

还原只回退「写入集合」（WritableTargets）。只读诊断值在关闭后可能被系统改写，写回会制造假的 UEFI 锁或错误模式。

策略值写 0 的依据与边界：

- EnableVirtualizationBasedSecurity：官方策略 0 = 关闭 VBS。
- HypervisorEnforcedCodeIntegrity：官方 0 = 在无 UEFI 锁时关闭；带锁时仍需深度阶段。
- LsaCfgFlags：官方 0 = 关闭 Credential Guard（带/不带锁的语义不同）。
- ConfigureSystemGuardLaunch、MachineIdentityIsolation、HVCIMATRequired、ConfigureKernelShadowStacksLaunch 是模式/要求值，0 不代表「关闭」（例如 Secure Launch 的 0 是「未托管」、2 才是 Disable），因此只读，不写。
- 本地 DeviceGuard\EnableVirtualizationBasedSecurity 写 0 与官方策略/ADMX 的「关闭」语义一致；官方文档对该本地键只给出启用示例。
- 本地 HVCI\Enabled 写 0 用于关闭已启用的内存完整性（官方 Windows RE 恢复步骤使用同一写法）。
- Scenarios\CredentialGuard\Enabled 未在官方文档中作为禁用手段；官方禁用依据是 LsaCfgFlags=0。该键只在检测到开启时写 0 作为补充。

## 4. 关闭决策表

| 当前状态 | 计划 |
|---|---|
| VBS 未运行、HVCI 未启用、凭据保护未配置、无策略开关、无 UEFI 锁 | 空计划（仅清理遗留引导项） |
| 运行中 / 已配置 / 策略开关非 0 / UEFI 锁 | S1 策略开关写 0 → S2 本地注册表 → S3 BCD |
| 上面任一 + UEFI 锁 | 追加 S4 深度阶段 |
| 上一轮已完成并重启过、VBS 仍在运行 | 自动升级到 S4 |
| 上一轮未完成 / 还没重启 | 不自动升级（避免误改 bootsequence） |
| --deep | 强制 S4（非 UEFI 固件时只提示，不执行） |
| 非 UEFI | 不执行 S4，提示进 BIOS |

每个步骤都是「已满足则跳过」，重复运行幂等。

## 5. 深度阶段

顺序（不可调换）：

```
esp.mount      挂载 ESP 到空闲盘符（从 X 往回找，校验 EFI 目录）
esp.backup     ESP 上已有 SecConfig.efi 时备份到 backup\；沿用已有记录时跳过
esp.copy       把 %SystemRoot%\System32\SecConfig.efi 复制到 ESP
bcd.secconfig.create   仅当引导项不存在时创建
bcd.secconfig.path / device / loadoptions
bcd.bootseq.set       最后写 {bootmgr} bootsequence
esp.unmount    无论如何都卸载
```

约束：

1. 必须先复制文件，否则 bootsequence 指向不存在的引导程序。
2. 不删除旧引导项：不存在才创建，存在则改写字段。
3. bootsequence 最后写，前面任何一步失败都不会留下指向半成品的启动序列。
4. 任一步失败逆序回滚；ESP 复制有专门回滚（还原备份或删除新文件）。

官方依据：

- 该流程、固定 GUID、`DebugTool`、`DISABLE-LSA-ISO` 来自 Configure Credential Guard 的 UEFI 锁章节，官方只将其用于 Credential Guard。
- 内存完整性/VBS 的 UEFI 锁，官方路径是进入 UEFI BIOS 关闭 Secure Boot；本工具对这类锁的深度阶段是尽力尝试。
- `DISABLE-VBS` 仅见社区实践，不属于当前官方文档。
- 重启后的固件确认按键由固件/工具决定；官方只说明需要人工确认，社区常见按键为 F3。

## 6. 快照与基线

- 首次关闭时创建 `pre-disable` 基线快照（写前含 schema/时间/BCD/注册表，fsync 后 rename，写后回读校验）。
- 基线快照在还原成功前不会被后续关闭覆盖：后续关闭通过 runrecord 中的 SnapshotPath 复用基线，避免把「已部分关闭」的状态当成关闭前状态。
- 还原成功会复位 runrecord，下一次关闭重新创建基线。
- 快照校验拒绝：版本不符、kind 非 pre-disable/pre-restore、缺创建时间、时间格式错误、缺 BCD 必需键、注册表为空、注册表项缺 key/name。
- `pre-restore` 快照可用于 `--restore-from` 手动回退；默认还原只选择 `pre-disable`。

## 7. 还原语义

- 只比较快照与当前状态中 WritableTargets 的值；exists:false 表示删除。
- 注册表还原项带撤销项（原值 / 不存在则删除）。
- BCD 还原项带撤销项；删除 SecConfig 条目时带「重建条目 + 字段」撤销序列。
- 顺序：先恢复注册表与 hypervisor/vsm，再按方向处理 SecConfig 与 bootsequence：需要重建条目时先建后写 bootsequence；需要删除条目时先清 bootsequence 后删条目，避免悬空引用。
- 快照自身 bootsequence 指向不存在的 SecConfig 条目时（快照记录的是悬空状态），还原不写回该引用，改为清除并提示。
- ESP：本工具创建的删除；有备份的从 backup\ 还原；备份路径必须在程序目录 backup\ 下，否则拒绝还原。
- 还原前保存 pre-restore 快照；还原失败时执行器自动逆序回滚已做步骤。

## 8. 中断、单实例与错误处理

- 单实例：命名互斥体保证同一时间只有一个实例执行操作（退出码 4）。
- 关闭流程注册 Ctrl+C 处理：卸载 ESP、把执行记录（含 ESP 状态）落盘后退出（130）。
- 执行到挂载/备份/复制等关键节点时主动落盘 runrecord；下次启动若发现残留 ESP 盘符会先卸载。
- 状态采集失败、BCD 读取失败、注册表读取失败都会显式报错，不会当成「不存在」。
- 回读校验按「计划中的步骤」逐项核对；采集失败时判定为校验失败，不会宣称通过。
- 权限检测：不只看管理员组，而是读取令牌提升状态与完整性级别（含 SID 字符串用于诊断）；仅「已提升且完整性 >= High」视为充足。低完整性/受限会话给出警告后继续尝试（避免探测误判阻断正常使用），采集失败时提示改用普通管理员控制台；其它不满足场景请求提权。`--diag` 可输出令牌与 bcdedit 诊断信息。
- 提权：使用 ShellExecuteExW 并等待子进程，父进程透传子进程退出码；提权前把 --log/--restore-from 转为绝对路径，并附加 --elevated 避免重复提权。
- 状态采集失败时在界面与 stderr 给出「完整提升/普通管理员控制台」提示，避免把 bcdedit 的访问错误误读为 BCD 损坏。

## 9. bcdedit 行为约束

- /enum 一个不存在的 GUID 返回 0，输出里没有该 GUID → 存在性用输出内容判断。
- /delete 不存在的 GUID、/deletevalue 不存在的元素返回非 0 → 删除容忍「本来就不存在」，失败后回读复核。
- 输出本地化：分隔线前一行是本地化标题，丢弃；本工具使用的字段名是英文 ASCII。
- 读取失败（超时、访问被拒、存储损坏）必须返回错误并附带 stderr，不能当作不存在。

## 10. 安全设计

- 写入白名单：注册表、BCD、ESP 路径全部来自计划常量，不接受用户提供的键路径。
- 固定从 GetSystemDirectory 获取系统 SecConfig.efi，不依赖 WINDIR 环境变量。
- ESP 备份路径必须位于程序目录 backup\ 下；复制使用临时文件 + fsync + 校验大小后替换。
- 顺序安全：先复制后写 bootsequence；先清引用后删条目。
- 意图记录：执行前写 InProgress；执行成功标记 Completed；中断/失败保留已落盘的 ESP 状态。
- 程序目录中的 runrecord、快照与 backup 会被管理员权限进程使用；程序应放在管理员可控制、非低权限用户可写的目录。
- 构建产物会继承构建进程的完整性标签：低完整性进程（沙箱/受限终端）构建出的 exe 带 Low 标签。Windows 按「令牌与文件标签取较低者」确定进程完整性，因此即使用 High 管理员令牌启动，Low 标签文件也会以 Low 运行。修复方式：在 High 管理员控制台重新构建/复制出新的 exe（继承 High 标签），或 `icacls <exe> /setintegritylevel High`（需 SeRelabelPrivilege）；设为 Medium 会把进程上限压到 Medium，不满足工具要求。构建脚本会检测 Low 构建并给出提示。
- 低完整性（Low IL）会话无法访问 BCD 存储；工具会拒绝运行并提示改用普通管理员控制台。
- --log 指向的目录必须由管理员控制且可写；提权前会把相对路径转为绝对路径。
- 不自动重启，只打印建议命令。

## 11. 官方参考

- [Configure Credential Guard](https://learn.microsoft.com/en-us/windows/security/identity-protection/credential-guard/configure?tabs=reg)
- [Credential Guard overview](https://learn.microsoft.com/en-us/windows/security/identity-protection/credential-guard/credential-guard)
- [Enable memory integrity](https://learn.microsoft.com/en-us/windows/security/hardware-security/enable-virtualization-based-protection-of-code-integrity)
- [Policy CSP - DeviceGuard](https://learn.microsoft.com/en-us/windows/client-management/mdm/policy-csp-deviceguard)
- [Policy CSP - VirtualizationBasedTechnology](https://learn.microsoft.com/en-us/windows/client-management/mdm/policy-csp-virtualizationbasedtechnology)
- [BCDEdit /set](https://learn.microsoft.com/en-us/windows-hardware/drivers/devtest/bcdedit--set)

## 12. 已知限制

- 仅支持 x64 Windows 10 1809+ / Windows 11。
- `hypervisorlaunchtype=off` 会让 Hyper-V / WSL2 / Docker / Windows 沙盒不可用。
- 深度阶段对 HVCI/VBS 的 UEFI 锁没有官方文档支持，可能无效；官方建议进 BIOS 关闭 Secure Boot。
- `DISABLE-VBS` 与 F3 确认属于社区实践。
- Credential Guard 场景键未文档化。
- 固件变量名未公开（社区称 VbsPolicy），工具无法直接读写。
- HVCI 被 WDAC/默认启用钉住时，写 0 后重启仍可能被拉回，工具会报未达标。
- 基线快照固定为首次关闭前状态，直到还原成功；期间的其它系统改动也会在还原时回退。
- 用 --restore-from 指定旧快照时，若执行记录指向其他快照，ESP 原始状态不可用，工具不会处理 ESP 文件。
- 「是否真正关闭」只能在重启后验证。