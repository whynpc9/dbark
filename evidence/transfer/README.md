# SQL Server → DM8 普通表封存与装载

对应 [#8](https://github.com/whynpc9/dbark/issues/8) 和 [PRD](../../PRD.md) 的 T104、T201 及 T202、T203 中的首次装载部分。2026-12-31 在 Linux amd64、Go 1.27.4、CGO 关闭、SQL Server 2022 CU27 和 [DM8 单机网关组合](../dm8/README.md)实测。只接受[普通表规则](../planning/README.md)允许执行的计划。命令见[运行示例](../../README.md#sql-server--dm8-封存与装载)。

## 冻结和访问条件

下面的 v1 示例适用于缺少独立审计文件的 `frozen_writes`。有持续审计或固定只读恢复副本时使用 [v2 证据及独立审计记录](../continuity/README.md)。

1. 由 DBA 核对源实例、对象范围和业务停写记录，排空在途事务，冻结结构，持续审计到独立校验结束。在受限路径提供单份 UTF-8 JSON 文件，最大 64 KiB。以下示例中的服务器指纹和库名取自已核对的 `inventory.json` 的 `source`，用实际冻结窗口和记录编号替换时间与 `epoch`。`valid_until` 可省略。时间使用 UTC RFC 3339，省略空的小数部分。

```json
{
  "format_version": 1,
  "level": "frozen_writes",
  "server_fingerprint": "替换为清单中的 server_fingerprint",
  "database": "sales",
  "epoch": "DBA 停写记录编号与审计范围",
  "frozen_at": "2026-12-31T10:00:00Z",
  "valid_until": "2026-12-31T15:00:00Z",
  "writes_stopped": true,
  "transactions_drained": true,
  "schema_frozen": true
}
```

2. `capture` 和 `apply` 都重新读取源目录、构建计划并核对审批摘要。每次读表前验证服务器名、数据库、产品版本和 [Service Broker GUID](https://learn.microsoft.com/en-us/sql/database-engine/service-broker/managing-service-broker-identities?view=sql-server-ver17)。源账号使用检查所需的读取权限。CLI 不修改源库设置。装载期间在分块读写边界和定时检查中核对证据。声明撤销、过期、内容变化或源行与封存不符会中止。文件无法证明持续停写，克隆也可能复用数据库标识。已读范围后续的外部写入需要独立审计与校验。
3. 目标使用已核验的 `profile.json` 和相邻的 `evidence.json`。应与驱动、产品构建号、运行平台、工具链、字符集及会话设置一致。只接受 `dm+tls://用户:密码@127.0.0.1:端口`，凭据用环境变量或受限文件传入。证书验证到本机网关为止，DBA 负责将网关接到约定的本机 DM8。使用与 `target.namespace` 大小写完全相同的专用登录账号和空 schema。必须禁止其他人员和应用在装载期间写入目标或改变结构。
4. 本次独立装载账号获授 `CREATE SESSION`、`CREATE TABLE` 和 `V$INSTANCE`、`V$DM_INI`、`V$SESSIONS` 的 `SELECT`，还可使用 `DBMS_LOCK` 和本用户目录。含显式索引的计划还需 `CREATE INDEX`，外键与自增列需读取本用户的 `DBMS_METADATA.GET_DDL`，见[结构语义](../structure/README.md)。v6 及以上计划如含序列还需 `CREATE SEQUENCE`。含[普通视图](../views/README.md)的计划还需 `CREATE VIEW` 并能读取本用户的视图定义和依赖。有自增列或序列时须补充[取号冻结证据](../generators/README.md)。动态视图可能暴露其他会话信息，由 DBA 评估授权。目标身份包含数据库名、[DB_MAGIC 与 PERMANENT_MAGIC](https://eco.dameng.com/document/dm/zh-cn/pm/backup-restore-principle.html)，命名空间绑定 schema 名和实际编号。控制器独占 schema 编号两倍的锁号，另与写入会话共享该值加一的锁号，需避免与其他应用冲突。失锁后须核对旧事务，见[目标归属与控制器互斥](../ownership/README.md)。

## 工件与事务

- [封存协议 v1](../../internal/capture/manifest.go)沿用计划的确定性 JSON 和 SHA256。`capture_hash` 覆盖 `plan_hash`、编码版本、冻结记录及其摘要、源身份、驱动摘要和按表 ID 排序的分块清单。创建时间和随机数不参与审批摘要。头部作为附加认证数据，密钥由 `security.encryption_key_env` 引用，载荷使用 [Go 标准库的 AES-256-GCM 随机 nonce](https://pkg.go.dev/crypto/cipher#NewGCMWithRandomNonce) 加密。每次使用新文件，整体限制为 64 MiB。保护密钥和冻结原件，单独保管审批摘要。仅有 capture 无法离线重建源数据。
- 以下键范围适用于单列整数主键表。无键直传的无序清单、批次、换代与改名另见[整表代次重跑](../keyless/README.md)。
- [预扫](../../internal/capture/rows.go)按主键升序完整读取一次，校验[所选类型的全部值域](../types/README.md)。v2 根据档案中的行内预算检查固定槽、实际变长字节和行头开销，另受单值和整行实测上限约束。加密清单包含每列的检查覆盖。装载再读取一次各范围。边界用带符号整数表示，左开右闭，省略端点表示无穷。整倍数没有多余空块，空表有一个两端开放的零行块。
- [传输摘要](../../internal/capture/chunks.go)依次输入 `dbark-transfer-v1`、零字节、表 ID，然后对每行输入八字节大端长度和按列序编码的紧凑 JSON 数组。整数使用十进制数字，decimal 使用定标字符串，文本保留尾部空格，SQL NULL 使用 JSON null。`chunk_id` 对表 ID、从零开始的块序号、空 ID、边界、行数及传输摘要取哈希。调整 `workers`、`batch_rows` 或 `batch_bytes` 不改变分块。当前连接池为控制器保留一个会话，最多并发七块。批次同时受行数、字节和每个 worker 分配的内存预算约束，批次之间不提交。
- [首次装载](../../internal/target/dm8/migration.go)在持锁的空 schema 创建 `MIGRATION_JOBS`、`DDL_STEPS`、`TABLE_GENERATIONS`、`CHUNK_RECEIPTS`、`TABLE_RECEIPTS`。业务建表先记录意图，按审批定义在运行专属临时名下创建，回读目录列属性、主键和物理编号。保存编号后改为审批名，再度核对后登记第一代。DM8 DDL 可能隐式提交。失败后保留全部现场，不执行清理或覆盖。
- [块事务](../../internal/target/dm8/chunks.go)以 run、表、代次和块 ID 为唯一键。先确认归属及物理编号，插入未提交认领，成功后才读取源范围。显式列清单逐行参数绑定，包括 NULL。正常 EOF、写入计数和摘要一致后，在同一事务内完成回执并提交。回执含审批摘要及描述符，描述符还绑定不可变身份、物理表、行数和传输摘要。核齐全部回执后才登记表完成。
- [运行清单](../../internal/load/run.go)用 `run_id` 标识目标归属，`attempt_id` 标识本次进程。`identity_hash` 绑定 run、两份审批摘要、源与目标身份、命名空间、epoch、档案、映射和写入策略。表代次、进度与尝试参数另行记录。失败时本地清单可能落后于目标，已提交块以目标回执为准。提交或 DDL 结局不明、失锁时返回 5，保留工件并核查旧事务与目标目录。当前没有自动续跑或接管。`DATA_LOADED` 只说明传输结束，切换标志仍为假。

## 可复现实验

| 命令 | 检查与观察 |
| --- | --- |
| `make test` | [区间测试](../../internal/capture/manifest_test.go)枚举 121 种行数与块宽组合，覆盖 int64 两端，拒绝重叠、篡改、错密钥与同名覆盖。独立计算的两行向量摘要为 `654606ce8a5c526100f7b9c1b46e8ef4c90549d4c10693147045c7939b13367b`。 |
| `make integration` | [真实 SQL Server CLI 测试](../../cmd/dbark/transfer_test.go)验证空表、稀疏大整数、错误冻结证据、定长列补齐风险与结构漂移。改变并发和批次后重复封存，摘要相同。 |
| `make integration-transfer` | [真实双库 CLI 测试](../../cmd/dbark/apply_dm8_test.go)使用独立 disql 检查五个控制对象、两张业务表、四条回执、同一会话和事务编号、38 位十进制、整数极值、中文、emoji、尾空格、空串和 NULL。已有表保留原值，受阻计划和重复 apply 均停止。两个进程竞争空目标，仅一方取得归属。另在新 schema 使用单行批次，封存后改变第一块第二行，退出 7，该表数据和认领回执均为零。 |

两项集成实验都使用一次性实例。DM8 镜像须由操作者在授权范围内提供，准备方式见[目标端实测](../dm8/README.md)。
