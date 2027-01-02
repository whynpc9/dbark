# SQL Server 到 DM8 的触发器验证记录

2027-01-02 在 Linux amd64、Go 1.27.4、`CGO_ENABLED=0` 下，使用仓库的 [SQL Server](../../internal/testkit/database.go) 和 [DM8](../../internal/testkit/dm8.go) 一次性回环实例验证 [#39](https://github.com/whynpc9/dbark/issues/39)。SQL Server 为 `16.0.4295.3`，DM8 为 rev244896，NORMAL、`COMPATIBLE_MODE=0`，使用本机 TLS 网关。驱动为 `go-mssqldb v1.12.0` 和 `dm v1.8.23`。CLI 使用[程序能力档案](dm8/profile.json) `db980a09b988714c4f20f97074bd02372462c6338d935d82e06f424900a1d735`。

```sh
ctxferry exec env CGO_ENABLED=0 GOFLAGS='-p=1 -parallel=1' make integration-prog-triggers
```

该目标串行运行四个包。夹具用随机凭据，测试账号只取得所需端点。CLI 的合成盘点库和备份恢复的孪生库在同一个 SQL Server 实例上。装载原始触发器宿主数据时尚未创建触发器，差分用例仅在孪生库和 DM8 沙箱执行。目标部署期间没有调用业务程序或用测试 DML 验证生产表。

## 实库检查

| 测试 | 已观察结果 |
| --- | --- |
| [TestTriggerDataPhaseSQLServer](../../internal/plan/deferred_triggers_sqlserver_test.go) | 表和视图各一个触发器。先生成须审核的排除，再带逐项哈希规划。两张表和一个视图可迁移，两个触发器延期。重新读取相同目录得到相同计划，修改视图触发器定义后拒绝重建。 |
| [TestTriggerSourceSettingsSQLServer](../../internal/prog/twin/trigger_guard_test.go) | 视图替代插入、更新以及递归插入分别报告两行直接作用，零匹配报告零行。声明 99 行的 UPDATE 仍实测为 2。切换库级递归、停用触发器和关闭服务器嵌套均使原证据失效。 |
| [日志表重复键](../../internal/prog/twin/trigger_guard_test.go) | 两行 INSERT、两行 UPDATE 以及首条成功而第二条冲突各两轮。前两种均未完成一条 DML，第三种只记录首条影响一行。SQL Server 单一错误 2627（级别 14，状态 1）后跟单一通知 3621（级别 0，状态 0），事务见证为 `rolled_back`，两表调用后和回滚后的完整摘要都与初值相同。 |
| [转换表名称](../../internal/prog/twin/trigger_transitions_test.go) | 二进制区分大小写排序规则下，混合大小写的本地 `InSeRtEd` 仍为转换表。`dbo.[deleted]` 是实表，其他模式的缺失对象保持未解析，跨库名称保持外部依赖。远程服务器、调用者依赖和歧义等标志以合成目录行验证，未连接外部服务器。 |
| [TestTriggerCatalogDM8](../../internal/target/dm8/program_trigger_catalog_test.go) | `USER_SOURCE` 的类型为 `TRIG`，依赖和对象类型为 `TRIGGER`。`DISABLE` 后对象仍为 `VALID`，须独立读取 `USER_TRIGGERS.STATUS`。实测重新编译、停用、启用、语句和行触发、视图替代写入、嵌套与递归。表上创建 `INSTEAD OF` 返回 -3019。 |
| 两端恢复 | 一行初始数据，直接插入两行，含递归共七行，回滚后恢复一行，再清空并重复。DM8 另在临时停用 INSERT 触发器期间故意令第二行种子违反非空约束，确认重连到同一沙箱，恢复原实体，空表复查和后续两轮均通过。 |

## 正确译文和变异

[真实 CLI 用例](../../cmd/dbark/prog_trigger_dm8_test.go)覆盖五个触发器。每例使用两次源端和两次目标端执行。正确译文通过双端测试、独立审阅及签名回放。下列 7 个变异都先编译成功，再由原用例判为 `differ`。没有一个进入 `tested`。

| 触发器 | 变异 | 原因 |
| --- | --- | --- |
| `tr_count` | `row_to_statement` 将逐行累计改成每语句加一 | `table_state_differs` |
| `tr_lines` | `miss_row` 只记录第一行，遗漏另一行及其嵌套累计 | `table_state_differs` |
| `tr_lines` | `swap_old` 用新值填旧值 | `table_state_differs` |
| `tr_lines` | `raise` 在第二行额外抛出异常 | `target_raised_error` |
| `tr_statement` | `statement_to_row` 将语句计次改为逐行计次 | `table_state_differs` |
| `tr_intake` | `wrong_instead` 视图替代触发器遗漏底表转换 | `table_state_differs` |
| `tr_recursive` | `shallow_recursion` 提早一层终止 | `table_state_differs` |

三项用例变异同样被拒绝。漏掉嵌套写入的 `Totals` 在执行前报 `invalid_suite`。把实际两行写成 99 行报 `source_affected_rows_differ`。两个实际单行 UPDATE 即使两端结果相同，也会报 `multirow_dml_required`。仅有错误、两端同时误报、前后行数不符、重新封装虚假证据的检查见[判定单测](../../internal/prog/difftest/trigger_evidence_test.go)。

### 约束错误与事务

宿主表直接重复主键时，双端都报告约束错误并给出表状态，失败语句不能提供多行覆盖。另在隔离夹具的日志表或视图底表预放冲突行，观察触发器内部错误。

| 调用 | SQL Server | DM8 | 结论 |
| --- | --- | --- | --- |
| 一条 UPDATE 更新两行，写日志时冲突 | 事务回滚 | 事务仍打开，无部分写入 | `transaction_differs` |
| 视图一条 INSERT 插入两行，写底表时冲突 | 事务回滚 | 事务仍打开，无部分写入 | `transaction_differs` |
| 首条 UPDATE 成功、第二条更新触发日志冲突 | 事务回滚，先前写入也消失 | 事务仍打开，保留第一条语句的部分写入 | `partial_writes_differ` |

这三组两端都报告约束错误，每端每例两轮。回滚后都没有持久写入。只在触发器单条 DML 读取结构化消息，[通知流单测](../../internal/prog/twin/trigger_messages_test.go)拒绝通知单独出现、额外通知、多个业务错误、顺序或级别不符及缺失回滚见证。SQL Server 实库另验证结果前后各自插入通知、追加结果集、伪造回读列名和中断消息读取都不能取得可信观测。

## 发布、恢复和复核

同一轮迁移九张表和一个视图，审批一个函数、一个过程和五个触发器。拒绝仅编译同意、生产只读双端测试和仅源端诊断、生产只读回放、沙箱触发器停用、数据 full 尚未通过以及缺少 `CREATE TRIGGER` 权限的请求。数据初次通过后按函数、过程、触发器的顺序发布，`tr_count` 先于写入其宿主表的 `tr_lines`。另有[分层排序单测](../../internal/prog/deploy/trigger_test.go)覆盖浅层触发器必须等待深层过程、乱序输入、同层排序、循环、反向依赖和缺项。

- 每个触发器在发出 CREATE 前、CREATE 生效后和登记后各强杀一次，共 15 次。每次确认本地报告及目标账本都未就绪。同一部署命令恢复后，五个目标对象编号都与 CREATE 成功、账本仍为 INTENT 时独立记录的编号一致。
- 部署自动重新核实结构和内容。逐表对照部署前、自动复核和独立复核的九张表，实体编号、结构指纹、行数和内容摘要均一致。移走整个程序工作区，单独运行 `verify --level full`，七项程序结论与部署清单一致。再次部署同一包通过。
- 给应用账号授予宿主表 UPDATE 权限，或把目标作业标记为 `WRITES_OPEN`，两种情形都拒绝 `prog deploy`、清理预览及持先前有效哈希的确认清理。恢复隔离后原清理摘要不变。
- 停用目标触发器时目录对象仍为 `VALID`，独立复核退出 7 且运行退出就绪。恢复同一实体后复核通过。另在部署完成后、重新核对前改动 `Totals`，行数不变，写入归属检查退出 7，本地和目标均未就绪。测试中未通过修补摘要恢复就绪。

## 版本和旧计划

- [抽样演练单测](../../internal/prog/deploy/trigger_test.go)以同一触发器的已批准排除分别生成全量和抽样计划。抽样计划可重建和复核，哈希与全量计划不同。把抽样计划的正确哈希交给程序打包仍被拒绝。本项使用合成目录，未另做一次含触发器的抽样实库迁移。
- 保持原数据目录 5、普通 SQL Server → DM8 计划 10 和纯数据复核 9。可选 `deferred_triggers` 版本 1 参与计划哈希。`trigger_transition_v1` 只标识 SQL Server 真实 TR 对象上本地、未限定、未绑定且无歧义的转换表。普通表达式、其他子对象和失效排除不能借用此标志。
- [数据阶段单测](../../internal/plan/deferred_triggers_test.go)逐项破坏宿主编号、指纹、正文摘要、审批、子对象集合、扩展版本和延期清单，即使重算外层哈希仍被拒绝。[旧计划测试](../../internal/capture/epoch_test.go)用真实计划构建算法验证 SQL Server → DM8 v10、KingbaseES v13 和 OceanBase v14。只对无新延期、原计划与完整排除均可复核的旧触发器，把新的本地转换表边回投到旧表示，并要求重封的整份清单匹配原哈希。早期歧义视图回投仍仅限原 v10。三条线路的兼容性测试使用合成源目录和仓库内档案，未向金仓或 OceanBase 部署触发器。
- 分诊文件仍为 1，规则升为 `prog_triage_v2`。上下文 5，DM8 静态规则 `prog_lint_dm8_v5`，测试规则 `prog_difftest_v5`，行为差异目录 3。触发器风险编号为 `trigger_granularity`、`trigger_timing`、`trigger_transition_rows`、`trigger_nesting`、`trigger_recursion`。
- `version --verbose` 的 `prog_difftest_rules` 为 5。只有触发器消息流增加上述错误组合判定，普通过程和函数保持原有错误及通知检查。测试和诊断格式仍为 4，[旧规则回归](../../internal/prog/difftest/trigger_evidence_test.go)验证 v4 报告重算哈希仍不能通过新规则。
- 标量用例 1、过程用例 2、触发器用例 3。沙箱和编译 3，测试、诊断、审阅及批准 4，程序计划、运行证明及报告 3。旧报告不作为新批准依据。旧版在途部署使用原版本及其原凭证继续，不能混合目录、签名域或账本步骤。详细处理见[程序兼容说明](../../docs/prog.md#版本与兼容)。

## 边界

本轮只验证已列的 SQL Server 与 DM8 版本、同机孪生库、原生模式和受限静态 DML。未实测其他线路、跨服务器孪生、外部连接、用户生产环境或应用切换。夹具的强杀点覆盖程序部署恢复。停止进程导致的沙箱外部 DDL 残留需要按登记状态另行核实。多行和分支用例提供具体输入上的行为证据，不保证任意输入都等价。
