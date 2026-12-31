# SQL Server → DM8 自增列与序列续接

对应 [#15](https://github.com/whynpc9/dbark/issues/15) 和 [PRD 第 7.3 节及 F11](../../PRD.md)。实测组合为 SQL Server 2022 CU27、[DM8 244896 单机原生模式](../dm8/README.md)、Linux amd64 和 Go 1.27.4。命令沿用[封存与装载](../../README.md#sql-server--dm8-封存与装载)。新建工件使用 inventory v4、plan v6、capture v2、verify v5。run 和 recovery 保留 v1。

## 审批前核对

| 条件 | 处理 |
| --- | --- |
| 自增列 | 仅支持 `INT` 或 `BIGINT`、步长 1、非复制专用的普通列。表仍需单列整数主键，自增列可为非键列。目标须实测 `identity_explicit_insert`。 |
| 序列 | 仅支持 `INT` 或 `BIGINT`、步长 1、非循环。支持独立序列及绑定一列的序列。目标须实测 `sequence_reseed`。 |
| 绑定的默认值 | 整个表达式为 `NEXT VALUE FOR schema.sequence`，列类型一致，目录中能双向核对序列、默认约束、表和列。使用目标映射生成限定名。另需 `integer_structure`。 |
| 无法验证的形态 | 非单位步长、降序、循环、共享、类型别名、额外运算、不可解析的调用、范围外或被排除的消费者均阻断。排除依赖对象不能把共享序列变成独立序列。 |

源端沿用[目录授权](../scope/README.md)。含序列时还要能读 `sys.sequences` 和 `sys.sql_expression_dependencies` 并查看序列定义。工具不需要取号用的 `UPDATE` 权限。源端通过 [sys.identity_columns](https://learn.microsoft.com/en-us/sql/relational-databases/system-catalog-views/sys-identity-columns-transact-sql?view=sql-server-ver16)、[IDENT_CURRENT](https://learn.microsoft.com/en-us/sql/t-sql/functions/ident-current-transact-sql?view=sql-server-ver16) 和 [sys.sequences](https://learn.microsoft.com/en-us/sql/relational-databases/system-catalog-views/sys-sequences-transact-sql?view=sql-server-ver16) 等只读查询确定状态。检查与封存均不试取源端号码。目标端含序列时在建控制表前预检 `CREATE SEQUENCE`，自增列需要能读本用户的 `DBMS_METADATA.GET_DDL` 表定义。

在 `plan.json` 核对 `generator`、`target_generator`、`structure_changes` 与目标映射。按[结构审批流程](../structure/README.md)先填写对象的 `stable_id`、动作、审批记录号及所需列序号，在新目录重做计划。复核后填入每项返回的 `approval_hash`，再生成最终计划并独立保存 `plan_hash`。示例中尖括号内容需全部替换。

```yaml
policy:
  structure_approvals:
    - object_id: "<自增列所在表的 stable_id>"
      column_ordinal: 1
      action: reseed_identity
      approval_ref: CHG-1501
      approval_hash: "<该列的审批摘要>"
    - object_id: "<启用缓存的序列的 stable_id>"
      action: disable_cache
      approval_ref: CHG-1502
      approval_hash: "<该序列的审批摘要>"
```

- `reseed_identity` 将封存算出的安全续接值作为目标的建表种子，后续 `TRUNCATE` 重置起点可能变化。受测 DM8 的 `BIGINT IDENTITY` 可生成范围为 −9223372036854775807 至 9223372036854775806。列本身能保留早于起点的历史整数。`ddl.sql` 的 `IDENTITY(:dbark_capture_seed,1)` 是审阅模板，由装载器从已批准的加密封存中取值。请勿手工替换或执行模板。
- `disable_cache` 把源端显式或默认开启缓存的序列映射为 `NOCACHE`。这样在另一会话中能准确回读下次取值。性能和跳号行为可能改变。源端目录的已保留位置可能超前于最后写入的业务行，未用缓存和应用端预取号段不会重新分配给目标。无法保证号码连续。

## 冻结与封存

在[原冻结证据](../transfer/README.md)的同一 JSON 对象内增加下列字段。有自增列或序列时须在整个窗口暂停取号、号段预留、重设和写入，排空在途操作，核查应用和动态 SQL 的消费者。目标保持独占直到验收完毕。DBA 须确认应用不会再使用旧号段或在其他列存放该序列的值。目录不能独立证明这些条件。

```json
{
  "generators_frozen": true,
  "sequence_usage": {
    "<只有已识别默认值的序列 stable_id>": "catalog_defaults_only",
    "<应用直接调用的序列 stable_id>": "direct_calls_no_other_bindings"
  }
}
```

每个纳入计划的序列都需要一项用途声明。只有自增列时可省略 `sequence_usage`。没有已绑定默认值的独立序列须使用第二种声明。有其他绑定或用途不明时停止迁移。

[封存算法](../../internal/capture/generators.go)在计划审批后读取动态状态，并扫描全部绑定列。对于步长 1 的已验证形态，先按生成器类型求出源端的安全续接位置。

- 自增列同时读取 `IDENT_CURRENT` 和 `last_value`。新表或 `TRUNCATE` 后的表可能经过 [DBCC CHECKIDENT 重设](https://learn.microsoft.com/en-us/sql/t-sql/database-console-commands/dbcc-checkident-transact-sql?view=sql-server-ver16)。此时 `last_value` 仍为空，直接用 `IDENT_CURRENT` 作为首次取值，允许低于建表种子。已有分配记录时，包括 `DELETE` 清空后再重设的情况，要求两项相等并加 1。无法读取当前位置时阻断。
- 序列保存 `current_value`、`last_used_value`、已调用和耗尽标记。已消耗或已预留的源位置加 1，且不低于声明起点。尚未调用且位置仍等于起点的序列保留起点。

若绑定列有非 NULL 值，再与列最大值加 1 比较，取较大者。加法前先核对上限，耗尽、状态矛盾或无法安全续接时封存返回 3。动态位置、列最大值和最终续接值只进入加密载荷。封存前后复读位置，装载、恢复和验收重新核对源状态。单独预留号段或改变待用的自增值也会使旧封存失效。

## 目标执行与中断处理

[装载器](../../internal/target/dm8/chunks.go)在同一固定物理连接上开启 [IDENTITY_INSERT](https://eco.dameng.com/document/dm/zh-cn/pm/insertion-deletion-modification.html)，显式保留源值。事务提交、回滚和启动失败时均尝试关闭开关，无法确认关闭就丢弃连接。显式 NULL 不触发序列默认值。

[续接步骤](../../internal/target/dm8/generators.go)在所有表回执和外键完成后独立执行。每个步骤绑定运行、审批摘要、目标名称和物理对象编号。使用[达梦序列定义与修改语句](https://eco.dameng.com/document/dm/zh-cn/pm/definition-statement.html)和[自增列函数](https://eco.dameng.com/document/dm/zh-cn/pm/management-table.html)核对状态。按[恢复流程](../recovery/README.md)使用原来的 `run` 和 `resume`。

| `DDL_STEPS` 状态 | 允许的处理 |
| --- | --- |
| `PENDING` | 仅接受仍处于建表种子的自增列或保持原起点的序列。核对全表最大值后写入意图。 |
| `INTENT` | 读回序列已在封存值时直接确认。仍在原起点且需前进时执行 `ALTER SEQUENCE … CURRENT VALUE` 并再次回读。遇到其他值即停止，不猜测、不回拨。 |
| `EXPECTED` | 要求物理身份、定义、绑定列和续接位置都匹配。重建同名对象或消费了号码后禁止沿用旧确认。 |

控制器会在首次认领前写入 `recovery.json`。如在此之前中断，保留现场，由 DBA 核查归属及残留 DDL。切勿通过重建同名对象补齐记录。

`verify.json` 用 `identity_status`、`sequence_status` 和 `generator_states` 记录两次目标目录检查结果、源调用标记、消费者声明、物理身份、结构、绑定值和步骤确认。正式迁移不会试取目标号码，`trial_values_consumed` 为 0。受测 DM8 的 `IDENT_CURRENT` 在首次分配前和刚分配种子时可返回相同值。若有外部取号或回滚写入，即使行数未变化也须重新审计。不得仅凭一次目录读取解除独占。

## 实库复现

[源端目录测试](../../internal/catalog/generators_test.go)覆盖跨 schema 共享、精确大数、只读检查和拒绝访问。[双库 CLI 测试](../../cmd/dbark/generators_dm8_test.go)在一次性目标上通过验收后才试插。试插和直接取号会真实消费号码，销毁整个隔离实例收尾。

| 样例 | 首次自动取值 |
| --- | --- |
| 大于 2⁵³ 的显式历史主键，默认列有手工高值 1114 | 自增 9007199254740994，序列 1115 |
| 两次插入后 `DELETE` 清空并重设为 2000 | 自增 2001，序列 43 |
| 从未插入的表 | 自增 35，序列 8 |
| 新表的自增值重设为 9007199254740995 | 自增 9007199254740995 |
| `TRUNCATE` 后将自增值从 30 重设为 −5 | 自增 −5 |

还覆盖仅序列计划、在起点预留一个值、耗尽、缺少授权、序列调整前后进程退出、同名对象替换、篡改步长和单独取号。连接池测试强制复用同一会话，分别检查提交和回滚后的显式写入被拒绝。

```sh
make integration-generators
CGO_ENABLED=1 DBARK_DM8_INTEGRATION=1 go test -race -count=1 -tags=dm8 ./internal/target/dm8
```

v1 至 v5 计划保留原清单、规则、目标档案及封存格式。复验写入 v5 报告，更新工具前先备份旧报告。以下命令额外用 [#61 合并版本](https://github.com/whynpc9/dbark/commit/de6d57a7b794f277181f7e21c871145c1ef15d4c)创建旧运行，再用当前版读取状态和复验。

```sh
v5=$(mktemp -d)
git archive de6d57a7b794f277181f7e21c871145c1ef15d4c | tar -x -C "$v5"
make -C "$v5" build TAGS=dm8
DBARK_V5_ROOT="$v5" make integration-generators
```
