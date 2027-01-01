# PostgreSQL → KingbaseES 基础表迁移

对应 [#25](https://github.com/whynpc9/dbark/issues/25) 和 [PRD 的块级恢复要求](../../PRD.md#14-验收清单与故障注入)。2027-01-01 在 Linux amd64、Go 1.27.4、CGO 关闭的环境中，使用独立的 PostgreSQL 17.6 和 KingbaseES V009R002C012 pg 模式单机实例。两端直连主库，校验证书及主机名，使用 UTF-8 和 UTC。实测范围限于隔离小库。生产容量、故障转移和其他客户端平台仍需现场验证。

## 可以迁移哪些表

- 普通永久表，单列 `smallint`、`integer` 或 `bigint` 主键。支持空表、可空列、列名和表名中的双引号。目标按 UTF-8 字节数限制标识符，最长 63 字节。控制表和 `dbk_pk_` 前缀保留给工具。
- 另支持 `boolean`、`varchar(n)`（1 至 2000 个字符）和有限的 `numeric(p,s)`（1 ≤ p ≤ 38，0 ≤ s ≤ p）。精确小数按文本读取并以目标声明的精度绑定。封存逐值检查，遇到 `NaN` 退出 3，不发布 capture。
- 无键表、复合键、额外索引或约束、默认值、生成列、序列、分区和继承、视图、例程、用户定义类型、无界列等超出本阶段支持范围。未处理的阻断项不能执行。请核对目录与现场清单，尤其是大对象、跨 schema 依赖及应用使用的其他对象。
- 只接受 `frozen_writes`、v1 停写证据和 `full` 校验。此次不支持自动接管、覆盖或清理既有对象。目标角色和命名空间须由 DBA 独占保管，校验完成前不得向业务开放。

## 操作步骤

使用[配置样例](../../examples/postgresql-kingbasees.yaml)，按现场修改 schema、命名空间和路径。准备与目标环境相符、来自同一轮探测的 [profile.json](../targets/kingbasees/profile.json) 与 [evidence.json](../targets/kingbasees/evidence.json)。命令默认不链接厂商驱动。构建要求见[目标探测说明](../targets/README.md)。

- 源端用专用只读账号，授予数据库连接、所选 schema 的 `USAGE`、表的 `SELECT` 及 `pg_catalog.pg_control_system()` 的 `EXECUTE`。行级安全、清单缺项、集群身份不可见或权限不全时必须核查 `permission_gaps`。只读连接无法替代停写。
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

[源库装置](../../cmd/dbark/postgres_test.go)创建两个表，非空表 5 行，按每块 2 行封存，另一个空表也有独立的零行块。[迁移测试](../../cmd/dbark/kingbase_test.go)从真实 CLI 执行检查、规划、封存、装载、全量校验和状态查询。两张表均匹配，4 个完成块、5 行，约束已验证，状态为 `READY_FOR_CUTOVER`。独立 `ksql` 核对三个整数类型的上下界、38 位小数、中文、补充字符、组合字符、尾空格、空串、NULL 和布尔值。离线包另用独立空 schema，移除源连接信息及冻结文件后仍通过装载和校验。

每个新目标物理连接在使用前读取 `SHOW ora_input_emptystr_isnull`，并核对角色和数据库默认值及 `'' IS NOT NULL AND length('')=0`。本版本 pg 模式下该配置未列入 `pg_settings`，读取时会发出 `55P02`。仅将该项读取隔离在写入警告检查之前。Gokb 回读文本时可能将 NULL 表示为空串，校验在同一行另取 `IS NULL` 标志，覆盖可空字符列和转为文本的小数列。把空串改成 NULL，校验退出 6 并阻断。控制连接成功后将角色默认值改为 `on`，新写连接仍拒绝装载，恢复默认值后可续跑。

[故障测试](../../cmd/dbark/recovery_kingbase_test.go)为每一例新建角色和 schema，使用[进程及 TCP 故障装置](../../cmd/dbark/recovery_test.go)。对非空表中间块注入故障。每次恢复都检查原 run 身份和物理代次不变、尝试编号更新，独立查询得到 `4|4|5|t|2|5`，即 4 条回执、4 个不同块、合计 5 行、认领与完成的会话和事务一致、2 条表回执及 5 行业务数据。

| 场景 | 实库观察 |
| --- | --- |
| R-T01、R-T02 | 认领前或认领后首行前终止进程，已提交的 2 行保留，中间块无可见完成回执。 |
| R-T03 | 写入块内首行后取消，退出 130。未提交的行和认领共同回滚。 |
| R-T04、R-T05 | 全部行写完后或回执更新后、提交前断开连接，未将发送成功当作提交凭证。 |
| R-T06 | 代理转发 COMMIT 后丢弃服务端回复，进程退出 5。独立读已见 4 行和中间块回执，恢复时跳过已提交数据。 |
| R-T07 | 延迟旧 COMMIT，首次协调仅见 2 行。用 `pg_blocking_pids` 观察新认领等待旧事务，保持阻塞 13 秒后再核对等待者、持锁者及语句起始时间。取消第一次等待后退出 130，保留 `UNKNOWN`。第二次续跑再等待 13 秒，释放代理后按唯一回执协调。 |
| R-T12 | 分别删除、损坏和提前写入本地缓存。状态查询只读，恢复按目标账本重建。 |

[长查询测试](../../internal/target/kingbase/session_test.go)把测试角色的语句超时设为 30 秒，在新迁移连接上执行 13 秒的查询并读回原超时值。事务性 DDL 提交后中断，恢复保留原表 OID。改写块描述、删除空表回执或同名重建目标表均被拒绝。目标归属和控制器使用两把会话锁，未结束的写事务另持共享事务锁。每块通过唯一键认领，在同一事务内写入数据和完成回执。未启用 COPY。

## 复现与兼容性

使用 Docker、`postgres:17.6` 和[金仓隔离装置所需的授权介质](../targets/README.md#复现)。以下测试在一次性容器运行。线路测试使用仓库中的配套档案，端点探测可按上述链接单独导出新证据。实测 Gokb 版本为 V009R004C019B0004，厂商源码、安装包和授权文件均未入库。

```sh
export GOKB_ZIP=/path/to/KingbaseES_V009R004C019B0004_GOLANG.zip
export DBARK_TEST_KINGBASE_SERVER=/path/to/Kingbase/Server
make integration-kingbasees
make integration-postgres-kingbasees
```

沿用配置 v1、清单 v5、计划 v10、封存 v6、包 v1、运行 v1、恢复 v3、规范值 v2 和校验报告 v8。新增规则 `postgresql_kingbasees_basic_v1` 与编码 `postgresql_basic_v1`。该线路需要独立审批。缺少 `kingbase_basic_v1`、事务恢复、精度、空串等关键实测记录时，计划不可执行。已有 SQL Server → DM8 工件继续按原规则读取。
