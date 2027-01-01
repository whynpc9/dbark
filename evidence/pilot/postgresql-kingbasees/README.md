# PostgreSQL → KingbaseES 独立试点

[工单 #28](https://github.com/whynpc9/dbark/issues/28) · [PRD 第 14 章](../../../PRD.md#14-验收清单与故障注入) · [操作手册](../../../docs/postgresql-kingbasees-pilot.md) · [机器可读验收记录](acceptance.json)

## 验收结论

2027-01-01 在隔离环境完成 T303 的 46 项检查。使用 PostgreSQL 17.6、KingbaseES V009R002C012 pg 模式、Linux amd64、Go 1.27.4 和 `CGO_ENABLED=0`。两端校验证书与主机名。实际运行使用源端 pgx v5.14.1 和经授权的 Gokb v0.0.0-kes.9.4.19.4。固定的[源端档案](https://github.com/whynpc9/dbark/tree/ac20672a1721d52816537ce11c350c50a10aeec1/evidence/source/postgresql)及[目标档案](https://github.com/whynpc9/dbark/tree/ac20672a1721d52816537ce11c350c50a10aeec1/evidence/targets/kingbasees)可按记录中的 `profile_id` 复核。

| 绑定项 | 实测值 |
| --- | --- |
| pgx 驱动包 SHA256 | `29c05af28e1a75e7d02e892c66dff34d48b37727e873096412cd0a3af5326f1e` |
| Gokb 驱动包 SHA256 | `4dc11d4a114737e83554acb8efba3cf71067d93aab0cd601693cb77e1a06eee6` |
| 协议 | CLI 1、配置 1、清单 7、计划 12、封存 6、规范编码 3、包 1、运行 1、恢复 3、校验 8 |
| 映射和校验 | `postgresql_kingbasees_structure_v3`，独立源扫描、目标全表回读、精确计数和排序行摘要多重集 |
| 范围 | 整库预期与实查各 24 项，批准 `src` 14 项，范围外 10 项。4 张表共 10 行，3 个视图共 10 行结果 |
| 完成状态 | `passed_with_approved_changes`，约束和序列有效，未知块为零，交接前 `READY_FOR_CUTOVER`，交接后 `WRITES_OPEN` |

记录中 `pilot.client` 给出普通和故障注入可执行文件的 SHA256。`pilot` 还绑定四份输入、清单、批准计划、封存及全量报告摘要。`cases` 逐项给出注入位置或检查内容、实际运行的测试及结果。该结论适用于以上版本和受控范围，其他线路、真实业务数据、生产容量与平台须独立验证。

## 人工黄金值

[建库脚本](../../../cmd/dbark/testdata/pilot/postgresql.sql)在空库里按 `seed=2801` 生成小库。每步令 `s = s × 48271 mod 2147483647` 并取 `1 + s mod 9`。同一会话按顺序插入三行。用 [psql](../../../cmd/dbark/testdata/pilot/postgresql-golden.sql) 和 [ksql](../../../cmd/dbark/testdata/pilot/kingbasees-golden.sql) 分别核对，均须返回单一真值。两份查询独立于迁移编码，也不消耗序列。

| 对象 | 人工复核值 |
| --- | --- |
| `account28` | 主键为 (7,1)、(8,1)，两个 `external_id` 均为 NULL |
| `bill28` | ID 701、704、707，数量 9、9、3，单价 11、19、7，目标生成列为 99、171、21 |
| 701 | 金额 `-123456789012345678901234567890.12345678`，UTC 时间 `2024-02-29 23:59:59.123456`，UUID `00112233-4455-6677-8899-aabbccddeeff`，二进制 `00ff0100`。文本含中文、🧪、e 和组合重音，末尾两个空格 |
| 704、707 | 704 的金额 `0.00000001`，空串和空二进制均保留。707 的金额、时间、UUID、文本和二进制均为 NULL |
| `heap28`、`empty28` | 无键表有两份相同非空行、两份全 NULL 行和一份空串及空二进制行。空表零行 |
| `lines28`、`totals28`、`echo28` | 连接 3 行。租户 7 的两行合计 270，租户 8 的一行合计 21。投影视图中 8 两次、9 一次、NULL 两次 |
| `ticket28` | 步长 3、缓存 4，源已使用 707、预留至 710。目标交接前 `last_value=713,is_called=false`。交接后两条独立连接依次获得 713、725，生成列均为 33 |

[独立清单](../../../cmd/dbark/testdata/pilot/postgresql-objects.json)覆盖三个 schema。[批准路径](../../../cmd/dbark/pilot_kingbase_test.go)只对 `external28` 接受 `accept_nulls`。今后同一租户可重复写入 NULL，须由业务负责人批准。FK、CHECK、生成列、索引、序列归属和三份视图结果均经回读。本例无 identity 列，记作 `not_applicable`，取号使用序列证明。

[拒绝路径](../../../cmd/dbark/pilot_postgres_test.go)把负例加入选择范围。跨 schema 同名、折叠碰撞、部分索引、函数及其视图、默认值和 CHECK 依赖均被拦截。另测缺失或意外对象、禁用 FK 触发器、超长名称、篡改工件及超出行帧的 1,048,577 字节值。不可执行计划不能进入封存。

## 故障演练

[完整矩阵](../../../internal/cmd/acceptance/postgresql_kingbasees.go)列明 F01–F12、R-T01–R-T19、V01–V15 的精确测试选择。以下为关键观察。

- [类型与结构](../../postgresql-kingbasees/README.md)覆盖精确小数、特殊类型、继承和分区。按物理关系 `ONLY` 读取，展平须批准。身份列内部序列、负步长、循环及不透明绑定会阻断。
- [块恢复](../../../cmd/dbark/recovery_kingbase_test.go)在认领、写入、回执与提交前中断。R-T06 代理向服务端转发 COMMIT 后丢弃回复。R-T07 暂留原事务，实查冲突认领的等待者，13 秒后仍是同一条 INSERT。缺失、损坏和提前报成功的本地进度都由账本纠正。
- [主库和所有权](../../../cmd/dbark/ownership_kingbase_test.go)用物理备份启动断开 WAL 输入的只读热备。主库已装载 5 行，备库仍显示 2 行，集群和运行身份一致。状态查询和恢复拒绝备库。另测双控制器、第二个作业、控制连接丢失、撤销冻结与保持总数和最大键不变的改值。已经记录的连续性中断在恢复源值后仍阻止续跑。
- [无键表](../../../cmd/dbark/spool_kingbase_test.go)按本线路的 `table_spool` 路径演练 R-T15–17。未封存时整表重新导出。旧提交仍在途时拒绝接管，篡改代次的回执无效。表回执前终止和提交回复丢失均按原 OID、块及表回执恢复，无重复行。直接新建代次和改名发布不在本线路支持范围。
- [验证器](../../../cmd/dbark/verify_kingbase_test.go)拒绝短游标、漏尾块、异常 EOF 和独立扫描发现的漏读。原生文本排序分别为 `aZ` 和 `Za`，全量多重集仍一致。范围外多行、等量改值、重复行增减或总数不变的重复次数变化均可发现。采样计划和仅采样验收都被拒绝。
- [资源测试](../../../cmd/dbark/resources_kingbase_linux_test.go)在 96 MiB 进程预算下传输 16,384 × 7,168 字节的值，共 112 MiB。首个事务暂停时另一工作连接完成其余 12,288 行。首块分 1,024 批，每批 4 行。独立复跑测得进程峰值 26,607,616 字节，暂停时高水位 25,231,360 字节。该测量只约束本装置。
- [离线包](../../../cmd/dbark/package_kingbase_test.go)封存后中断、重新取得审批输出，移除源表和连接后仍能独立导入。损坏、混包、错误密钥和不足的临时盘预算在目标写入前停止。文件层用注入的短写和同步失败模拟持久化故障，未做物理断电实验。敏感标记扫描覆盖进程输出、公开报告和加密工件。普通二进制另查注入标记。
- 交接模拟中，业务两次插入之间尝试 `resume`、`verify` 和 `cleanup` 均失败，未重新取号或覆盖业务变化。此线路不支持清理或自动接管。

## 待现场确认

已批准范围内无未处置的对象阻断、未验证对象或有损转换。报告仍保留 15 个环境待核实项和 5 个应用切换待办。

- 核实控制表、暂存表及独占命名空间权限，确认冻结负责人和时间窗口。
- 测量最大值、行、表、网络基线、目标空闲盘与日志容量、临时盘空间。
- 复核源端 TLS 细节、目标排序规则和驱动再分发许可。
- 另验授权、函数与触发器替代、应用 SQL 与事务，完成手工切换决定。v1 `frozen_writes` 没有独立审计，无法证明整个窗口内源端从未改动。

## 复现

准备 Linux amd64、Go 1.27.4、Python 3、Docker、本地 `postgres:17.6` 镜像，以及已获许可的 KingbaseES Server 目录和 Gokb 原包。Server 须含有效许可、`initdb`、`kingbase`、`ksql`、`sys_basebackup` 和 `sys_ctl`。仅在隔离测试机运行。装置会创建临时数据库、终止测试进程和数据库会话、断开连接并移除测试对象。

```sh
set -e
umask 077
export GOKB_ZIP=/absolute/path/KingbaseES_V009R004C019B0004_GOLANG.zip
export DBARK_TEST_KINGBASE_SERVER=/absolute/path/Kingbase/Server
out=$(mktemp -d)
git archive HEAD | tar -x -C "$out"
cd "$out"
make acceptance ROUTE=postgresql-kingbasees > acceptance.json
```

退出 0 后复核 `acceptance.json`。标准错误只显示测试进度及失败位置，不能将原始测试日志当作公开报告。运行器要求每个选定父测试及子测试实际通过，跳过、漏测、证据不完整或路由不符均拒绝发布。新实例的身份、冻结时间和随机密钥会改变工件摘要。公开 CI 可离线核对已归档的记录、矩阵和黄金文件，无法替代上述实库演练。
