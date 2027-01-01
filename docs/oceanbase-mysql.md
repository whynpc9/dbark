# SQL Server 和 PostgreSQL 迁移到 OceanBase MySQL

[T401，#30](https://github.com/whynpc9/dbark/issues/30) 的两条线路均要求业务停写、空目标独占、全量校验。先核对相应的试点记录和待办。单机测试未覆盖 OBProxy、多副本切换、生产规模或业务应用回归。

| 源端 | 样例和独立验收 | v14 计划规则 | 清单 / 规范编码 |
| --- | --- | --- | --- |
| SQL Server 2022 CU27，兼容级别 160 | [配置](../examples/sqlserver-oceanbase_mysql.yaml) · [试点](../evidence/pilot/sqlserver-oceanbase_mysql/README.md) | `sqlserver_oceanbase_mysql_v1` | v5 / v2 |
| PostgreSQL 17.6 | [配置](../examples/postgresql-oceanbase_mysql.yaml) · [试点](../evidence/pilot/postgresql-oceanbase_mysql/README.md) | `postgresql_oceanbase_mysql_v1` | v7 / v3 |

## 准备连接与权限

1. 用 `make build TAGS=oceanbase` 生成纯 Go 客户端。验收组合为 Linux amd64、Go 1.27.4、CGO 关闭、go-sql-driver/mysql v1.11.0。按[探测说明](../evidence/targets/README.md#oceanbase-mysql)在隔离的一次性库运行 `adapter-probe`。探测会提交 DDL 和测试数据。迁移指向另一个专用空库。旧档案缺少 `oceanbase_mysql_v1`、隐式提交或边界证据时要重新探测。
2. 直连 OceanBase CE 4.3.5.6 可写 OBServer，使用 MYSQL 模式、PRIMARY、NORMAL 的 USER 租户。必须校验证书和主机名。目标连接格式为 `oceanbase://migration_target%40dbark_t:密码@host:2881/migration_target`。用户名和密码按 URL 编码，`%40` 分隔登录名和租户名。仅用一个地址，显式给出端口，不接受额外参数。禁止使用 sys 租户或 root 账号。
3. 由管理员准备同名数据库和专用登录名。迁移期间禁止业务接入、并行 DDL、改权限、外部写入和其他管理任务。以下示例使用测试装置的账号来源范围，现场按连接来源限制主机。授权前先审查系统视图可见范围。

```sql
CREATE DATABASE migration_target CHARACTER SET utf8mb4 COLLATE utf8mb4_bin;
-- 另行安全创建 migration_target 账号
GRANT SELECT,INSERT,UPDATE,DELETE,CREATE,ALTER,INDEX,REFERENCES,CREATE VIEW,SHOW VIEW
  ON migration_target.* TO 'migration_target'@'%';
GRANT SELECT ON oceanbase.DBA_OB_TENANTS TO 'migration_target'@'%';
GRANT SELECT ON oceanbase.DBA_OBJECTS TO 'migration_target'@'%';
GRANT SELECT ON oceanbase.DBA_SEQUENCES TO 'migration_target'@'%';
GRANT SELECT ON oceanbase.GV$OB_TRANSACTION_SCHEDULERS TO 'migration_target'@'%';
```

4. SQL Server 源端要有数据库级 `VIEW DEFINITION` 及读取对象和依赖的权限。PostgreSQL 需要 schema 的 `USAGE`、对象的 `SELECT` 及 `pg_catalog.pg_control_system()` 的 `EXECUTE`。向 DBA 索取独立整库清单，填写 `source.expected_objects`。缺失的可见性、行级过滤或未解决依赖均应先处理。
5. 将选定样例复制成 `migration.yaml`。核实 schema 映射、目标命名空间、两端 `ca_file` 和同轮探测的 `profile.json` 及其相邻 `evidence.json`。从受控环境读取 `MIGRATE_SOURCE_DSN`、`MIGRATE_TARGET_DSN` 和 `MIGRATE_ARTIFACT_KEY`。密钥为 32 个随机字节的标准 Base64，独立保管。给加密暂存、磁盘排序和事务日志预留足够空间。

## 检查与审批

```sh
umask 077
bin/dbark version --verbose
bin/dbark check-config --config migration.yaml
mkdir -m 700 work
bin/dbark inspect --config migration.yaml --out work/inventory.json
bin/dbark plan --config migration.yaml --inventory work/inventory.json --out work/draft
```

逐项审核 `work/draft/plan.json` 的范围、依赖、物理名称、DDL、未来写入行为和拦截原因。对可接受的类型变化将每张表的 `type_approval_hash` 加入 `policy.type_approvals`。按[结构审批](../evidence/structure/README.md)提交动作、对象 ID、列序号和审批编号，重新生成草案取得绑定摘要，再附摘要复核。每次使用新输出目录。审批后仍逐值预检，已有值不能被截断、舍入或合并。

| 项目 | SQL Server | PostgreSQL |
| --- | --- | --- |
| 带时区的时间 | `datetimeoffset` 存成含七位小数和原偏移的 ISO 文本 `VARCHAR(33)`。保留 100 ns，放弃原生时间运算 | `timestamptz` 转成 UTC 的 `DATETIME(p)`，回读按 UTC 还原瞬间 |
| 日期与时间 | `DATE`、`DATETIME` 须在 1000 至 9999 年间。`time`、`datetime2` 的亚微秒尾数须为零 | `timestamp` 和 `timestamptz` 采用相同年份范围。`time` 最多六位小数。拒绝无穷值、`24:00:00` 和本线路尚未支持的单独 `date` 列 |
| 精确数 | 精度最多 38，小数位最多 30。money 按精确十进制转换 | 依修饰符调整整数位、负标度或小数位。调整后精度最多 65，小数位最多 30。拒绝无约束 numeric、NaN 和无穷值 |
| 布尔、UUID | bit 只允许 0、1。uniqueidentifier 取网络字节序 | boolean 同样写 `TINYINT(1)` 并加 CHECK。uuid 同样写 `BINARY(16)` |
| 文字和字节 | 保留空串、尾空格、固定宽度填充和二进制。rowversion 只保留历史八字节。拒绝 MAX | text 和 bytea 写 LONGTEXT、LONGBLOB。源端读取仍受 1 MiB 帧限制，须审批字符排序和尾空格语义 |

表和视图名按 `lower_case_table_names=1` 小写化。名称按 64 个 UTF-8 字节保守缩短，映射前后都检查规范化与大小写冲突。控制表名称和 `dbk_` 前缀保留。索引键实测上限为 16384 字节，字符按每字符四字节估算。仅放行经验证的整数索引子集，不自动截短键。常规分块要求单列整数主键，无稳定键走加密 `table_spool`。PostgreSQL 分区和继承要按物理关系读取，审批后展平。

检查 DEFAULT、CHECK、存储生成列、唯一性及外键的具体裁决。视图仅支持经绑定的列投影、连接与受限谓词。自增、序列和依赖其续接的默认值会触发 `generator_continuation_unverified`。未验证的续接不能通过类型审批绕过。迁移使用 `prepared_row`，逐条校验影响行数及警告。`LOAD DATA`、本地文件和外部加载器保持关闭。

## 封存、装载与恢复

保存独立审批的计划哈希。停止源端数据、DDL 和后台写入，按[停写声明](postgresql-kingbasees-pilot.md#3-冻结并选择一种交付方式)生成 `freeze.json`。保持冻结和目标独占直到校验完成。无独立审计时，停写声明无法证明两次读取间始终没有变化。

```sh
bin/dbark plan --config migration.yaml --inventory work/inventory.json --out work/plan
# 确认计划可执行并独立保存 PLAN_SHA256 后执行
bin/dbark capture --config migration.yaml --plan work/plan/plan.json \
  --expected-plan-hash "$PLAN_SHA256" --freeze-evidence freeze.json --out work/capture.json
# 核对封存结果并独立保存 CAPTURE_SHA256 后执行
bin/dbark apply --config migration.yaml --plan work/plan/plan.json \
  --expected-plan-hash "$PLAN_SHA256" --capture work/capture.json \
  --expected-capture-hash "$CAPTURE_SHA256" --freeze-evidence freeze.json \
  --run-dir work/run --yes
bin/dbark status --config migration.yaml --run-dir work/run
bin/dbark verify --config migration.yaml --run-dir work/run --level full
```

- 控制器用租户和数据库范围内的两把 `GET_LOCK` 会话锁，持续核对会话存活与锁持有人。每个写事务锁住独立槽位，最多四个并发写入。跨阶段操作按序锁定所有槽位。旧事务未结束时禁止接管。
- DDL 隐式提交。保留本地 `bootstrap.json`、准备和恢复绑定。应用 DDL 先写 `INTENT`，再核对原生定义、归属标记、对象 ID 和数据对象 ID，最后确认步骤。恢复准备流程和开始装载前均核对应用表为空。发现外部写入、同名对象、重建、TRUNCATE 或定义漂移均须查明，禁止手改账本。
- 强读回执必须走可写主租户。块认领、数据和回执同事务提交。无键表封存前中断要从头导出，封存后按认证块继续。全部块核对无误才写整表回执并验证重复行次数。全表装载完成后再建外键。发生 `UNKNOWN` 时先确认旧会话和在途提交，禁止手工补写。
- 用原配置执行 `bin/dbark resume --config migration.yaml --run-dir work/run`，随后重新全量校验。[离线包](../evidence/package/README.md)恢复与校验还需原 `--package`。发现 `source-interrupted`、工件变化或校验差异时先保全证据并停止切换。保留所有密钥、配置、审批、封存、暂存和运行目录。本线路不自动清理或接管残留对象。
- 计划 v14 单独绑定源端和 OceanBase 规则。既有线路继续按原版本解释。变更目标、档案、映射或源身份后须重新检查、审批并封存。不要复用其他线路的计划、包或运行目录。

## 业务交接

复核 `READY_FOR_CUTOVER`、全量校验结果、审批变更、未验证项、权限、应用回归和回退预案。外部阻止旧进程重启，确认无在途会话和任务。在独占窗口内，由管理员在目标库把 `work/run/recovery.json` 的 `run_id`、`identity_hash`、`control_hash` 按顺序绑定到以下参数，并与本次运行和校验记录交叉核对。

```sql
UPDATE migration_jobs SET job_state='WRITES_OPEN'
WHERE job_state='READY_FOR_CUTOVER' AND run_id=? AND identity_hash=? AND catalog_hash=?;
```

必须恰好更新一行且 `status` 显示同一运行已进入 `WRITES_OPEN`，才放行业务。分开授予业务对象权限，禁止业务账号修改控制表。交接后禁止恢复、重验或清理旧运行。
