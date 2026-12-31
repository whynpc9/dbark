# SQL Server → DM8 结构语义

对应 [#14](https://github.com/whynpc9/dbark/issues/14) 和 [PRD 第 6.3、7.4 节及 F04、F05、F09、F10](../../PRD.md)。在 SQL Server 2022 CU27 与 [DM8 244896 单机原生模式](../dm8/README.md)上实测。本节记录 inventory v3、plan v5、verify v4 基线。当前版本与新增规则见[自增列与序列](../generators/README.md)。使用前请确认实测环境、授权和应用契约。

## 支持范围

[目录读取](../../internal/catalog/structure.go)把主键放在表内，唯一约束、外键、CHECK、默认约束和显式索引各有对象 ID。生成列使用表 ID 和源目录列序号。对象指纹保留有序键、方向、引用列、动作、NULL 规则和验证状态。表指纹包含排序后的成员指纹，保留重复次数。厂商自动命名、表达式中多余的空白和目录行顺序不影响语义指纹。整份清单仍保留对象原名和标识，重命名后应重新审批。

| 项目 | 当前可执行范围 | 其他情况 |
| --- | --- | --- |
| 主键 | 单个非空整数，正序 | 复合主键和降序主键沿用原限制 |
| 唯一约束 | 正序非聚簇整数键 | 任何可能出现全 NULL 的键都需要单独审批 |
| 显式索引 | 普通或唯一的非聚簇整数键，保留列序和 ASC/DESC | 过滤、INCLUDE、表达式键、禁用、忽略重复、重复显式索引、特殊布局和超出 16 列的键阻断 |
| 外键 | 同类型整数，按顺序引用已映射的主键或唯一约束，MATCH SIMPLE，立即生效 | 允许 NO ACTION、CASCADE 和可空列上的 SET NULL，其他动作、缺少依赖和复制例外均阻断 |
| 默认值 | 符合目标列范围的有符号整数常量 | v5 不生成字符串、序列、函数和超范围常量的 SQL。v6 另支持[指定序列默认值](../generators/README.md) |
| CHECK | INT 列、整数、加减乘、比较、IS NULL、IS NOT NULL、AND、OR、NOT | 隐式文本转换、函数、跨对象表达式等阻断 |
| 生成列 | 确定且精确的 INT 表达式，普通 INT 列和整数常量的加减乘 | 保留列的可空性。持久化转虚拟、改作普通列均需审批，不支持的表达式仍阻断 |

[SQL Server 唯一约束](https://learn.microsoft.com/en-us/sql/relational-databases/tables/unique-constraints-and-check-constraints?view=sql-server-ver16)限制重复的 NULL 键。[隔离探针](../../internal/target/dm8/structure_probe.go)分别向唯一约束和唯一索引写入重复的全 NULL 与部分 NULL 组合。受测 DM8 允许前者，对其余值相同的部分 NULL 重复键报 -6602。因此所有键列都可空时，计划标记 `behavior_changed`。至少有一列非空时，不存在全 NULL 的组合。两条路径均保持唯一性，均需实际装载和验证。

[索引目录](https://learn.microsoft.com/en-us/sql/relational-databases/system-catalog-views/sys-index-columns-transact-sql?view=sql-server-ver16)中的非键包含列、键顺序和方向分别记录。文本键的大小写、重音、尾空格、空串和编码后长度尚无等价证据，按对象阻断。普通文本列仍按[类型映射](../types/README.md)审批。不会根据当前数据无冲突推断未来规则一致。

## 逐项审批

1. 用 [inspect 和 plan](../../README.md#sql-server--dm8-检查与规划)生成清单和审阅计划。检查 `objects[].rule`、`columns[].generated`、`bindings` 和 `target_structure.items`。缺少 `integer_structure` 实测证据时不能执行。按 `structure_changes` 和外部审批记录填写申请。
2. 以下片段中的 ID 为占位符。约束或索引用自身 `stable_id`。生成列使用所属表的 `stable_id` 和 `column_ordinal`，按目录中的原始序号填写。

```yaml
policy:
  structure_approvals:
    - object_id: "<唯一约束或唯一索引的 64 位 ID>"
      action: accept_nulls
      approval_ref: DB-14-NULL
    - object_id: "<外键或 CHECK 的 64 位 ID>"
      action: validate
      approval_ref: DB-14-VALIDATE
    - object_id: "<表的 64 位 ID>"
      column_ordinal: 7
      action: materialize
      approval_ref: DB-14-STORED
```

3. 在新目录生成草案。退出 3 时核对每项 `impact` 和 `approval_hash`。`accept_nulls` 允许未来出现重复的全 NULL 键。`validate` 要求在目标启用源端禁用或未受信的约束，并验证全部行。`materialize` 保存当前值，未来写入需由应用负责。`virtualize` 将持久化结果改为按需计算。审批不能许可无效数据，也不能覆盖未绑定、已排除或超出语法范围的依赖。
4. 外部批准后，将相应小写 64 位 `approval_hash` 补到同一申请中，重新生成计划并保存最终 `plan_hash`。摘要绑定清单、源对象、目标语义、名称、命名空间、环境、策略和审批引用。重复、过期或无对应对象的批准均不能放行。`allow_lossy` 仍须为 `false`。

## 执行与验收

- [解析器](../../internal/sqlsyntax)先校验完整表达式。[受控表达式](../../internal/structure/expression.go)只保留已识别的操作、列和整数，再由[规划器](../../internal/plan/structure.go)绑定物理列名和类型。未接受的定义只记录拒绝原因和摘要。函数依赖可按 `bindings[].object_id` 查找原对象。不要把清单、哈希或审批工件视为公开数据。
- 装载前创建主键、唯一约束、CHECK 和索引。默认值按列绑定，普通列显式写入 NULL。DM8 对裸列别名虚拟表达式报 -2026，等价 INT 别名渲染为加零。虚拟生成列标记 `target_bind=generated_read_only`，跳过写入，完整参与源扫描、封存和目标回读。已批准的物化列正常写入并回读。
- 全部表回执完成后才添加外键。装载到验收结束前保持目标独占、源端冻结。含索引时预检 `CREATE INDEX`。外键需可读取本用户的 `DBMS_METADATA.GET_DDL`，无需读取 SYS 私有表。DDL 见[达梦定义语句](https://eco.dameng.com/document/dm/zh-cn/pm/definition-statement.html)。
- DM8 的 DDL 可能隐式提交。外键先登记 `PENDING`，执行前记 `INTENT`，确认后记 `EXPECTED`。[恢复](../../internal/target/dm8/structure_steps.go)核对归属、物理编号、步骤摘要和目录。新运行在发布索引或外键前保存独立的物理编号。未决步骤存在时核对完整定义，尚未记录编号且对象确实缺失时才建。已有编号的对象缺失或同名对象定义不符会停止。建表和索引中断按[准备阶段协议](../ownership/README.md)协调。
- [目标目录回读](../../internal/target/dm8/structure.go)核对键顺序、表达式、方向、唯一性、可延迟性、启用与验证状态。删除动作来自目录，更新动作通过完整的元数据 DDL 标记序列核对，元数据文本永不执行。全表复查 CHECK 违规行、孤儿外键和重复键。复合条件 `NOT (price > 0 AND (units IS NULL OR units >= 0))` 在受测 DM8 有索引时曾误选 `units=NULL` 的合法行，验证器按 SQL 三值逻辑在语法树上反转比较。
- 复核 `verify.json` 的 `constraint_status`、`structure_changes`、表的源与目标结构指纹、`target_structure.members` 的计划与实测指纹及验证结果。`object_coverage` 统计扫描表，`scope.approved_scope` 还包含成员对象。批准的结构差异通过时结论为 `passed_with_approved_changes`。批准不能令缺失回执、数据差异或结构变化通过。

## 复现

用获授权的本机容器运行 `make integration-structure`。[SQL Server 实验](../../internal/catalog/structure_test.go)覆盖自动命名、格式归一、依赖、特殊索引和启用状态。[迁移实验](../../cmd/dbark/structure_dm8_test.go)包含两张业务表、六项批准、两种未决外键恢复路径以及同名错误定义的拒绝。改动外键动作、CHECK 表达式、索引方向、默认值、生成表达式、索引唯一性和约束启用状态时均应返回 6。原索引改名后改回仍可通过，删除后按原定义重新创建会因物理编号变化而继续阻断。

既有 v1–v4 计划按原版本重新检查源端和审批，不自动升级。当前复验会写入 v5 报告，升级前请归档旧报告。以下命令额外复验 #60 版本创建的 v4 运行。

```sh
v4=$(mktemp -d)
git archive 0354bf60303d33f3e5155ce594f9b46f6bc3cab0 | tar -x -C "$v4"
make -C "$v4" build TAGS=dm8
DBARK_V4_ROOT="$v4" make integration-structure
```
