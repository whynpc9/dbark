# SQL Server → DM8 的源证据、重试和中断

对应 [#19](https://github.com/whynpc9/dbark/issues/19) 和 [PRD](../../PRD.md) §8、§9.5 的 R-T18、R-T19。封存摘要的 `evidence_level` 和全量校验报告的 `source_evidence_level` 标识本次依据。源身份及审计记录随加密 capture 保存，`capture_hash` 和运行的 `epoch_hash` 绑定整个源版本。请单独保管审批摘要。

## 选择证据

| 计划中的 `policy.consistency` | 运维准备 | 断线后 |
| --- | --- | --- |
| `frozen_writes`，v1 记录 | 停止所有写入、排空事务、冻结结构和取号，按[原有格式](../transfer/README.md)记录 | 观察到源连接中断即停止直传。仅重新提交一份停写声明无法证明连续性 |
| `frozen_writes`，v2 记录 | 以上条件加独立监视器的连续审计 | 重新检查同一审计记录、冻结窗口、源身份和会话。仅在确认本次没有提交时允许有限重试 |
| `immutable_source` | DBA 提供固定数据版本的只读恢复副本，使用 v2 记录。监视器覆盖副本建立、只读状态、替换及销毁 | 还要核对原库 GUID 和固定副本状态。切换到可写、另一副本或新版本均会阻断 |
| `live_snapshot` | v1 产品未启用共享快照 | 配置检查拒绝此值 |

`dbark` 不会替业务方停止写入、终止会话或设置数据库只读。结构、行数、`MAX(id)` 甚至两次相同的内容摘要都无法说明两次读取之间没有发生过写入。无独立审计文件时，报告的 `application_cutover_pending` 明确包含 `source_unchanged_not_guaranteed_without_independent_audit`。全量校验通过仅说明本次检查范围内的数据匹配。

## v2 记录

在原 YAML 的 `source` 中增加 `audit_file: audit.json`，路径相对于配置所在目录。按需将 `policy.consistency` 改为 `immutable_source` 并重新生成和审批计划。两个文件均为严格 JSON，各不超过 64 KiB。以下为固定副本的格式示例，实际值须由负责该实例的 DBA 和独立监视器提供。使用停写审计时两处模式均选 `frozen_writes`。有自增列或序列时同时提供[取号证据](../generators/README.md)。

由 DBA 提供的 `--freeze-evidence freeze.json` 记录冻结起点及期限。

```json
{
  "format_version": 2,
  "level": "immutable_source",
  "server_fingerprint": "替换为已审批清单中的指纹",
  "database": "sales",
  "epoch": "sales-copy-42",
  "audit_id": "monitor-42",
  "frozen_at": "2027-01-01T02:00:00Z",
  "valid_until": "2027-01-01T06:00:00Z",
  "writes_stopped": true,
  "transactions_drained": true,
  "schema_frozen": true
}
```

独立监视器写入 `audit.json`。示例 GUID 须替换为本次源库的实际小写 GUID。

```json
{
  "format_version": 1,
  "audit_id": "monitor-42",
  "epoch": "sales-copy-42",
  "database_guid": "11111111-2222-3333-4444-555555555555",
  "continuous_since": "2027-01-01T01:55:00Z",
  "valid_until": "2027-01-01T06:00:00Z",
  "state": "unchanged"
}
```

- `continuous_since` 须不晚于 `frozen_at`。任一有效期到达即失效。审计方发现写入、证据中断、只读状态变化或副本被替换，应立即原子撤销记录，例如将 `state` 置为 `revoked`。写权限、时钟准确性和监视器失效时及时撤销由运维负责。程序信任已配置的本地文件，无法自行确认监视器仍在运行，也无法检测两次检查之间发生又被隐去的变更。
- 查询 [sys.database_recovery_status](https://learn.microsoft.com/en-us/sql/relational-databases/system-catalog-views/sys-database-recovery-status-transact-sql?view=sql-server-ver17) 的 `database_guid`，并核对服务器、库名、版本和 Service Broker GUID。读取 [sys.databases](https://learn.microsoft.com/en-us/sql/relational-databases/system-catalog-views/sys-databases-transact-sql?view=sql-server-ver17) 检查固定副本在线、只读、非 standby、无可用性副本和数据库快照标识。部署前确认账号能读取这些元数据。单独的 GUID、只读路由和连接选项均不足以证明数据版本固定。
- 运行中检查证据文件及已绑定的字段值。替换审计授权或延长有效期需要新审批。每次取用源会话重新设置并核对 READ COMMITTED、无活动事务、隐式事务关闭及 ANSI、标识符、XACT_ABORT 选项，见 [SQL Server 会话选项](https://learn.microsoft.com/en-us/sql/t-sql/functions/options-transact-sql?view=sql-server-ver17)。无键导出和直传保留单一游标，单 worker 时为身份检查预留第二个会话。DM8 每次使用新物理会话，核对主库、命名空间、时区、模式和其他已验证设置。
- 在线模式需保持证据直至全量校验结束。发现证据失效、源身份或已审批的源库结构不符，或无独立审计的源端断线时，保留现场和 `source-interrupted` 记录，停止接续。导出、装载、发布或校验时发现源行数或内容与初始扫描结果不符，也按此处理。不要删除记录或拼接两个版本。核对旧目标事务后，从新的一致源重新迁移到独立空目标，或改用已完成且已校验的[完整包](../package/README.md)。离线导入只依赖封存时刻的证据，无法涵盖此后的业务写入。

## 重试和中断

[分类器](../../internal/failure/class.go)按厂商错误码、[SQLSTATE](https://www.postgresql.org/docs/current/errcodes-appendix.html) 和驱动类型裁决。go-mssqldb v1.12.0 会丢失 TLS 握手时的底层错误类型。[SQL Server 连接器](../../internal/source/sqlserver.go)仅在握手报错与本次连接实际读写失败相符时还原底层错误。证书校验失败仍按完整性错误处理。事务结果单独约束重试。错误日志省略驱动原文、参数和行值。

| 类别 | 示例 | 操作 |
| --- | --- | --- |
| `transaction` | [SQL Server 1205](https://learn.microsoft.com/en-us/sql/relational-databases/errors-events/mssqlserver-1205-database-engine-error?view=sql-server-ver17)、DM8 -6403、40001 | 确认回滚或尚未写入后重试整个块 |
| `connection` | 08006、驱动连接断开、调用方仍在运行时的拨号超时 | 同样要求确认未提交，重新建连并核对证据 |
| `unknown` | COMMIT 响应丢失、回滚未确认、控制器失锁 | 退出 5，先按[恢复流程](../recovery/README.md)协调，绝不直接重写 |
| `permanent` | 权限、约束、数据错误、证据失效 | 停止自动重试，检查原因。已失效的冻结授权不得续用 |
| `resource` | 盘满、内存或临时文件预算不足 | 停止调度，按已确认的状态处置，保留原格式 |
| `integrity` | 身份、回执、工件或审批摘要冲突 | 退出 7，阻断并核查 |

`limits.retry_max_attempts` 默认为 5，含首次尝试。`limits.retry_budget_seconds` 默认为 120，从首次尝试开始计时。首次正常长查询不会因为重试预算而被截断。其后每次退避、建连、检查和执行共享剩余时间。首次等待 50 至 100 毫秒，随后窗口翻倍，最大 2 秒，每次在窗口的后半段随机取值。无键直传仅可在同一游标内重试当前内存批次。普通运行期故障在没有待协调结果且具备恢复条件时返回 4。预检及证据阻断返回 3。

第一次 Ctrl+C 关闭新块入口，已进入的块最多有 3 秒宽限，届时请求取消。数据库回滚与释放连接可能另需时间。第二次立即退出。两次中断均返回 130，缓存可能仍是 `LOADING` 或带 `UNKNOWN` 的 `RECOVERY_REQUIRED`。以目标账本和唯一认领协调为准。stderr 中读取行数含重试，已确认行数含原有有效回执，已校验行数仅累计独立比较匹配的表。未知总量不估算百分比。

## 实测

2027-01-01 在 Linux amd64、Go 1.27.4、CGO 关闭、SQL Server 2022 CU27 和 [DM8 网关组合](../dm8/README.md)执行 `make integration-evidence` 和 `make integration-recovery`。故障控制只在 `dbarkfaults` 测试构建和独立容器中使用。

- [源库测试](../../cmd/dbark/evidence_test.go)拒绝缺少、撤销和 GUID 错误的记录，拒绝可写库冒充固定源。恢复副本设为只读后封存成功，改回可写后新封存失败，已封存完整包仍能重发相同审批。无键表首个文件落盘后撤销审计，第二个数据文件和完整包清单都没有发布。
- [中断导出测试](../../cmd/dbark/evidence_test.go)在写完一个数据块后结束进程。重启时首次发现审计撤销、冻结撤销或源库不符后，恢复原证据仍无法封存。完整包和单表 spool 均保留已有文件。错误密钥、损坏的起始记录或导出模式不符会在检查源之前被拒绝，不会据此写入中断记录。
- 在单表 spool 封存后、外部 capture 发布前结束进程，再分别模拟审计撤销、冻结撤销、源身份或结构变化及无审计断线。恢复原证据后重试仍退出 3，已封存文件不变。并发恢复期间另一进程记录的中断同样会阻断审批。重发已有审批时发现源中断，[装载测试](../../cmd/dbark/package_dm8_test.go)确认原审批文件保持不变，不能再用它启动装载。完整离线包仍按封存时刻的证据恢复审批。
- 通过测试代理分别丢弃 SQL Server 的预登录响应、TLS 握手响应和源身份核对后的首个目录查询响应。无独立审计时，重启未封存导出、`resume` 和 `verify` 均写入 `source-interrupted`，恢复连接后重试仍退出 3，已写文件和目标进度保持不变。有连续审计时，本次命令报告连接错误。重新执行可完成导出或恢复装载并通过全量校验。导出测试还覆盖握手期间的 TCP 重置。连接串格式错误、密码错误或不信任服务器证书时，原导出保持不变，更正本地配置后可继续。
- 在源表新增一列，分别重启完整包导出、单表 spool、`resume` 和 `verify`。四种操作均退出 7 并记录 `source-interrupted`。删除该列后重试仍退出 3，原有导出文件、运行缓存和目标进度不变。只改本地 schema 选择、预期对象清单、分块行数或目标能力档案路径时不会记录源中断，恢复配置后可继续导出。
- 在审计仍有效时修改初扫后的源数据。稳定键分块与无键表分别测试改值、少行、多行，单表 spool 也测试多行。当次导出退出 7，恢复原值后重试退出 3，目录内容不再变化。仅损坏本地数据块时不会写入源中断记录，恢复原文件后可继续导出。
- [独立比较测试](../../cmd/dbark/comparison_test.go)在审计仍有效时修改第一块，并在该块读完后断开 SQL Server 连接。断线前已写入 `source-interrupted`，恢复原值后仍不能接续。行数不符、提前到达主键上界、分块摘要不符或无键表非空值数量变化时，即使后续排序空间不足，或全量校验在末块触及本地读取上限，也会保留已发现的差异。未发现源变化时，同样的断线或本地限制可在恢复连接、调整预算后重试。
- 无键表行数不变，分别将全空列改为非空、全非空列改为空，让排序在第一行耗尽磁盘预算。两种情况都记录源中断，恢复原值后仍拒绝接续。单表 spool 和完整包重启时遇到首行就超出已封存列统计的值，已写数据块保持不变。稳定键表还覆盖首行解码后断线、同一行后续列超过本地上限，以及分块摘要刚可核对时写入器失败。仅出现本地限制或写入失败时仍可重试。
- 源端将已通过预检的 `NCHAR(4)` 列改为目标定长列无法精确表示的值。稳定键表、无键表、单表 spool 和装载在实时重读时停止，装载只保留先前提交的两行。全量校验记录 `invalid_comparison_value`，发布 `BLOCKED` 报告并退出 6。还原原值后这些操作均无法接续。重读时超过目标行宽上限也会中断。首次预检发现不合规的值，或仅因本地 `max_value_bytes` 调小而失败，可以纠正后重试。
- [进程测试](../../cmd/dbark/evidence_dm8_test.go)在第二块已认领时由测试管理员断开真实 SQL Server 会话。有独立审计时整块重试一次，DM8 最终五行、四条块回执。限制一次尝试时返回 4，恢复后正确。无审计时阻断并给出处置，重启仍无法续写。
- R-T18 撤销冻结，或在一次性测试库中使用 [NEW_BROKER](https://learn.microsoft.com/en-us/sql/t-sql/statements/alter-database-transact-sql-set-options?view=sql-server-ver17) 改变身份，DM8 仅保留第一块的两行。R-T19 只修改第一块中已提交行的非键值，行数和最大主键保持原值，审计撤销后第二块未提交。无审计的校验报告包含保证范围提示。
- 启动 `resume` 时首次发现审计撤销、冻结撤销、冻结版本改变或源库不符，以及启动 `verify` 时首次发现审计撤销，均写入 `source-interrupted`。恢复原证据或连接后重试仍退出 3，运行缓存与目标进度保持原值。
- [无键表发布](../keyless/README.md)与[全量校验](../verification/README.md)会记住已经查实的源值变化，即使两端同时修改或转换后的值仍相同。校验会保留当次差异报告并退出 6，改回原值后重试退出 3。仅目标端有差异时，修复目标后仍可重新校验。
- 第一次中断时放行活动块，四行提交且第三块没有开始。第二次中断在提交前强退，保留两行，无虚构结果。两种运行均能恢复并全量校验。丢失提交响应后在唯一认领等待时中断，退出 130 且保留 UNKNOWN。
- 设置 `DBARK_V8_ROOT` 为升级前含 `bin/dbark` 和配套 DM8 证据的构建目录，可复测旧版停写记录的状态、恢复和校验。仅此处列出的数据库组合做了实测，其他 SQLSTATE 的单元测试不构成迁移线路验收。
