# SQL Server → KingbaseES 和 PostgreSQL → DM8 停写迁移

[T401 交叉线路](https://github.com/whynpc9/dbark/issues/29)沿用同一套审批、装载、回执和全量校验流程。每个组合独立验收。先逐项核对[金仓试点](../evidence/pilot/sqlserver-kingbasees/README.md)或[达梦试点](../evidence/pilot/postgresql-dm8/README.md)的环境和人工黄金值。生产数据规模、网络拓扑和业务回归须现场验证。

## 选择组合

| 项目 | SQL Server → KingbaseES | PostgreSQL → DM8 |
| --- | --- | --- |
| 源 | SQL Server 2022 CU27，兼容级别 160，`sqlserver://` | PostgreSQL 17.6，`postgresql://` |
| 目标 | KingbaseES V009R002C012，pg 模式、UTF8、`ora_input_emptystr_isnull=off`，`kingbase://` | DM8 244896 单机 NORMAL，`COMPATIBLE_MODE=0`，16 KiB 页、UTF-8、区分大小写，`dm+tls://` 本机网关 |
| 配置 | [sqlserver-kingbasees.yaml](../examples/sqlserver-kingbasees.yaml) | [postgresql-dm8.yaml](../examples/postgresql-dm8.yaml) |
| 构建 | 设置授权的 [GOKB_ZIP](../evidence/targets/README.md)，运行 `make build TAGS=kingbasees` | 核对 [DM8 驱动及网关](../evidence/dm8/README.md)，运行 `make build TAGS=dm8` |
| 清单、规范编码 | v5、v2 | v7、v3 |
| 计划 v13 规则 | `sqlserver_kingbasees_v1` | `postgresql_dm8_v1` |

版本号相同的计划也要核对规则、源身份、目标档案和独立保存的摘要。旧线路继续按各自原版本重建。更换线路须重新检查、审批和封存，已有包、审批和运行目录不能换目标重放。

使用专用空 schema 和同名账号，只连可写主库。金仓需要小写普通角色和默认 ACL。达梦需要[目录、DDL 和控制锁权限](../evidence/transfer/README.md)。SQL Server 源账号需要数据库级 `VIEW DEFINITION`、读取依赖和范围内对象的权限。PostgreSQL 源账号需要 schema 的 `USAGE`、表、视图和序列的 `SELECT` 及 `pg_catalog.pg_control_system()` 的 `EXECUTE`。向 DBA 索取包含未选 schema 的整库清单填入 `source.expected_objects`。缺少权限、行级过滤和清单不符都须先解决。

把相应样例复制成 `migration.yaml`。填入源 schema、显式映射、目标命名空间、同轮实测的目标 `profile.json` 及相邻 `evidence.json`，按需指定两端 `ca_file`。用受控环境提供 `MIGRATE_SOURCE_DSN`、`MIGRATE_TARGET_DSN`、`MIGRATE_ARTIFACT_KEY`。密钥为 32 字节随机值的标准 Base64，须独立保管。启用证书和主机名校验，工作目录、暂存目录与审批工件只对操作员开放。

## 检查和裁决

```sh
umask 077
bin/dbark version --verbose
bin/dbark check-config --config migration.yaml
mkdir -m 700 work
bin/dbark inspect --config migration.yaml --out work/inventory.json
bin/dbark plan --config migration.yaml --inventory work/inventory.json --out work/draft
```

检查 `work/draft/plan.json` 中每个对象的依赖、目标名称、列映射、行为变化和拦截原因。计划要求 `frozen_writes` 和 `full`，不接受有损列转换。对 `type_behavior_approval_required` 逐表确认未来行为，将同意的 `type_approval_hash` 加到 `policy.type_approvals`。对结构变化按[审批步骤](../evidence/structure/README.md)提供对象 ID、列序号、动作和审批编号，重新出草案取得绑定摘要，再附上摘要复核。每次使用新的输出目录。类型审批不能让已有值被截断、合并或舍入。

### SQL Server → KingbaseES

- 有符号整数直接对应。`tinyint` 改为 `SMALLINT`，`bit` 改为布尔，`decimal`、`numeric` 和金额按声明精度和尺度写入 `NUMERIC`。无符号和金额范围变化须批准。`uniqueidentifier` 按网络顺序写入 UUID，需复核排序差异。
- 有界字符列转 `VARCHAR(n)`。原长度按字节或 UTF-16 单元计，目标按字符计。保留已有尾空格，固定宽度须通过字符数检查。拒绝内嵌 NUL、无效编码和超宽值。二进制转 `BYTEA`，`rowversion` 仅保留八字节历史值，目标不会自动更新。金仓回读使用 1 MiB 行帧检查。
- `date`、`time`、`datetime`、`smalldatetime` 和 `datetime2` 按日历或本地时间语义回读，最高微秒。第七位非零时阻断。拒绝 `datetimeoffset`、浮点、MAX 大值、identity 和未支持的表达式。限定持久化、确定且精确的整数计算列，作为存储生成列重建。
- 可空唯一键转为金仓的 NULL 互异语义，须批准 `accept_nulls`。可用序列限 `int` 或 `bigint`、正向单位步长、非循环、至多一个受支持的默认值绑定。缓存行为变化须批准。

### PostgreSQL → DM8

- 整数和布尔分别写入同宽整数和 `BIT`。仅接受有声明且精确展开后不超过 38 位的 `numeric`，禁止 NaN 和无穷值。负尺度及尺度大于精度时还须批准 `remap_numeric`，例如 `numeric(5,-2)` 转 `DECIMAL(7,0)`。UUID 按网络字节写入 `BINARY(16)`。
- 有界 `varchar(n)` 按字符声明，最多 8000。无界 `varchar` 或 `text` 收窄到 `VARCHAR(2000 CHAR)`，`bytea` 收窄到 `VARBINARY(7800)`。这些变更须审批，所有列仍受合计 7900 字节行内预算和 1 MiB 源行帧限制。拒绝超界值、无界小数、JSON、未证明的扩展类型和未映射的大对象。
- `timestamp` 保留墙上时间，`timestamptz` 按 UTC 瞬间写入并核对零偏移。精度上限为微秒，年限 1 至 9999，拒绝 1582 年 10 月 5 至 14 日及 `24:00:00`。时间域变化须批准。
- 分区和继承须包含整个关系组，逐表批准 `flatten_hierarchy`，通过 `ONLY` 分别读取。展平后不保留父表路由或继承查询语义。存储生成列改为虚拟列须批准 `virtualize`。达梦允许全 NULL 唯一键重复，部分 NULL 的复合键可能变严，按实际声明裁决。拒绝共享、循环、非单位步长、带缓存或带归属的序列和身份列。

两条线路的批准路径均使用单列整数主键或 `table_spool` 加密无键表。复合主键和无键表直传不在此次验收范围。文本索引排序、过滤索引、不可信约束、函数依赖和名称碰撞均需查阅逐项裁决。普通视图只开放 `view_subset_v1`，覆盖文件必须匹配输出、依赖及摘要。试点逐个回读视图结果。

## 封存、装载与交接

最终计划写入 `work/plan`。复核 `executable=true` 和相邻的 `ddl.sql`，由审批方独立保存 `PLAN_SHA256`。停写、排空在途事务，冻结 DDL、取号和预分配。DBA 根据本次源身份填写 [v1 停写声明](postgresql-kingbasees-pilot.md#3-冻结并选择一种交付方式)，有序列时逐项声明用途。实测使用的是运维停写声明。没有独立审计时，无法保证两次读取之间源端始终未变。

```sh
bin/dbark plan --config migration.yaml --inventory work/inventory.json --out work/plan
# 审批计划并落实停写后执行
bin/dbark capture --config migration.yaml --plan work/plan/plan.json \
  --expected-plan-hash "$PLAN_SHA256" --freeze-evidence freeze.json --out work/capture.json
# 独立审核封存结果并保存 CAPTURE_SHA256 后执行
bin/dbark apply --config migration.yaml --plan work/plan/plan.json \
  --expected-plan-hash "$PLAN_SHA256" --capture work/capture.json \
  --expected-capture-hash "$CAPTURE_SHA256" --freeze-evidence freeze.json \
  --run-dir work/run --yes
bin/dbark status --config migration.yaml --run-dir work/run
bin/dbark verify --config migration.yaml --run-dir work/run --level full
```

直连模式保持冻结和目标独占直到全量校验结束。也可使用[加密完整包](../evidence/package/README.md)，从封存到独立源证明结束都要保持冻结。封存后的新写入须另行处理。预留完整暂存、外部排序和目标事务日志空间，保留原配置、密钥、审批、封存、运行目录及所有暂存块。

- 中断后先用 `status` 查主库账本，确认旧控制器退出和在途事务结果。填写原配置，运行 `bin/dbark resume --config migration.yaml --run-dir work/run` 并重新全量校验。离线恢复和校验加原 `--package` 参数。`UNKNOWN` 期间不得重发写入或切换。
- 未封存的无键表从头导出。已封存表按认证块、目标物理身份和表回执恢复。遇到 `source-interrupted`、工件改动、对象替换或校验差异时停止，保留证据。禁止删除中断标记、手改回执或试取序列号。
- 必须复核全量结果、未知块、行为变化和待办。业务负责人另行完成权限、函数、触发器、应用查询及回退演练。按目标管理员的[金仓](postgresql-kingbasees-pilot.md)或[达梦](sqlserver-dm8-pilot.md)流程核对本次运行身份，确认 `WRITES_OPEN` 后才放行业务。交接后禁止恢复、再验证和清理旧运行。
