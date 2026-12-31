# SQL Server → DM8 名称与范围审批

对应 [#13](https://github.com/whynpc9/dbark/issues/13) 和 [PRD 第 1.4、5.1、5.2 节及 F06、F08](../../PRD.md)。本节记录 inventory v2、plan v4 和 verify v3 基线。新增规则见[结构语义](../structure/README.md)与[自增列及序列](../generators/README.md)。运行命令见[操作说明](../../README.md)。

## 核对清单

下面列出一个示例库的全部四个对象。把这些字段合入[配置样例](../../examples/migration.yaml)，保留凭据引用和目标档案路径。`source.schemas` 选中三个对象。`dbo.logs` 仍出现在整库清单里。

```yaml
source:
  schemas: [sales, archive]
  expected_objects:
    - {schema: sales, kind: table, name: orders}
    - {schema: archive, kind: table, name: orders}
    - {schema: archive, kind: view, name: old_report}
    - {schema: dbo, kind: table, name: logs}
target:
  namespace: MIGRATION_TARGET
  schema_mappings:
    - {source: sales, prefix: s_}
    - {source: archive, prefix: a_}
policy:
  prefix_approval: {approval_ref: MAP-13}
```

- `inspect` 先取整库可见的用户对象标识，再读取所选 schema 的详细结构。省略 `source.schemas` 时选中全部可见用户对象。每项按目录原名填写 `schema`、`kind`、`name` 和适用的 `parent`。例如表 `orders` 上的普通索引写作 `{schema: sales, kind: index, parent: orders, name: ix_date}`。外键、默认约束等子对象也要填写父对象。主键随表记录。不要拼接或自行解析带点号的名称。
- `source.expected_objects` 可由 DBA 提供，内容应独立于本次发现。它覆盖整库，包括过滤范围之外和准备排除的对象。显式 `[]` 表示预期没有对象。省略时用可见目录作基准，报告记为 `visible_catalog`，并标记 `independent_database_checklist` 未核实。更改清单须重新 `inspect`。
- 核对 `inventory.json` 中 `discovery.database_objects`、`missing_objects`、`unexpected_objects` 和 `permission_gaps`。清单差异、缺少数据库级 `VIEW DEFINITION`、显式拒绝、对象或列不可读、定义不可见或已加密、[行安全谓词](https://learn.microsoft.com/en-us/sql/relational-databases/system-catalog-views/sys-security-predicates-transact-sql?view=sql-server-ver16)等使 `inventory_complete=false`，退出 3。目录查询被拒绝时保留已见对象。清单缺项表示未观察到，无法据此确认对象不存在。
- 有视图、默认值等表达式时还要能读取 [sys.sql_expression_dependencies](https://learn.microsoft.com/en-us/sql/relational-databases/system-catalog-views/sys-sql-expression-dependencies-transact-sql?view=sql-server-ver16)。[目录读取器](../../internal/catalog/details.go)记录目录依赖和可见定义的摘要，避免存储 SQL 正文。摘要用于检测定义变化，不能证明表达式等价。时态表与历史表、分区、内存优化、图、外部表、ledger 等特征留在清单中，不自动展开。

## 审批前缀与排除项

1. 首次运行 `plan` 时，核对 `objects[].name_mapping`、`target_name`、`bindings` 和 `scope.schema_mappings`。每个选中的 schema 都要显式映射。单 schema 保留原名可只填 `source`。多个 schema 必须各有非空且互异的前缀。使用任何前缀都需提供 `policy.prefix_approval.approval_ref` 并审阅 `scope.prefix_approval.approval_hash`。上例中两张表对应 `"MIGRATION_TARGET"."s_orders"` 和 `"MIGRATION_TARGET"."a_orders"`。
2. 示例中的视图不能自动迁移。若审批人决定另行部署，在同一个 `policy` 下添加下面的申请。用视图的 `stable_id` 替换示意值。原因需为非空、无控制字符、最多 512 字节的文字，会写入计划和校验报告，勿填写凭据、SQL 或行值。

   ```yaml
   exclusions:
     - object_id: "<old_report 的 stable_id>"
       reason: "历史报表由应用组独立部署"
       approval_ref: EXC-13
   ```

3. 重新用新目录生成草案。缺审批时退出 3，保留计划。逐项复核 `objects[].exclusion`。外部审批完成后，在各自申请中加入 `approval_hash`，分别使用对应的前缀摘要和排除摘要。使用小写 64 位十六进制字符串。记录引用以字母或数字开头，限 1–128 个 ASCII 字母、数字、点、下划线、斜杠和连字符。
4. 在新目录生成最终计划，确认 `executable=true`，独立保存 `plan_hash`。摘要绑定清单、规则、目标档案、命名空间、映射和审批引用。排除还绑定对象 ID、结构指纹及原因。审批人身份由外部系统和工件访问控制保证。[类型行为](../types/README.md)和[逐列转换](../transformations/README.md)各自审批。更改原因、映射或清单后，旧批准不能授权新的内容。

排除只作用于指定对象。没有审批的解析失败、未支持对象、空执行范围、清单缺口以及保留对象对排除项的依赖都会阻断执行。排除一个子对象也不会自动消除父表上的未支持特征。

## 名称和依赖

[名称规划器](../../internal/plan/names.go)先组合前缀与表名。默认保持原拼写，双引号成对转义，每段独立引用。按[已测原生模式](../dm8/README.md)的 UTF-8 字节数计长。超过 128 字节时截取不超过 111 字节的最长完整字符前缀，再附加下划线与完整候选名 SHA-256 的前 16 个小写十六进制字符。列名按相同算法独立处理。命名空间是已指定的账号名，超长时直接阻断。

- 按 NFKC、Unicode 大小写折叠、再次 NFKC 生成比较键。缩短前后分别检查对象间和表内列间冲突，保守拒绝大小写或归一化等价的拼写。比较键不参与存储内容转换。不同长名若只共享截断前缀且最终无冲突，可以并存。
- 普通关键字如 `SELECT` 可引用。控制表名、[达梦定义语句](https://eco.dameng.com/document/dm/zh-cn/pm/definition-statement.html)禁止的表名后缀和[SQL 附录](https://eco.dameng.com/document/dm/zh-cn/pm/sql-appendix.html)列出的特殊伪列名会被拦截。保留名称不通过自动加序号绕开。
- 外键、视图、默认值和 sequence 的 `bindings` 按目录标识关联目标限定名，已知目标列序号时带上同一映射中的列名。`unresolved`、`outside_scope` 和 `excluded` 都会阻断依赖它的保留对象。v4 只记录这些关联。v5 可执行部分整数默认值及外键。v6 加入单列绑定的序列默认值。
- 源扫描和规范值编码保留源名，目标 DDL、绑定写入、事务内回读、恢复与全量校验共用物理名。计划读取复算名称与审批，执行前还会重查源目录并重建计划。

## 读校验报告

`verify.json` 的 `scope` 以稳定 ID 记录下列集合，按清单和计划回查。`expectation_basis=operator_checklist` 表示已使用独立预期清单。

| 字段 | 上例成功排除视图后的内容 |
| --- | --- |
| `database_expected` | 全库预期四项 |
| `database_observed` | 实际发现四项 |
| `outside_selected_schemas` | 未选中的 `dbo.logs` |
| `approved_scope` | 两张 `orders` 表 |

`excluded_objects` 保留被排除的视图 ID，`exclusions` 同时保留原因和审批证据。`scope_complete=true` 仅在批准范围全部通过独立 full 校验后给出，整库仍有一张表和一个视图未迁移。

`discovery.environment` 记录源端版本类型、兼容级别、排序规则、代码页、时区、表和视图数量、客户端平台及能从构建信息核对的驱动。源版本见 `source.product_version`，目标版本、模式、驱动和会话设置见绑定的目标档案。`scope.unverified` 汇总尚未核实的启动条件，例如最大表、行和单值，冻结责任与窗口，磁盘、日志、临时空间，专用 schema、控制表与暂存权限，网络及 TLS 细节。配置预算不能证明实际容量。校验报告沿用 `environment_unverified` 披露这些项，另用 `unverified` 标记本轮校验本身的缺口。操作员仍需核实环境并决定切换。

检查端平台仅用于披露。`inventory.json` 的 `discovery.environment.client_platform` 和 `plan.json` 的 `scope.source_environment.client_platform` 保留运行 `inspect` 的客户端平台。计算 `inventory_hash` 和 `plan_hash` 时将副本中的该值置为空字符串。换一台客户端复查相同的源目录时，前缀和排除审批仍然有效。源驱动、排序规则等信息仍参与摘要。DM8 执行端仍须匹配目标档案已实测的平台、工具链和驱动。

## 复现和兼容性

2026-12-31 使用 Go 1.27.4、Linux amd64、CGO 关闭、SQL Server 2022 CU27 和 DM8 244896，在获授权的隔离环境运行。准备要求见[源端](../source/README.md)和[目标端](../dm8/README.md)。

- `make test` 覆盖[配置校验](../../internal/config/config_test.go)、[整库清单一致性](../../internal/catalog/discovery_test.go)、[名称冲突与审批](../../internal/plan/names_test.go)和[排除边界](../../internal/plan/scope_test.go)。
- `make integration-scope` 运行[受限 SQL Server 账号测试](../../internal/catalog/sqlserver_test.go)。覆盖不可读的目录和表达式依赖、被隐藏的视图、加密定义、跨 schema 行过滤与历史表。
- 同一命令的[双库测试](../../cmd/dbark/scope_dm8_test.go)核对整库十项、所选八项、批准三项、排除五项。未映射同名表时无 DDL。批准后分别读回 11 和 22，长中文表名、主键和经批准的时间转换均通过恢复及校验。更改排除原因后装载与恢复均返回 7。向目标加一行后校验返回 6，`scope_complete=false`，五项排除记录仍在。
- 双库测试将检查端平台模拟为 `windows/amd64`，由 `linux/amd64` 执行封存、装载、恢复和校验。该实验只验证跨客户端重查时的摘要一致性，Windows 实机连接仍需另行验证。[审批回归测试](../../internal/plan/scope_test.go)还验证了改变源库排序规则会使旧审批失效。

既有 v1–v3 计划保留原清单、配置、审批、目标档案和编码。重验时识别匹配的旧报告，生成包含范围披露的报告，标明 `legacy_selected_only`，不补造整库范围。旧程序不能读取新报告，升级前请归档旧报告。需要新映射、预期清单或排除时，重新检查、审批和封存。v1 和 v2 的复现见[类型](../types/README.md)与[转换](../transformations/README.md)实验。以下命令增加从 #59 创建的 v3 运行复验。

```sh
v3=$(mktemp -d)
git archive 1a5e1068002bfd85bd320e9307d4cac6acf9fcae | tar -x -C "$v3"
make -C "$v3" build TAGS=dm8
DBARK_V3_ROOT="$v3" make integration-scope
```
