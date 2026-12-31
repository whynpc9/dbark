# SQL Server → DM8 检查与规划

对应 #7 和 PRD T101、T102、T103 的普通表子集。2026-12-31 在 Linux amd64、Go 1.27.4、CGO 关闭的环境验证。两端版本、构建和驱动归档见[源端实测](../source/README.md)和 [DM8 实测](../dm8/README.md)。

下文记录 #7 的 v1 基线。新建计划使用 v4 清单和 v6 计划，先阅读[名称与范围审批](../scope/README.md)、[结构语义](../structure/README.md)及[自增列与序列](../generators/README.md)。列映射、实测容量、结构收窄和行为审批见[核心类型规则](../types/README.md)。

## 范围和判定

- `inspect` 用 SQL Server 2022 目录，连接固定在同一会话。读取 `sys.objects`、`sys.tables`、`sys.columns`、`sys.types`、`sys.xml_schema_collections`、主键索引、策略与权限，排除系统对象。主键记入表结构，独立列出其他用户对象和辅助索引。只读元数据，不查询业务行、键边界、表达式正文或默认字面量。检查期间应避免并发 DDL，冻结后仍须核对源身份和结构。
- 权限检查需要数据库级 `VIEW DEFINITION` 和范围内表、视图及列的 `SELECT`。只有 schema 权限无法确认范围外策略的可见性。登录令牌上的显式定义拒绝可能使对象彻底不可见，保守地记为全库缺口。缺少权限、不可见 schema、行级安全策略和加密定义都会使 `inventory_complete=false`。这仅反映已做的目录检查，仍需 DBA 核对预期对象清单。
- 自动生成普通表的目标 DDL。只接受一个非空整数主键，列为 `tinyint/smallint/int/bigint`、`char/varchar/nchar/nvarchar` 的有限长度声明以及 `decimal/numeric(p,s)`，其中 `1 ≤ p ≤ 38`，`0 ≤ s ≤ p`。无符号 `tinyint` 用 `SMALLINT` 加范围约束。字符宽度取源字节数，Unicode 类型除以二。目标显式使用 `CHAR(n CHAR)` 和 `VARCHAR(n CHAR)`。源端按字节或 UTF-16 单元计长，目标按字符补空格。装载前须逐值检查定长填充、编码、单值和整行大小，无法原样写入时阻断。
- 列出但阻断用户定义类型（含表类型）、用户 XML 架构集合、视图、sequence、默认值、额外约束或索引、分区表、时态表、生成列、identity、无键表、复合键及其他超出范围的类型或对象。对这些对象记录已读取的结构和阻断原因，指纹不承诺未读取的表达式语义。SQL 标识符分段引用，双引号转义。单个源 schema 映射到 `target.namespace`。跨 schema 需要映射审批，同名表冲突、控制对象名和超长名称阻断。v1 没有排除审批入口，不能自动产生 `excluded`。
- `plan` 读取本地档案和同目录 `evidence.json`，验证档案自身、环境指纹、驱动锁与证据文件的绑定。采用同事务逐行参数写入和目录协调 DDL 路径。`target.required_capabilities` 列出必要条件。缺失、仅有文档或没有对应观察的能力会列在 `target.unverified`，已有实测反例的能力列在 `target.unsupported`。已绑定的档案记录其受测平台和模式，部署时必须核验实际环境。文件摘要只用于完整性比对，审批方须确认档案来源可信。
- `auto` 表示可按当前规则规划，`override_required` 表示待映射，`blocked` 表示超出范围或明确失败，`unverified` 表示尚缺证据。仅所有对象都是 `auto` 且范围非空时 `executable=true`。报告中的候选 DDL 可供审阅，整份计划的门禁不可分拆。任何阶段均保留 `ready_for_cutover=false`。

## 哈希协议 v1

摘要使用小写十六进制 SHA256。输入为 UTF-8、无缩进、无尾换行的 Go `encoding/json.Marshal` 输出，字段按版本化结构体的声明顺序，map 按键排序。只接受一个符合类型的 JSON 文档，拒绝重复键、未知字段、大小写别名、缺少必填字段、null、越界整数和浮点形式的整数。精确数字使用整数或 `json.Number`，不经浮点转换。

1. [清单](../../internal/catalog/inventory.go)的 `stable_id` 对源类型、服务器名称摘要、数据库、schema、种类、父对象和名称组成的有序字符串数组取摘要。服务器名与库名不能证明全球唯一，恢复副本和同名实例仍需运营证据。`structure_fingerprint` 对 `Structure` 取摘要。列按目录序号排序，主键按键序保留，特征按名称排序。`inventory_hash` 覆盖 `Snapshot`，其中 schema 名、权限缺口及对象分别按名称、范围和原因、`stable_id` 排序。
2. [计划](../../internal/plan/plan.go)的 `plan_hash` 覆盖 `Contract`，包括源范围、清单摘要与结构、目标档案 ID、能力要求、规则和策略、名称映射、对象裁决、分块目标、执行顺序、数据前提、校验标准及 `ddl.sql` 的精确字节摘要。对象按 `stable_id` 排序，DAG 保留执行顺序。JSON 排版、成员顺序、创建时间、`display_order`、自哈希和运行时并发或批次设置不参与。`status` 与切换标志按阶段另行检查。改动外部 SQL 的空白也会使其文件摘要失效。
3. `plan.json` 在 `ddl.sql` 之后写入。读取时需提供审批方保存的期望哈希，核对计划、自哈希和相邻 SQL。重新生成的档案有新的证据时间和档案 ID，属于不同的输入。单份清单、计划或 DDL 上限 64 MiB，档案和证据各 4 MiB。旧版本没有这两种审批工件，后续改变语义编码须升级协议并重新审批。

## 可复现实验

| 命令 | 可独立核对的行为 |
| --- | --- |
| `make test` | [手写计划向量](../../internal/plan/testdata/contract-v1.json)按 ID 排序后摘要为 `e5ca634dcc37938e097fc32414d13c7f3770522167c2469f78f8b6912ed8aafa`。另测 [int64 上界及 38 位小数](../../internal/artifact/json_test.go)、修改 SQL 和替换档案。 |
| `make integration` | [CLI 进程](../../cmd/dbark/planning_test.go)用受限账号连接 SQL Server 2022 CU27。列权限拒绝、隐藏整表、RLS 和不支持的结构均有报告。分别在普通表之外加入表类型或用户 XML 架构集合，两种情形均裁决为 `blocked` 并返回 3。清空两端连接变量后离线重排清单，计划哈希和 DDL 不变。 |
| `make integration-dm8` | [独立测试](../../internal/plan/dm8_integration_test.go)使用获授权的隔离 DM8 镜像，以 disql 执行生成的 DDL，再原生回读主键、整数下界、38 位小数、空串、NULL、中文、emoji 与尾空格。只有测试装置执行脚本。 |

2026-12-31 核对[有效权限函数](https://learn.microsoft.com/en-us/sql/t-sql/functions/has-perms-by-name-transact-sql?view=sql-server-ver17)、[安全谓词可见性](https://learn.microsoft.com/en-us/sql/relational-databases/system-catalog-views/sys-security-predicates-transact-sql?view=sql-server-ver17)、[表类型目录](https://learn.microsoft.com/en-us/sql/relational-databases/system-catalog-views/sys-table-types-transact-sql?view=sql-server-ver17)、[内置 XML 集合](https://learn.microsoft.com/en-us/sql/relational-databases/xml/reference-the-built-in-xml-schema-collection-sys?view=sql-server-ver17)和 [DM8 标识符、精度与记录限制](https://eco.dameng.com/document/dm/zh-cn/pm/programmer-overview.html)。这些文档用于确定保守边界，实测结论以表中实验为限。
