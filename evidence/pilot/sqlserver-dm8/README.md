# SQL Server → DM8 小库验收记录

对应 [#24](https://github.com/whynpc9/dbark/issues/24)、[PRD 第 14 章](../../../PRD.md#14-验收清单与故障注入) 和 T303。2027-01-01 在隔离实例执行。**受限试点**，限本页的合成数据和数据库组合。[机器记录](acceptance.json)列出逐场景测试、故障点和结果。[操作手册](../../../docs/sqlserver-dm8-pilot.md)说明现场各阶段的审批和停止条件。

## 实测组合

| 项目 | 本次条件 |
| --- | --- |
| 源 | SQL Server 2022 Developer CU27，16.0.4295.3，兼容级别 160。只读源，使用受限读取账号和 TLS。[档案](../../source/sqlserver/profile.json)与[探测记录](../../source/sqlserver/evidence.json) |
| 目标 | DM8 244896，NORMAL，`COMPATIBLE_MODE=0`，UTF-8，16 KiB 页，专用空 schema，验证证书的回环网关。[档案](../../dm8/gateway/profile.json)与[探测记录](../../dm8/gateway/evidence.json) |
| 驱动与客户端 | go-mssqldb v1.12.0、dm v1.8.23。Go 1.27.4，Linux amd64，CGO 关闭。驱动包 SHA256、Go 校验和及两个档案 ID 见 `pilot.source`、`pilot.target`。普通 CLI 与故障注入构建分别记录摘要 |
| 协议 | CLI 和配置 v1，清单 v5，计划 v10，封存 v6，规范编码 v2，包 v1，运行 v1，恢复 v3，校验 v8。`sqlserver_dm8_core_v2` 映射 |
| 一致性 | DBA 将一次性源库设为只读，v2 冻结证据加独立文件，`immutable_source`，核对数据库 GUID，禁止取号与变更。审计文件由夹具模拟，未验证现场监视器 |
| 装载与验证 | 两个 worker，每批两行，目标块行数 2。主键表走整数键范围，无键表走加密 `table_spool`。独立源扫描、目标全表回读、精确计数和保留重复次数的规范行摘要比较。视图要求 `result_validated` |

端点档案的固定版本可在 [83fad84 的源端证据](https://github.com/whynpc9/dbark/tree/83fad841ac3ba637cab6b1e73aa79564b7fee089/evidence/source/sqlserver)和[目标端证据](https://github.com/whynpc9/dbark/tree/83fad841ac3ba637cab6b1e73aa79564b7fee089/evidence/dm8/gateway)核查。每次重跑会产生新的实例指纹、冻结时间和审批摘要。比较环境、输入摘要、黄金值和逐项结论，禁止沿用旧摘要授权新运行。

## 小库和黄金值

[建库脚本](../../../cmd/dbark/testdata/pilot/sqlserver.sql)在独立实例上生成两个 schema。`seed=2401`，每次用 `s = s × 48271 mod 2147483647`，三次数量分别为 `1 + s mod 9`。源端 sqlcmd 执行[独立断言](../../../cmd/dbark/testdata/pilot/sqlserver-golden.sql)，目标端 disql 执行[另一份断言](../../../cmd/dbark/testdata/pilot/dm8-golden.sql)。这些值不经 dbark 的解码器生成。

| 对象 | 人工复核结果 |
| --- | --- |
| `client24` | 2 行，自增 ID 为 41、42。`(tenant,code)` 分别为 `(7,1)`、`(8,1)`，复合唯一键被外键引用 |
| `bill24` | 3 行，序列给出 701、702、703。数量 2、1、4，单价 11、19、7，生成列乘积 22、19、28。CHECK、默认值和复合外键均有效 |
| `heap24`、`empty24` | 无键表 5 行，包括两份相同的非空行、两份全 NULL 行和一份含空二进制的行。带主键的空表 0 行 |
| `lines24` | 连接结果 3 行。第一行的数量为 2，另一个操作数为 INT 最小值。带括号的一元负号乘、除和取余结果分别为 0、1073741824、0 |
| `totals24`、`echo24` | 依赖视图汇总出两行，客户 41 为 2 笔共 41，客户 42 为 1 笔共 28。无键表投影视图保留 5 行及各自重复次数 |

首笔明细的 `DECIMAL(38,8)` 为 `-123456789012345678901234567890.12345678`，时间为 `2024-02-29 23:59:59.1234567`，二进制为 `00FF0100`。文本包含中文、emoji、分解形式的重音字符和两个尾空格，目标 UTF-8 共 15 字节。第二笔保留 `0.00000001`、空字符串与空二进制，第三笔对应值为 NULL。

[独立整库清单](../../../cmd/dbark/testdata/pilot/sqlserver-objects.json)含 21 项。[成功用例](../../../cmd/dbark/pilot_dm8_test.go)只批准 `dbo` 的 12 项，另 9 项留在 `rejected` 并在报告中列作范围外。没有逐对象排除或批准损失。4 张表均完成独立扫描，共 10 行。3 个视图均通过编译和结果验证，2 个生成器通过目录核验，没有试取号。目标回执与本地状态一致，未决块 0。

[拒绝用例](../../../cmd/dbark/pilot_test.go)将两个 schema 一并送入规划。两张同名表、复合主键、16 MiB 加 1 字节的无界列值、过滤且排序规则无法证明等价的索引，以及函数和依赖它的 DEFAULT、CHECK、视图均被阻断。计划退出 3，DDL 为空，不能生成封存。试点发现的普通视图函数 ID 遗漏已单独建 [#71](https://github.com/whynpc9/dbark/issues/71) 并由 [#72](https://github.com/whynpc9/dbark/pull/72) 修复。保留依赖 ID 的同时保持未解析状态，原拒绝断言不变。

## 审批与交接

结果为 `passed_with_approved_changes`。仅批准 `client24` 的标识列续接种子，以及 `bill24` 的公历缺口和字符长度单位变化。目标清空重置起点可能改变，1582 年 10 月 5 日至 14 日的日期不得放行，UTF-16 码元上限与字符上限不同。现有值逐项预检，未舍入或截断。

`pilot.ready_for_cutover` 记录的是人工交接**之前**的工具结论。仅在这个隔离库内，模拟 DBA 按作业与审批摘要确认 `WRITES_OPEN`，随后插入首笔应用数据。运行旧 `resume`、`cleanup`、`verify` 均退出 7。再插入一笔。两次自增 ID 依次为 43、44，序列值为 704、705，生成列为 30、34。原运行没有重置取号或覆盖业务结果。此后状态查询不再给出可切换标记。

## 逐项证据和适用边界

[场景表](../../../internal/cmd/acceptance/sqlserver_dm8.go)将 46 个编号映射到具体包、测试及必要子测试。覆盖 11 项数据与规划、19 项恢复与并发、15 项文件与验证。F07 仅针对 PostgreSQL 分区和继承，登记为 `not_applicable`。故障场景各自使用适合故障边界的夹具，不与成功小库共用已经开放业务写入的目标。

| 场景 | 独立观察和依据 |
| --- | --- |
| F01—F06 | [精度与类型](../../types/README.md)、[结构规则](../../structure/README.md)和[权限清单](../../scope/README.md)。精度不足时阻断。负尺度在[规划器单测](../../../internal/plan/types_test.go)中按越界声明拒绝，未声称 SQL Server 实库产生负尺度列 |
| F08—F12 | [名称与映射](../../scope/README.md)、[函数依赖与覆盖](../../views/README.md)、[生成器](../../generators/README.md)。同名冲突不合并，已排除函数不能自动从表达式中删除。审批、定义或映射更改后拒绝套用旧计划 |
| R-T01—R-T07、R-T12 | [进程与代理故障](../../recovery/README.md)。在认领、首行、回执和提交边界停止。R-T06 转发真实 COMMIT 并丢弃响应。R-T07 扣住旧提交，原生查询观察锁等待，释放后由新鲜读协调。回执不可见期间不盲重写。验证缺失、损坏和超前缓存 |
| R-T08—R-T11、R-T13—R-T14 | [控制器、命名空间和物理身份](../../ownership/README.md)。R-T08 将同一一次性实例切换为可读 STANDBY，确认账本可读但 `status` 和 `resume` 均拒绝该路由。没有实测跨主机的复制延迟。另测旧事务滞留、DDL 中断、同名重建和[视图发布](../../views/README.md) |
| R-T15—R-T17、V04 | [无键表](../../keyless/README.md)。整表换代、EOF 后缺表回执、丢失改名响应、发布和重复次数漂移 |
| R-T18—R-T19 | [冻结连续性](../../continuity/README.md)。撤销审计、换源和等行数等最大键改值，禁止混用两个源版本 |
| V01—V03、V05—V07、V14 | [完整验证及抽样](../../verification/README.md)。提前 EOF、尾块缺失、范围外多行、等行数改值均会失败。两端用相同文本排序表达式得到不同首行，内容相同仍能通过。黄金向量、原生 SQL 和驱动缓冲区复用单独核对 |
| V08—V11、V13 | [预算和背压](../../resources/README.md)、[封存与导入](../../package/README.md)。V09 使用短写、磁盘配额、块持久化后进程退出、半写清单模拟中断，不涵盖物理断电或特定盘控器。损坏、缺块、混包、路径越界、解压超限、错误密钥与重复 nonce 均须拒绝 |
| V12、V15 | [输出检查](../../../cmd/dbark/pilot_record_test.go)覆盖命令输出、公开报告、运行目录及加密文件。对照标记包括合成值、密码、密钥和连接串。扫描通过仅说明未检出这些标记。[交接保护](../../cleanup/README.md)覆盖已开放写入的目标 |

## 现场待办的处置

本次已批准范围内 `unverified` 为空。下列 `environment_unverified` 在证据中原样保留。这里只说明为何可做一次性演练。每个现场必须补证，不能把预算值、模拟审计或测试权限当成现场观测。

| 待核实字段 | 试点处置和现场要求 |
| --- | --- |
| `freeze_owner`、`freeze_window` | 夹具设置只读状态并模拟审计撤销。现场登记 DBA、审计方、时间窗口及超时预案 |
| `largest_row_bytes`、`largest_table_bytes`、`largest_value_bytes` | 合成数据和边界测试有界，超限按策略拒绝。现场需量测真实最大值和大表 |
| `target_free_disk`、`target_log_capacity`、`temporary_free_disk` | 仅验证测试实例完成装载和临时盘限额处置。现场按装载、排序、旧代次和回滚峰值留足容量 |
| `network_baseline`、`source_tls_details` | 本机连接及测试 CA。现场复核证书链、端点、吞吐与断连策略 |
| `control_table_permission`、`staging_table_permission`、`dedicated_namespace_permission` | 隔离账号实际执行控制表、暂存和归属测试。现场重新审查授权，独占性和命名空间须独立证明 |
| `target_collation` | 已验证文本回读和排序不同的案例。凡需证明唯一性或表达式排序等价的场景单独裁决 |
| `target_driver_redistribution` | 仅在授权实验环境内运行，未批准驱动再分发 |

`application_cutover_pending` 保留 `permissions`、`functions_and_triggers`、`application_sql_and_transactions`、`manual_cutover_decision`。夹具无外部业务应用。现场仍应完成权限核查、函数与触发器替代、应用和事务回归及人工切换审批。

## 如何复现

在获授权的 Linux amd64 环境准备 Go 1.27.4、Docker、SQL Server 2022 CU27 和 [DM8 244896 本地镜像](../../dm8/README.md)。测试会创建并移除独立实例、改动一次性库的只读及角色设置并强制断连。不要指向业务库。实测使用以下镜像 ID。

- `mcr.microsoft.com/mssql/server:2022-CU27-ubuntu-22.04` 为 `sha256:5b0916c7af8ca97ce9390be7e1182862d6fa90bff9f44f035dbe1626df140637`
- `dm8_single:dm8_20241022_rev244896_x86_rh6_64` 为 `sha256:f745b299b7623ece3a82fcb072b259d8dad4c131ee4cda4c316a2da91dea79a7`

从仓库根目录导出不带 Git 元数据的快照，以便核对构建摘要。输出目录必须全新。成功后才发布本次 JSON，不覆盖已审批记录。

```sh
set -eu
umask 077
out=$(mktemp -d)
mkdir "$out/src"
git archive HEAD | tar -x -C "$out/src"
cd "$out/src"
make acceptance ROUTE=sqlserver-dm8 >"$out/pending.json"
mv "$out/pending.json" "$out/acceptance.json"
printf '%s\n' "$out/acceptance.json"
```

[验收运行器](../../../internal/cmd/acceptance/main.go)禁用测试缓存，按完整包名和测试名核对终态，复用已选父测试。缺项、重复编号、跳过、失败、报告与线路不符或缺少完整验证均不能发布成功记录。标准错误仅提示进度和失败位置，不转发测试正文。单独排查失败时须在受控终端运行相应测试并保护其输出。

接入新线路时，在同一运行器注册该线路的源、目标、构建标签、环境和[完整场景映射](../../../internal/cmd/acceptance/matrix.go)。提供该组合的原生黄金查询、失败注入和[受限字段记录](../../../internal/testkit/pilot/record.go)。PostgreSQL 源必须实现 F07。未注册线路拒绝执行，不能复用另一组合的成功状态。
