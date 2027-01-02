# SQL Server DML 触发器迁移到 DM8

[#39](https://github.com/whynpc9/dbark/issues/39) 的范围是已启用的 T-SQL 表 `AFTER` 和视图 `INSTEAD OF` 触发器。用例只在登记的 SQL Server 孪生库与 DM8 沙箱运行。生产源只用于盘点和读取数据，最终目标只做部署和复核。不要给代理提供生产凭据。

## 先分开两次批准

1. 盘点数据对象，保留宿主表或视图、所有底表和受影响表。对每个稍后部署的 `sql_trigger`，在数据计划的 `policy.exclusions` 填写它自己的 `object_id`、`reason` 和 `approval_ref`。保留已有的列类型、结构及其他批准。
2. 运行 `dbark plan`，逐项核对草案中 `exclusion.approval_hash`，把核准的值返回给对应的 `approval_hash`，重新生成计划。初次缺哈希时预计退出 3。示例中的大写占位符须替换为本轮实际值。
3. 复查可执行计划。`deferred_triggers.items` 逐项绑定原始触发器稳定编号、宿主稳定编号和结构指纹、定义摘要及排除批准摘要。只有 SQL Server → DM8、完整清单、宿主自动映射、每个同级子对象均已解释并获准才可延期。约束、索引、默认值继续接受原来的结构检查。程序不能借此绕过数据计划阻断。
4. 按[操作步骤](prog.md#操作步骤)盘点程序、分诊、初始化工作区并登记沙箱和孪生库。按依赖顺序为每个触发器写 `target.sql` 和 `tests/*.yaml`，分别运行 `prog lint`、`prog compile`、`prog test`、`prog review` 和 `prog approve`。发布批准独立核对数据计划中 SQL Server 用 UTF-16LE 计算的定义摘要和工作区中 UTF-8 源文件的摘要。

```yaml
policy:
  exclusions:
    - object_id: TRIGGER_STABLE_ID
      reason: 数据装载和全量核对期间不创建该触发器，程序另审
      approval_ref: DB-39
      approval_hash: REVIEWED_EXCLUSION_SHA256
```

程序审批需要原孪生库和沙箱，通过双端测试并重放相同用例。此线路不接受 `--production-readonly`、`--compiled-only` 或行为差异代替触发器实测。没有孪生库时，触发器不能进入部署包。

## 用例格式 v3

`object` 可写源端限定名或稳定编号。`call.dml` 为一项操作或操作列表，列表按顺序在同一事务内执行。只能操作该触发器登记的宿主和事件。所有列名都由计划解析，数据按原列类型绑定并回读。不能写 SQL、表达式、任意谓词、目标库名称或其他表名。

以下示例更新两行。第一层触发器将更新前后的数量写入 `Events`，第二层触发器累计到 `Totals`。漏掉任何一张表都会使整套用例无效。

```yaml
format_version: 3
object: dbo.tr_lines
cases:
  - name: several
    fixture:
      dbo.Lines: [{id: 1, qty: 2}, {id: 2, qty: null}]
      dbo.Totals: [{id: 1, n: 4}]
    call:
      dml: {op: update, table: dbo.Lines, set: {qty: 8}, all: true, affected: 2}
    observe: {tables: [dbo.Lines, dbo.Events, dbo.Totals], error: true}
```

另一个触发器按语句计次。以下三条语句分别插入两行、删除零行和删除两行。行级实现即使最终清空了 `Imports`，仍会因 `Counters` 的值不同而失败。

```yaml
format_version: 3
object: dbo.tr_statement
cases:
  - name: batch
    fixture: {dbo.Counters: [{id: 1, n: 0}]}
    call:
      dml:
        - {op: insert, table: dbo.Imports, rows: [{id: 1}, {id: 2}], affected: 2}
        - {op: delete, table: dbo.Imports, where: {id: 99}, affected: 0}
        - {op: delete, table: dbo.Imports, all: true, affected: 2}
    observe: {tables: true, error: true}
```

| 字段 | 约束 |
| --- | --- |
| `insert.rows` | 非空行列表，每行给出全部非空列，省略的可空列取 NULL。生成一条多值 INSERT。每例最多插入 1000 行。 |
| `update.set` | 非空列值映射。 |
| `update`、`delete` | 在 `where` 等值映射和 `all: true` 之间选一。多列用 AND 连接，空值生成 IS NULL。 |
| `affected` | 每条语句必填非负整数，最大 100000。插入时须等于 `rows` 的长度。 |
| `observe.tables` | `true` 或完整物理表清单。视图的行写到 `fixture` 中的底表，DML 使用视图名。 |
| `observe.error` | 必须比较错误。用户抛错沿用[过程用例](prog-procedures.md)的消息片段规则。 |

每例 1 至 32 条语句，每条最多 2000 个绑定值。每个事件至少有一次成功、等价、实际影响一行以上的执行。整个触发器至少有一条成功语句在两端**各自实测直接影响两行或更多**。SQL Server 紧随操作读取 `@@ROWCOUNT`，DM8 在同一匿名块读取 `SQL%ROWCOUNT`。触发器内部的写入数、声明值、多条单行之和、仅有错误的用例均不计作多行。报错只能终止最后一条语句，仍要比较错误类别、部分写入和事务结果。存在分支时还须满足[分支覆盖要求](prog.md#覆盖与通过条件)。

当触发器向日志表写入重复主键时，SQL Server 可能在错误 `2627` 后附加通知 `3621`。差分规则 `prog_difftest_v5` 要求同一条语句只有这一个错误和这一个通知，且顺序、级别和状态均匹配实测值。只有事务见证为已回滚、全部表的调用后和回滚后摘要都等于初值时，才把这对消息归为约束错误。额外通知、其他错误组合或消息流中断均不能认定为等价。两端即使都报约束错误，事务状态或部分写入不同也会判为差异。

## 触发语义与隔离

- SQL Server 以语句触发。DM8 可用 `FOR EACH STATEMENT` 或 `FOR EACH ROW` 实现表上的 `AFTER`。将 `inserted`、`deleted` 对应到 `:NEW`、`:OLD` 时，应测试多行更新的新旧值配对和空值。行级 `WHEN` 中写 `NEW` 或 `OLD`，正文中带冒号。语句级正文不允许这些逐行引用。
- 视图只支持数据计划能自动生成、直接依赖物理表的视图。沙箱根据计划重新生成视图，核实定义、列、依赖和实体编号。`INSTEAD OF` 只允许视图上的行级实现。表上的替代触发器、人工覆盖视图和多层视图不在本线路范围内。
- 对写入其他表的触发器，按目录和正文解析出隐式触发关系，先准备下游触发器。直接自写需要服务器 `nested triggers` 和库级 `RECURSIVE_TRIGGERS` 开启。测试应覆盖递归继续和终止分支。互相依赖成环、同一宿主多个启用触发器、指定首末顺序、已停用、复制例外、设置漂移均会阻断。工具不替用户改动源端设置。
- 只接受完整解析、调用者权限、明确绑定当前库内表的受限静态 DML。跨库、动态调用、过程调用、外部动作和未解析访问都被拒绝。源端转换表只接受本地、无模式且无歧义的伪表。`dbo.[deleted]` 等实表仍须独立绑定。
- 孪生库和沙箱均须独占。沿用[过程夹具限制](prog-procedures.md)，参与表须为空且结构一致。宿主和下游表上的活动触发器必须与当前测试链完全相符。孪生库给有插入触发器的表装载初始行时使用不启用 `FIRE_TRIGGERS` 的批量写入。DM8 只在有初始行时临时停用已登记的插入触发器，在装载事务之外恢复并核实启用状态。任何失败均不能记为通过。
- 每例每端各执行两次，校验初始行、调用后全表多重集合摘要、回滚后状态及事务见证。`results/test.json` 的 `trigger` 记录宿主、源设置摘要、时机、粒度、事件和完整物理表顺序，成功用例的 `executed` 记录逐条事件和行数。观察结果使用 `effects`，敏感工作区隐藏值。审阅文件只保留可核查的摘要和计数。

## 发布和恢复

数据演练可选择 `verification.level: sampled` 并沿用逐项核准的触发器排除。演练通过只会得到 `SAMPLED`，不能打包或部署程序。正式迁移须以 `full` 生成并核准新的数据计划，按其哈希完成数据迁移和全量校验。不能把已有演练结果改成全量结论。

按[打包与部署](prog-deploy.md#打包与部署)操作。先完成数据阶段的 `full` 校验，达到 `READY_FOR_CUTOVER` 并保持业务写入关闭。目标账号创建触发器需要 `CREATE TRIGGER`，创建函数和过程需要 `CREATE PROCEDURE`。同一依赖层先函数后过程，同类按稳定编号排序。所有非触发器部署完毕才开始部署触发器，下游先于上游。拒绝普通对象依赖晚期触发器、缺失批准或循环。

程序 DDL 前撤销就绪并登记意图，执行后核实原始正文、专用标记、实体编号、签名、依赖、宿主、事件、时机、粒度和启用状态。中断后保留原凭据和工作区，使用原命令重跑 `prog deploy`。检查已创建但未登记完成的原对象，不覆盖同名实体。普通 `verify` 不补做 DDL。

部署后自动独立核对所有结构和全量数据，包含宿主、视图底表、审计表和嵌套写入的表。`VALID` 但已停用的触发器不能通过复核。复核失败后不能切换。再次独立 `dbark verify --run-dir run --level full` 可脱离程序工作区。开放业务写入或授予业务写权限后，部署和涉及目标命名空间的清理均被拒绝。

实测条件、变异和版本判定见[触发器证据](../evidence/programmability/triggers.md)。
