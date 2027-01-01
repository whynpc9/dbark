# PostgreSQL → KingbaseES 表、结构与视图迁移

对应 [#25](https://github.com/whynpc9/dbark/issues/25)、[#26](https://github.com/whynpc9/dbark/issues/26)、[#27](https://github.com/whynpc9/dbark/issues/27) 和 [PRD 的块级恢复要求](../../PRD.md#14-验收清单与故障注入)。2027-01-01 在 Linux amd64、Go 1.27.4、CGO 关闭的环境中，使用独立的 PostgreSQL 17.6 和 KingbaseES V009R002C012 pg 模式单机实例。两端直连主库，校验证书及主机名，使用 UTF-8 和 UTC。实测范围限于隔离小库。生产容量、故障转移和其他客户端平台仍需现场验证。

完整的 [T303 试点记录](../pilot/postgresql-kingbasees/README.md)和[操作手册](../../docs/postgresql-kingbasees-pilot.md)另列整库清单、黄金值、46 项验收、恢复决策和人工交接步骤。

## 可以迁移哪些表

- 支持普通永久表，整数主键可以由一列或多列 `smallint`、`integer`、`bigint` 组成，最多 16 列。空表保留零行证据。单列整数主键按范围读取，复合主键表和无键表按默认的 `policy.no_stable_key: table_spool` 加密暂存并以多重集校验，保留重复行。请为 `security.spool_dir` 预留空间。目标标识符最长 63 个 UTF-8 字节，控制表和 `dbk_pk_` 前缀保留给工具。
- 支持布尔、`text`、`varchar`、`varchar(n)`、`bytea`、`uuid`、`numeric`、`timestamp`、`timestamptz`、`time`、`json` 和 `jsonb`。每行按 1 MiB 暂存帧上限及配置中的值、行、批和块限额预检。两端 SQL 在传给驱动前检查整行长度。预留 4 字节帧头，每个整数、布尔、UUID 分别预留 9、2、21 字节，其余列预留 5 字节加实际字节数。超限拒绝整行，禁止截断或跳过。
- 暂不执行例程、触发器、物化视图或用户定义类型。数组的维度、下界、元素顺序和 NULL，范围及多范围的子类型、开闭边界、空和无界，枚举顺序、域约束、复合字段及扩展版本与依赖都可能影响语义。清单的 `columns[].postgresql` 记录类别和需审核的语义，这些列阻断整表，不会按文本复制。
- 大对象属于整库。清单在 `discovery.large_objects` 中独立列出 OID 与内容长度，包括零长度及没有引用的对象。无权读取 `pg_largeobject` 时长度未知并报告缺口。只要发现内容就阻断计划。`oid` 列及直接基于它的域或数组单独标记为潜在引用，需业务方确认引用映射。普通整数列不推断为引用。检查目录不扫描业务行，也不把大对象内容写入清单。
- 只接受 `frozen_writes`、v1 停写证据和 `full` 校验。此次不支持自动接管、覆盖或清理既有对象。目标角色和命名空间须由 DBA 独占保管，校验完成前不得向业务开放。

## 精确值与结构审批

| 类型 | 写入和校验约定 |
| --- | --- |
| `numeric` | 保留精确十进制文本，按数值等价比较，忽略小数尾零并统一正负零。支持无声明精度、1 至 1000 位精度和原生 `NaN`。目标拒绝数值正负无穷，源端预检退出 3。 |
| `timestamp`、`timestamptz`、`time` | 会话固定 ISO 和 UTC。分别保留本地日期时间、UTC 瞬间、日内时刻，最多 6 位小数秒。保留公元前年份及 `24:00:00`。时间无穷阻断。源 `timestamptz` 不含原始时区名。 |
| `bytea`、`uuid` | 二进制使用十六进制参数和 `decode`，区分零字节、空值和 NULL。UUID 按 16 字节网络序读回。 |
| `json` | 保留原始 UTF-8 文本，包括空白、重复键和数字拼写。JSON 的 `null` 与 SQL NULL 分开。 |
| `jsonb` | 使用源数据库已规范化的表示。重复键保留最后一个，键重新排序，空白和指数数字可能改写。目标原生解析后以 `::text` 精确比对，任何额外差异都阻断。两种 JSON 均不经 Go 浮点解码。 |

分区与继承按物理关系逐表 `FROM ONLY` 计数和读取。分区根及中间节点在目标是空表，叶表持有各自的行，继承父表保留自身的行，多重继承的子表只有一个迁移条目。选择不完整、排除某个关联表、正在分离的分区都会阻断。展平后，查询父表不会包含子表数据，后续写入不再自动分区，跨分区约束也不会自动维持。需为每个相关表批准 `flatten_hierarchy`。

目标不接受负尺度或大于精度的尺度。`numeric(5,-2)` 映射到 `numeric(7,0)`，`numeric(3,6)` 映射到 `numeric(6,6)`，所需精度超过 1000 时使用无精度声明的 `numeric`。封存仍校验源域。后续写入的舍入规则或取值范围会改变，需为每列批准 `remap_numeric`。

先生成草案，核对 `structure_changes` 和影响，再按实际对象填写配置。以下占位符需替换为计划中的对象标识与审批单号。

```yaml
policy:
  structure_approvals:
    - object_id: "<表的 stable_id>"
      action: flatten_hierarchy
      approval_ref: "OPS-26"
    - object_id: "<含特殊尺度列的表的 stable_id>"
      column_ordinal: 3
      action: remap_numeric
      approval_ref: "OPS-27"
```

在新目录运行 `plan`，核对每项 `impact` 与 `approval_hash`，经批准后在对应条目下补入该摘要，再次生成最终计划。目标环境、名称、源清单或审批引用改变会使原批准失效。未批准的变更退出 3。通过全部校验后，含此类审批的报告结论为 `passed_with_approved_changes`。

## 约束、默认值与视图

- 普通 B-tree 和唯一索引支持最多 16 个整数键，保留键序、升降序和对应的默认 NULL 排序。约束与索引使用由对象标识派生的目标名，按计划的 `name_mapping` 核查。部分索引、表达式索引、INCLUDE、非默认操作符类、文本排序比较等逐项阻断。不能通过单独排除索引让所属表悄悄丢失约束。
- 金仓本次实测允许普通唯一键包含多行 NULL。源为 `NULLS DISTINCT` 时使用原生唯一性。源为 `NULLS NOT DISTINCT` 且存在可空键列时，即使当前数据没有重复，也会报告 `behavior_changed`。放宽后，包含任一 NULL 的复合键可以重复。业务方接受该变化时，使用唯一约束或唯一索引的 `stable_id` 和 `action: accept_nulls` 逐项审批。所有键列均非空时不需要这项变更。
- 支持同类型整数列之间的即时 `MATCH SIMPLE` 外键，引用主键或已验证的唯一键，操作限 `NO ACTION`、`CASCADE` 或可空列上的 `SET NULL`。全部表回执齐备后在同一事务内建立并验证外键、登记最终结构摘要及 `DATA_LOADED`。源端 `NOT VALID` 外键或 CHECK 须以对应约束的 `action: validate` 批准全量生效，已有违规数据仍会使装载失败。延迟约束、停用或异常的外键触发器会被阻断。
- 支持范围内的整数常量默认值、直接引用序列的 `nextval` 默认值，以及以 `integer` 列和整数字面量构成的受控 CHECK 和存储生成表达式。生成列由目标计算，校验会逐行纳入摘要。装载显式绑定所有普通列，包括 NULL。调用自定义函数的表达式保留目录依赖，排除函数或只选择部分 schema 不能绕过依赖检查。
- `view_subset_v1` 支持绑定到目录的列投影、别名、基本过滤和连接、受限整数运算和分组聚合。视图按依赖顺序在装载前编译，核对列名、类型、依赖和定义摘要。引用展平层级的视图会阻断。人工覆盖使用[同一审批文件格式](../../README.md#视图转换与验收)，SQL 必须是绑定到批准目标对象的单条 SELECT。默认用完整多重集比较结果，`verification.views: compiled` 只报告编译通过。离线包携带独立源结果证据。

## 序列冻结与恢复

只迁移经过验证的正步长、非循环整数序列。保留起点、步长、上下界、缓存、普通 `OWNED BY` 关系和所有已解析的默认值绑定。阻断身份列内部序列、负步长、循环、用户未纳入的引用与不透明消费者。源账号需有每个序列的 `SELECT` 权限。检查和封存都不会向源库申请试用号码。

源端停写也须停止后台作业、应用直接取号和批量预分配，确保旧会话不会继续使用已缓存的号码。`last_value` 可能已经指向缓存末端，保留安全边界会留下间隙。`is_called=false` 时从记录值本身开始，已调用时先前进一个步长，再按相同步长跳过全部绑定列的合并最大值。结果溢出序列或任一消费者的整数范围会阻断封存。

包含序列时，在下方 v1 停写证据中增加以下字段。`sequence_usage` 必须逐个列出计划内序列的 `stable_id`。仅由目录中已识别的默认值消费时选第一种。涉及直接取号时，须确认所有其他绑定已列入计划，选择第二种。

```json
{
  "generators_frozen": true,
  "sequence_usage": {
    "<仅由默认值引用的序列 ID>": "catalog_defaults_only",
    "<允许应用直接取号的序列 ID>": "direct_calls_no_other_bindings"
  }
}
```

序列调整与数据事务分开。工具先检查所有绑定列的目标最大值，再对未动过的目标序列执行 `setval(..., false)` 并读回。即使进程在登记前中断，已写入的目标位置也可能生效。恢复只接受原始起点或已封存的续接值，发现目标已取号、对象被替换或处于其他位置就停止。正式迁移不会调用目标 `nextval` 试取号。

## 操作步骤

使用[配置样例](../../examples/postgresql-kingbasees.yaml)，按现场修改 schema、命名空间和路径。准备与目标环境相符、来自同一轮探测的 [profile.json](../targets/kingbasees/profile.json) 与 [evidence.json](../targets/kingbasees/evidence.json)。命令默认不链接厂商驱动。构建要求见[目标探测说明](../targets/README.md)。

- 源端用专用只读账号，授予数据库连接、所选 schema 的 `USAGE`、表、视图和序列的 `SELECT` 及 `pg_catalog.pg_control_system()` 的 `EXECUTE`。行级安全、清单缺项、集群身份不可见或权限不全时必须核查 `permission_gaps`。只读连接无法替代停写。
- 目标准备由同名小写登录角色拥有的空 schema，保留默认 ACL。角色不得有超级用户、建库、创建角色或绕过行级安全的权限。需能读取自身会话、锁、目录和集群标识。使用直连可写主库、读已提交、`database_mode=pg` 和 `ora_input_emptystr_isnull=off`。
- 迁移连接保留数据库和角色配置的语句及锁等待超时，支持调用方取消。请按全表校验和未决事务协调的时长检查 `statement_timeout` 与 `lock_timeout`。探针的 12 秒语句上限仅用于隔离测试。
- 通过受控环境注入 `MIGRATE_SOURCE_DSN`（`postgresql://user:password@host:port/db`）、`MIGRATE_TARGET_DSN`（`kingbase://migration_target:password@host:port/db`）和 `MIGRATE_ARTIFACT_KEY`（32 字节随机密钥的标准 Base64 编码）。URL 特殊字符须百分号编码。私有 CA 可分别设置 `source.ca_file` 和 `target.ca_file`。不要把凭据写入配置、日志或命令参数。

```sh
export GOKB_ZIP=/path/to/KingbaseES_V009R004C019B0004_GOLANG.zip
make build TAGS=kingbasees
umask 077
mkdir work
bin/dbark check-config --config migration.yaml
bin/dbark inspect --config migration.yaml --out work/inventory.json
bin/dbark plan --config migration.yaml --inventory work/inventory.json --out work/plan
```

核对 `inventory_complete`、对象裁决、映射和 `work/plan/ddl.sql`，单独保存获批的 `plan_hash`。确认业务停写、在途事务排空且结构冻结后，记录真实的 `freeze.json`。以下占位字段须按当次停写记录和清单中的 `source` 填写。

```json
{
  "format_version": 1,
  "level": "frozen_writes",
  "epoch": "<本次停写编号>",
  "database": "<源数据库>",
  "server_fingerprint": "<清单中的服务器指纹>",
  "frozen_at": "<实际冻结时间，RFC 3339>",
  "writes_stopped": true,
  "transactions_drained": true,
  "schema_frozen": true
}
```

直传期间持续停写至校验结束。封存后独立复核并保存 `capture_hash`，用两次审批记录中的摘要填入下列变量。若失去源版本连续性，保留现场并重新建立一致版本。

```sh
bin/dbark capture --config migration.yaml --plan work/plan/plan.json \
  --expected-plan-hash "$PLAN_SHA256" --freeze-evidence freeze.json --out work/capture.json
bin/dbark apply --config migration.yaml --plan work/plan/plan.json \
  --expected-plan-hash "$PLAN_SHA256" --capture work/capture.json \
  --expected-capture-hash "$CAPTURE_SHA256" --freeze-evidence freeze.json \
  --run-dir work/run --yes
bin/dbark status --config migration.yaml --run-dir work/run
bin/dbark verify --config migration.yaml --run-dir work/run --level full
```

`DATA_LOADED` 仅表示装载完成。发生中断时先运行 `status`。确认旧控制器已停止、源端仍冻结、目标仍独占后，用 `bin/dbark resume --config migration.yaml --run-dir work/run` 协调原 run，再做全量校验。保留原计划、封存、密钥和恢复凭据。若提交结局仍不明确，不得重跑 `apply` 或手工删除回执。完整离线包按[离线包流程](../../README.md#导出完整包与离线导入)携带审批摘要，导入及校验无需源库。

## 本次实测

[结构源端测试](../../cmd/dbark/postgres_structure_test.go)覆盖 F04、F05、F09 至 F12 的目录、审批与拒绝路径，包括只读序列授权、定义变化、用尽上界、跨 schema 引用、表达式和部分索引。[金仓端到端测试](../../cmd/dbark/structure_kingbase_test.go)覆盖复合主外键、可空复合唯一键、未验证 CHECK、存储生成列、普通及聚合视图，核对级联删除和后续写入。共享序列起点 5、步长 3、缓存 4，源预留至 14，第二张表显式写入 900，目标首值为 902。故障进程在 `setval` 后退出，恢复前后均读回 `902|f`。同名重建外键、替换视图或提前消耗目标序列后，状态检查退出 7。

离线覆盖用单条投影改写普通 CTE，保留 NULL 和重复行。修改审批文件一个字节后导入退出 2。还原文件并断开源连接后，全量校验通过。空表的 `smallserial` 曾分配到 400，续接 401，手工重置为 23 且尚未调用的序列保留 23。

[F01 至 F03、F07 实库测试](../../cmd/dbark/types_kingbase_test.go)迁移 10 张表共 16 行，含 7 项层级展平和 3 项小数声明变更。去掉源连接和停写文件后，离线包同样在独立目标 schema 通过全量校验。通过独立 `ksql` 断言确认公元前及最大年份样本、正负偏移、微秒、131072 位整数加 16383 位小数的负数、`numeric(1000,-1000)` 的 2000 位整数、JSON 和 JSONB、Unicode、空串、空二进制、NULL、分区叶表和多重继承行数。目标空二进制改成 NULL 后校验退出 6。[手写黄金向量](../../internal/value/postgres_test.go)独立固定各规范标签和载荷。[阻断测试](../../cmd/dbark/postgres_types_test.go)覆盖特殊类型、孤立大对象、部分层级、时间和数值无穷、超限行及旧计划重建。

[源库装置](../../cmd/dbark/postgres_test.go)创建两个表，非空表 5 行，按每块 2 行封存，另一个空表也有独立的零行块。[迁移测试](../../cmd/dbark/kingbase_test.go)从真实 CLI 执行检查、规划、封存、装载、全量校验和状态查询。两张表均匹配，4 个完成块、5 行，约束已验证，状态为 `READY_FOR_CUTOVER`。独立 `ksql` 核对三个整数类型的上下界、38 位小数、中文、补充字符、组合字符、尾空格、空串、NULL 和布尔值。离线包另用独立空 schema，移除源连接信息及冻结文件后仍通过装载和校验。

每个新目标物理连接在使用前读取 `SHOW ora_input_emptystr_isnull`，并核对角色和数据库默认值及 `'' IS NOT NULL AND length('')=0`。本版本 pg 模式下该配置未列入 `pg_settings`，读取时会发出 `55P02`。仅将该项读取隔离在写入警告检查之前。Gokb 回读文本时可能将 NULL 表示为空串，校验在同一行另取 `IS NULL` 标志，覆盖所有列。把空串改成 NULL，校验退出 6 并阻断。控制连接成功后将角色默认值改为 `on`，新写连接仍拒绝装载，恢复默认值后可续跑。

[故障测试](../../cmd/dbark/recovery_kingbase_test.go)为每一例新建角色和 schema，使用[进程及 TCP 故障装置](../../cmd/dbark/recovery_test.go)。对非空表中间块注入故障。每次恢复都检查原 run 身份和物理代次不变、尝试编号更新，独立查询得到 `4|4|5|t|2|5`，即 4 条回执、4 个不同块、合计 5 行、认领与完成的会话和事务一致、2 条表回执及 5 行业务数据。

| 场景 | 实库观察 |
| --- | --- |
| R-T01、R-T02 | 认领前或认领后首行前终止进程，已提交的 2 行保留，中间块无可见完成回执。 |
| R-T03 | 写入块内首行后取消，退出 130。未提交的行和认领共同回滚。 |
| R-T04、R-T05 | 全部行写完后或回执更新后、提交前断开连接，未将发送成功当作提交凭证。 |
| R-T06 | 代理转发 COMMIT 后丢弃服务端回复，进程退出 5。独立读已见 4 行和中间块回执，恢复时跳过已提交数据。 |
| R-T07 | 延迟旧 COMMIT，首次协调仅见 2 行。用 `pg_blocking_pids` 观察新认领等待旧事务，保持阻塞 13 秒后再核对等待者、持锁者及语句起始时间。取消第一次等待后退出 130，保留 `UNKNOWN`。第二次续跑再等待 13 秒，释放代理后按唯一回执协调。 |
| R-T12 | 分别删除、损坏和提前写入本地缓存。状态查询只读，恢复按目标账本重建。 |

[长查询测试](../../internal/target/kingbase/session_test.go)把测试角色的语句超时设为 30 秒，在新迁移连接上执行 13 秒的查询并读回原超时值。四个并发调用者在同一控制连接上执行 800 次锁检查。每次持有连接直至读完结果，写入连接仍可并行。显式释放控制锁后再次检查能检出丢锁。事务性 DDL 提交后中断，恢复保留原表 OID。改写块描述、删除空表回执或同名重建目标表均被拒绝。目标归属和控制器使用两把会话锁，未结束的写事务另持共享事务锁。每块通过唯一键认领，在同一事务内写入数据和完成回执。未启用 COPY。

## 复现与兼容性

使用 Docker、`postgres:17.6` 和[金仓隔离装置所需的授权介质](../targets/README.md#复现)。以下测试在一次性容器运行。线路测试使用仓库中的配套档案，端点探测可按上述链接单独导出新证据。实测 Gokb 版本为 V009R004C019B0004，厂商源码、安装包和授权文件均未入库。

```sh
export GOKB_ZIP=/path/to/KingbaseES_V009R004C019B0004_GOLANG.zip
export DBARK_TEST_KINGBASE_SERVER=/path/to/Kingbase/Server
make integration-kingbasees
make integration-postgres-kingbasees
```

[旧程序恢复用例](../../cmd/dbark/types_kingbase_test.go)使用 #74 合并提交 `eb3b829` 和 #75 合并提交 `1c63592` 中的程序与各自原始档案。目标事务性 DDL 提交后终止旧进程，新程序识别 `PREPARING`、恢复原任务并通过全量校验。复现时分别在对应源码目录执行 `make build TAGS=kingbasees,dbarkfaults`。将 `DBARK_PG_BASIC_ROOT` 和 `DBARK_PG_TYPED_ROOT` 分别设为这两个目录的绝对路径，再从本版本运行 `make integration-postgres-kingbasees`。

| PostgreSQL 清单与计划 | 规则 | 封存编码 | 规范值 |
| --- | --- | --- | --- |
| v7、v12 | `postgresql_kingbasees_structure_v3` | `postgresql_structure_v3` | v3 |
| v6、v11 | `postgresql_kingbasees_types_v2` | `postgresql_types_v2` | v3 |
| v5、v10 | `postgresql_kingbasees_basic_v1` | `postgresql_basic_v1` | v2 |

新计划需要 `kingbase_structure_v3`、`kingbase_types_v2` 及基础能力证据。既有任务继续按原始档案和审批版本重建。v10 仍阻断 `NaN`。使用新能力须重新检查、审批、封存。`version --verbose` 分别在 `postgresql_inventory`、`postgresql_plan` 和 `postgresql_canonical` 中报告 7、12 和 3。配置 v1、封存容器 v6、包 v1、运行 v1、恢复 v3 和校验报告 v8 不变。SQL Server → DM8 工件沿用原协议。
