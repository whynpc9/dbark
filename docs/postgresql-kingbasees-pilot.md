# PostgreSQL → KingbaseES 停写迁移操作手册

本手册对应 [T303 试点与黄金值](../evidence/pilot/postgresql-kingbasees/README.md)。实测为 PostgreSQL 17.6、KingbaseES V009R002C012 的 pg 模式和 Linux amd64 客户端。正式作业须另做迁移窗口、容量、业务 SQL 和权限验收。每个步骤保留原工件，下一步只接受独立审批记录中的摘要。

## 1. 准备专用环境

- 源账号需要连接权限、所选 schema 的 `USAGE`、表、视图和序列的 `SELECT` 以及 `pg_catalog.pg_control_system()` 的 `EXECUTE`。向 DBA 索取整库预期对象清单。行级安全、目录权限缺口和不可见依赖必须先解决。
- 在可写主库上用独立小写登录角色拥有同名空 schema，保留默认 ACL。角色不得有超级用户、建库、创建角色或绕过行级安全的权限。确认数据库和角色的 `ora_input_emptystr_isnull=off`，会话采用读已提交。禁用读写分离。保留足够的语句及锁等待时间供整表回读、创建约束和事务协调使用。
- 使用[已核对的驱动](../evidence/targets/README.md)和同轮实测的 `profile.json`、`evidence.json`。从[配置样例](../examples/postgresql-kingbasees.yaml)复制成 `migration.yaml`，更新源 schema、目标角色与映射、档案和私有 CA 路径。通过受控环境提供 `MIGRATE_SOURCE_DSN`、`MIGRATE_TARGET_DSN`、`MIGRATE_ARTIFACT_KEY`。前两者分别用 `postgresql://` 和 `kingbase://`，URL 中的特殊字符须百分号编码。密钥为随机 32 字节的标准 Base64，须独立保管。
- 保持证书和主机名校验。工作目录、暂存区、离线包和审批记录限制为操作员可读写。预留装载日志、完整加密包及外部排序的临时磁盘。PG 行帧上限为 1 MiB，另受值、行、批、块及进程预算约束。先用实测最大值和代表性大表演练。

```sh
umask 077
export GOKB_ZIP=/path/to/KingbaseES_V009R004C019B0004_GOLANG.zip
make build TAGS=kingbasees
bin/dbark version --verbose
mkdir -m 700 work
bin/dbark check-config --config migration.yaml
bin/dbark inspect --config migration.yaml --out work/inventory.json
bin/dbark plan --config migration.yaml --inventory work/inventory.json --out work/draft
```

## 2. 核对范围与审批

在 `source.expected_objects` 下填写[整库清单](../cmd/dbark/testdata/pilot/postgresql-objects.json)同结构的数组，建议在首次检查前完成。清单变动后重新检查并使用新输出路径。试点选择 `src`，其余两个 schema 的负例仍计入整库核对。确认范围内无漏项、无未处置阻断或未验证项。按 `name_mapping` 检查折叠冲突与 63 字节标识符限制。不要手工执行或编辑生成的 DDL。

设置 `verification.level: full`、`verification.views: result_validated` 和 `policy.no_stable_key: table_spool`。单列整数主键按范围读取，复合整数主键和无键表依赖加密整表暂存。分区和继承须批准逐表展平，目标父表不会隐式包含子表。检查序列的所有消费者及手工改写视图的定义、依赖和哈希。参见[支持范围及拒绝条件](../evidence/postgresql-kingbasees/README.md)。

试点有一项语义变化。源唯一键 `external28` 使用 `NULLS NOT DISTINCT`，目标允许相同租户重复出现 NULL。由业务负责人决定是否接受。拒绝时停在计划阶段。接受时在现有 `policy` 下增加相应审批条目，第一次提交对象 ID、动作和单号，省略摘要，用新目录生成待审计划。核对 `impact` 并批准后才填入该轮的 `approval_hash`。

```yaml
policy:
  structure_approvals:
    - object_id: "<唯一约束的 stable_id>"
      action: accept_nulls
      approval_ref: "<审批单号>"
      approval_hash: "<获批变更摘要>"
```

```sh
bin/dbark plan --config migration.yaml --inventory work/inventory.json --out work/plan
```

确认 `executable=true`，复核 `work/plan/plan.json` 和相邻 `ddl.sql`。独立保存 `plan_hash`，以下用 `PLAN_SHA256` 引用。修改映射、规则或覆盖文件后须重新审批。

## 3. 冻结并选择一种交付方式

停止业务写入、DDL、定时任务、取号和预分配，排空事务，确认旧会话不能再消费缓存号段。由 DBA 根据本次清单与真实冻结窗口填写 `freeze.json`。以下示例含一条序列。无序列时可省略末两项。多条序列逐一声明用途，含直接调用的序列须确认没有其他未列出的绑定，使用 `direct_calls_no_other_bindings`。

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
  "schema_frozen": true,
  "generators_frozen": true,
  "sequence_usage": {"<ticket28 的 stable_id>": "catalog_defaults_only"}
}
```

v1 停写声明依赖现场管理。保持源端冻结，安排独立监视并保留记录。工具可以发现已观察到的变化，无法排除两次读取之间发生又撤销的写入。

**直连装载**使用相同冻结版本完成封存、装载、恢复和全量校验。保留暂存目录及密钥。

```sh
bin/dbark capture --config migration.yaml --plan work/plan/plan.json \
  --expected-plan-hash "$PLAN_SHA256" --freeze-evidence freeze.json --out work/capture.json
```

核对封存状态、源身份和计划摘要，经独立复核后取得 `CAPTURE_SHA256`。确认目标仍为空且独占。

```sh
bin/dbark apply --config migration.yaml --plan work/plan/plan.json \
  --expected-plan-hash "$PLAN_SHA256" --capture work/capture.json \
  --expected-capture-hash "$CAPTURE_SHA256" --freeze-evidence freeze.json \
  --run-dir work/run --yes
bin/dbark status --config migration.yaml --run-dir work/run
bin/dbark verify --config migration.yaml --run-dir work/run --level full
```

**完整离线包**用下列步骤替换直连装载。封存后另存并复核命令输出中的两份摘要。传送整个包目录，密钥和审批记录走独立渠道。目标侧使用相同计划约束、目标档案和密钥。导入和校验无需源连接。若封包后源库恢复写入，包只反映冻结时的数据，后续变化需另行处置。

```sh
bin/dbark capture --config migration.yaml --plan work/plan/plan.json \
  --expected-plan-hash "$PLAN_SHA256" --freeze-evidence freeze.json --package-out offline
# 审批并转移后，在目标侧执行
bin/dbark apply --config migration.yaml --package offline --expected-plan-hash "$PLAN_SHA256" \
  --expected-capture-hash "$CAPTURE_SHA256" --run-dir work/run --yes
bin/dbark verify --config migration.yaml --package offline --run-dir work/run --level full
```

## 4. 处理中断

先用 `bin/dbark status --config migration.yaml --run-dir work/run` 只读核对主库账本和本地缓存。保留配置、审批、档案、原计划、冻结与封存证据、暂存或完整包、密钥和整个运行目录。确认旧控制器停止、源版本连续、目标独占后，直连使用 `bin/dbark resume --config migration.yaml --run-dir work/run`。离线恢复另加 `--package offline`。完成后重新做全量校验。

| 情况 | 操作 |
| --- | --- |
| 退出 2 或 3 | 检查参数、权限、证据、审批和预算。发现 `source-interrupted` 时保留标记，重新建立一致版本并规划新运行 |
| 退出 4、5 或出现 `UNKNOWN` | 由 DBA 查主库控制锁、在途事务和提交结果。旧事务仍可能提交，无可见回执时也不得直接重发。待其结束后用原运行协调 |
| 退出 6 | 核对全表计数、内容多重集、视图和约束差异。禁止切换 |
| 退出 7 | 核查工件、物理对象、源版本和账本归属。不得编辑账本、强制接管、删除标记或人工补行 |
| 退出 130 | 取消后先核对状态和事务结局，随后按相应阶段恢复 |

未封存的无键表须从头导出。封存后按认证块和目标物理身份协调。表回执提交响应丢失时先查原表和回执。序列 `setval` 可能在状态登记前生效，只能由原运行核对已封存的位置。禁止用 `nextval` 试取、按 `MAX(id)+1` 重设、重跑 `apply` 或执行自动清理。

## 5. 交接

仅在 `work/run/verify.json` 和 `status` 都显示 `READY_FOR_CUTOVER`、未知块为零、所有表匹配、约束与序列有效、视图结果通过、所有批准变更和范围外对象已复核时才进入人工交接。归档报告和工件摘要，逐项完成环境、权限、应用 SQL、函数与触发器替代、停写连续性和回退预案检查。业务负责人另行批准。

停止所有迁移进程，维持独占。DBA 对照审批记录和 `work/run/recovery.json` 核实运行号、身份及控制表摘要。下列 ksql 事务示例中的 `dbark_probe` 换成获批的目标 schema，三个变量分别来自该文件的 `run_id`、`identity_hash` 和 `control_hash`。在可写主库执行，先检查返回值再决定提交。

```sql
BEGIN;
UPDATE dbark_probe."MIGRATION_JOBS" SET job_state='WRITES_OPEN'
 WHERE job_state='READY_FOR_CUTOVER' AND run_id=:'run_id'
   AND identity_hash=:'identity_hash' AND catalog_hash=:'control_hash'
 RETURNING run_id,job_state;
```

只在恰好返回一行且运行号和状态匹配时执行 `COMMIT;`，否则 `ROLLBACK;` 并排查。独立核实 `WRITES_OPEN` 后才开放业务写入。业务取号后旧序列证明会失效。禁止再用旧运行恢复、复验、清理或重新设号。切换后遇到故障按业务回退预案处理新增写入，禁止把账本改回原状态。
