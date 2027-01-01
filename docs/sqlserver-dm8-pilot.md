# SQL Server → DM8 受限试点操作手册

仅用于经授权的隔离演练。若只想重跑合成小库与故障用例，按[验收记录](../evidence/pilot/sqlserver-dm8/README.md)执行即可。以下步骤供源库 DBA、目标库 DBA、迁移操作员和业务验收人分阶段操作。以固定只读源、在线读取、加密单表暂存和完整结果验证为例。全程保留同一份审批材料。

**停止条件**　源版本或目标归属不明、有未决事务、尚未完成全量校验或任何现场确认项未处置时，保持业务停写，禁止切换。测试容器的自动审批和审计文件仅用于合成数据。

## 1. 确认环境和责任人

| 负责人 | 启动前应确认的事实 |
| --- | --- |
| 源库 DBA | SQL Server 2022 CU27，兼容级别 160。准备数据库级 `VIEW DEFINITION`、选中范围的 `SELECT` 和读取 `sys.sql_expression_dependencies` 的权限。独立导出预期对象清单，覆盖整库，包括未选 schema。核对行过滤、隐藏定义和库身份 |
| 目标库 DBA | DM8 244896 单机 NORMAL，`COMPATIBLE_MODE=0`，UTF-8。使用同名专用账号和空 schema，禁止业务写入、DDL 和取号。核实[目录、锁及建对象权限](../evidence/transfer/README.md)、本机证书网关及其后端链路。不得从备库协调或允许驱动自动切换 |
| 操作员 | 核对 [实测组合及边界](../evidence/README.md)、驱动来源、平台、授权、时钟、证书和网络。估算最大表、行、单值、暂存和外部排序空间、目标数据盘和日志。计入独立回读和恢复时间，约定冻结负责人、审计负责人、窗口和超时撤销方式 |
| 业务负责人 | 审批范围、未来行为变化、函数和触发器替代方案、权限、应用查询、事务及回退预案。确认停写窗口内谁有权宣布撤销或交接 |

准备经核验的目标 `profile.json` 和同目录的 `evidence.json`。需要重新探测时，只在等价的一次性实例上按[探测流程](../evidence/dm8/README.md)执行。探针会建对象、制造故障和断连。试点使用 `dm+tls` 回环网关，原生直连的服务端身份验证仍为 `unverified`。

从仓库根目录构建。下文以 Bash 和 jq 为例，每组命令均须核对上一步结果后再执行。把新建的私有作业目录路径记入作业记录。恢复时回到原目录，保留原配置和工件。

```sh
umask 077
set -o noclobber
make build TAGS=dm8
repo=$PWD
dbark="$repo/bin/dbark"
"$dbark" version --verbose
job=$(mktemp -d "$HOME/dbark-pilot-24.XXXXXXXX") &&
  cd "$job" && mkdir -m 700 work && pwd
```

通过凭据系统注入 `MIGRATE_SOURCE_DSN`、`MIGRATE_TARGET_DSN` 和 `MIGRATE_ARTIFACT_KEY`。密钥为随机 32 字节的标准 Base64，妥善托管，恢复和复验仍需原密钥。关闭命令回显，不把值放入参数、YAML、日志或版本库。将两个 CA 文件和目标档案放到新建的作业目录，文件名见下方配置。配置路径相对 YAML 所在目录。

## 2. 检查清单，分两轮审批

以下配置对应[固定 seed 的试点库](../cmd/dbark/testdata/pilot/sqlserver.sql)。`DBARK_PROBE` 为隔离目标账号。其他库须换成业务方独立确认的整库清单、实际命名空间和实测档案，重新核定所有预算。不得用本次 `inspect` 输出反过来生成预期清单。

```sh
expected=$(jq -ce . "$repo/cmd/dbark/testdata/pilot/sqlserver-objects.json")
cat >migration.yaml <<YAML
format_version: 1
source:
  kind: sqlserver
  dsn_env: MIGRATE_SOURCE_DSN
  ca_file: source-ca.pem
  schemas: [dbo]
  expected_objects: $expected
  audit_file: audit.json
target:
  kind: dm8
  dsn_env: MIGRATE_TARGET_DSN
  ca_file: gateway-ca.pem
  namespace: DBARK_PROBE
  schema_mappings: [{source: dbo}]
  profile_file: target-profile/profile.json
policy:
  consistency: immutable_source
  no_stable_key: table_spool
verification: {level: full, views: result_validated}
limits: {chunk_target_rows: 2, workers: 2, batch_rows: 2}
security: {encryption_key_env: MIGRATE_ARTIFACT_KEY, spool_dir: scratch}
YAML
"$dbark" check-config --config migration.yaml
"$dbark" inspect --config migration.yaml --out work/inventory.json
```

`check-config` 只校验配置和凭据引用。确认 `inventory_complete=true`，预期与实际均为 21 个对象。`dbo` 内 12 个进入审批，另外 9 个拒绝对照留在 `rejected`。若扩大到两个 schema，名称冲突、函数及其依赖、复合主键和无界单值等应阻断，无可执行 DDL。检查不完整时先修复可见性或清单差异，用新路径重新检查。

在已有 `policy` 节点内加入下列两项。用 `client24` 表的 `stable_id` 和本次审批编号替换占位值。首轮保留注释。

```yaml
  structure_approvals:
    - object_id: "<client24 的稳定 ID>"
      column_ordinal: 1
      action: reseed_identity
      approval_ref: PILOT-24
      # approval_hash: "<该结构变更的审批摘要>"
  # type_approvals: ["<bill24 的类型审批摘要>"]
```

```sh
"$dbark" plan --config migration.yaml --inventory work/inventory.json --out work/review
```

本例首轮预期退出 3。核对 `work/review/plan.json` 中每项 `decision`、`reasons`、目标映射、视图依赖、表达式及数据前提。仅以下两项可按本次合成数据的审批继续。

- `client24` 的 `structure_changes` 应只有 `reseed_identity`。目标以封存续接值建表，以后清空重置时的起点可能改变。审批人核对后填入该项的 `approval_hash`。
- `bill24` 的 `type_mappings` 应只披露日期范围缺口和 UTF-16 码元到字符的长度单位变化。确认 1582 年 10 月 5 日至 14 日没有待迁值，评估未来写入行为。批准后将表级 `type_approval_hash` 加入 `type_approvals`。封存仍将逐值检查。

取消对应配置行的注释并填入批准值。任何其他阻断或未验证项都须先处置。不要通过删除依赖或开启全局有损转换放行。

```sh
"$dbark" check-config --config migration.yaml
"$dbark" plan --config migration.yaml --inventory work/inventory.json --out work/plan
```

复核 `executable=true`、`work/plan/plan.json` 和 `work/plan/ddl.sql`。不要手工执行 DDL 模板。由审批方独立保存 `plan_hash`，操作员从受控审批记录取得 `PLAN_SHA256`。所有输出使用新路径，不覆盖历史工件。

## 3. 冻结、封存与装载

1. 停止业务写入、计划任务、结构变更、取号、号段预留和重设操作。排空在途事务，确认旧号段不会继续使用。记录起点、负责人和时限。准备同一身份的固定只读源，核对其目录与获批清单一致。程序不会替 DBA 执行停写或强制断开会话。
2. DBA 按[冻结证据 v2](../evidence/continuity/README.md)生成 `freeze.json`。核对服务器指纹、库名、冻结代号、审计编号、UTC 起止时间、停写、排空和结构冻结。加入 `generators_frozen: true` 和[逐序列用途](../evidence/generators/README.md)。本例 `sequence_usage` 以 `ticket24` 的稳定 ID 为键，值为 `catalog_defaults_only`。
3. 独立监视器维护 `audit.json`，核对数据库 GUID、审计编号和冻结代号，连续观察须覆盖整个冻结窗口。证据失效、源被替换或恢复写入时立即撤销。只读状态、行数或最大主键相同都不足以证明连续性。保持冻结和监视直到验收与交接结束。
4. 确认目标仍空且独占。使用原审批摘要封存。无键表的加密暂存要与作业一起保留。

```sh
"$dbark" capture --config migration.yaml --plan work/plan/plan.json \
  --expected-plan-hash "$PLAN_SHA256" --freeze-evidence freeze.json \
  --out work/capture.json
```

复核 `status=captured`、`evidence_level=immutable_source`、源身份和计划摘要，独立审阅并保存 `capture_hash`。取得 `CAPTURE_SHA256` 后才允许向目标写入。

```sh
"$dbark" apply --config migration.yaml --plan work/plan/plan.json \
  --expected-plan-hash "$PLAN_SHA256" --capture work/capture.json \
  --expected-capture-hash "$CAPTURE_SHA256" --freeze-evidence freeze.json \
  --run-dir work/run --yes
"$dbark" status --config migration.yaml --run-dir work/run --format json
```

`DATA_LOADED` 只表示装载阶段完成。若进程中断，保留 `work`、`scratch`、审批记录、冻结与审计证据、原配置、原能力档案及密钥，按下表处置。不要重复执行 `apply` 覆盖旧运行。

## 4. 退出码和恢复决策

| 退出码 | 当班人员的下一步 |
| --- | --- |
| 0 | 仅当前命令成功。查看阶段状态、审批条件及 `ready_for_cutover`，按下一关继续 |
| 2 | 检查参数、配置、凭据引用和覆盖文件。核对工件版本后重试原步骤 |
| 3 | 检查可见性、能力、证据、待审批项和资源预算。修复前禁止写入。若需改变批准范围或分块，重新规划和封存 |
| 4 | 操作失败。查看目标和已记录状态，恢复连接或资源后按原运行协调。状态不明按 5 处置 |
| 5 | 提交或 DDL 结果未决。保持独占，按下方 `UNKNOWN` 流程协调，禁止直接重发块或 DDL |
| 6 | 校验不一致。保留报告和加密详情，核对差异桶、行数、结构与源版本。禁止切换或自动修复。先归档再复验 |
| 7 | 工件、审批、身份或安全检查失败。停止写入，核对是否已交接、物理对象被替换或证据断裂。无法证明原运行安全时隔离旧目标，重新审批新运行 |
| 130 | 人工中断。等待旧进程及事务退出，检查是否留下未决结果，再决定恢复或重做 |

异常退出、机器掉电或强杀时也需先查状态。**遇到 `RECOVERY_REQUIRED`、`UNKNOWN` 或回执不可见，按未决处理。**

1. 停止其他控制器，确认旧连接、写入事务和 DDL 状态。只对原主库和命名空间查询 `status`，核对 `run_id`、`target`、`cache_state`、`differences`、当前及废弃代次。缓存缺失、损坏或领先时以目标事实和正式恢复凭据为准。备库、路由不明、已有业务写入或 `WRITES_OPEN` 均禁止恢复。
2. 核对原计划、封存、冻结连续性、独占和恢复凭据。保留 `source-interrupted` 标记。源版本中断后禁止补签新证据续旧块。确认旧事务已终结、原运行仍可恢复时，使用同一目录执行下列命令。

```sh
"$dbark" resume --config migration.yaml --freeze-evidence freeze.json --run-dir work/run
"$dbark" status --config migration.yaml --run-dir work/run
```

3. `resume` 先协调再继续。提交响应丢失时，已完成回执应跳过。首次没有可见回执，旧提交仍可能完成，须等事务和唯一键协调得出结论。DDL 依据意图、目录和物理编号核实。同名重建、归属不明、失锁或持续未决时停止，交 DBA 排查。禁止编辑账本、删除控制表或手动补行。详见[块恢复](../evidence/recovery/README.md)和[归属](../evidence/ownership/README.md)。

## 5. 全量验收、归档与交接

```sh
"$dbark" verify --config migration.yaml --freeze-evidence freeze.json --run-dir work/run --level full
"$dbark" status --config migration.yaml --run-dir work/run
```

逐项核对 `work/run/verify.json`，记录证据和签字人。任一项未满足都不能交接。

- [ ] `scope_complete=true`，预期清单与实际一致，所有范围外对象、逐项排除和行为变化均已核准。没有未处置的 `blocked` 或 `unverified`。现场补足 `environment_unverified` 各项。
- [ ] 源证据在有效期内，`full` 独立扫描和精确行数一致，目标仅含批准范围，逐表摘要、重复次数和黄金值通过。`sampled` 只能用于预演。
- [ ] 约束、索引、生成列、序列与自增列通过。无试取号。全部视图均为 `result_validated`。本例预期 `passed_with_approved_changes`，无列值降级。
- [ ] 目标账本与本地状态均为 `READY_FOR_CUTOVER`，`ready_for_cutover=true`，无未决块、缓存差异、旧事务和待协调 DDL。确认报告与本次计划、封存及运行一致。
- [ ] 敏感信息扫描已通过，权限、函数与触发器替代、应用 SQL、事务、回退方案和切换窗口均由业务与 DBA 复核。处理 `application_cutover_pending` 中的全部事项。
- [ ] 归档审批、现场证据、命令摘要、公开报告、加密详情和恢复所需工件。密钥独立保管。按策略处理临时盘和保留期限。

如有废弃代次，在业务写入前先预览。核对运行号、物理对象和各代次行数。不要删除当前代次或控制表。

```sh
"$dbark" cleanup --config migration.yaml --run-dir work/run --dry-run
```

清单为空时跳过下一步。确有清理需要且清单已获批准时，使用独立保存的 `CLEANUP_SHA256` 执行。

```sh
"$dbark" cleanup --config migration.yaml --run-dir work/run \
  --expected-cleanup-hash "$CLEANUP_SHA256" --yes
```

完成清理和最终复核后，停止 dbark 写进程。DBA 按[有条件的交接语句](../evidence/cleanup/README.md)核对命名空间、运行号和两个审批摘要，关闭自动提交，确认恰好影响一行再提交。独立确认 `WRITES_OPEN` 后才授予业务写权限并切换流量。此时 `status` 仍可查，`ready_for_cutover=false` 属于预期。禁止用旧运行恢复、清理、复验或重新设号。若切换后出现故障，执行已审批的业务回退预案，先协调新写入，不把账本状态改回去。
