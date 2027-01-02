# dbark

dbark 是用 Go 编写的离线全量迁移 CLI。它检查 SQL Server 和 PostgreSQL 目录，按目标档案生成计划，在业务停写后封存源数据版本，向空目标装载数据，并独立校验表内容和视图结果。中断后按目标目录和块回执恢复。下表列出 Linux amd64 隔离环境的合成小库试点，生产切换仍需现场验收。独立的 `adapter-probe` 可探测两个源端和按需编译的 DM8、KingbaseES、OceanBase MySQL 目标端。发布条件见 [PRD](PRD.md)。

**使用候选包**　先读[发行和窗口估算手册](docs/release.md)。`v1.0.0-rc.1` 限 Linux amd64 内部演练。基础包仅含 OceanBase MySQL 目标，DM8 与 KingbaseES 分别构建。驱动再分发许可需人工确认，未公开发布。参阅[六条线路的能力报告](evidence/README.md)和[分阶段性能实测](evidence/performance/README.md)。

| 受限试点 | 独立验收 | 操作步骤 |
| --- | --- | --- |
| SQL Server → DM8 | [记录与黄金值](evidence/pilot/sqlserver-dm8/README.md) | [试点手册](docs/sqlserver-dm8-pilot.md) |
| PostgreSQL → KingbaseES | [记录与黄金值](evidence/pilot/postgresql-kingbasees/README.md) | [试点手册](docs/postgresql-kingbasees-pilot.md) |
| SQL Server → KingbaseES | [记录与黄金值](evidence/pilot/sqlserver-kingbasees/README.md) | [交叉线路操作步骤](docs/cross-routes.md) |
| PostgreSQL → DM8 | [记录与黄金值](evidence/pilot/postgresql-dm8/README.md) | [交叉线路操作步骤](docs/cross-routes.md) |
| SQL Server → OceanBase MySQL | [记录与黄金值](evidence/pilot/sqlserver-oceanbase_mysql/README.md) | [直连迁移手册](docs/oceanbase-mysql.md) |
| PostgreSQL → OceanBase MySQL | [记录与黄金值](evidence/pilot/postgresql-oceanbase_mysql/README.md) | [直连迁移手册](docs/oceanbase-mysql.md) |

## 构建与运行

使用 Go 1.26 或更高版本。CI 固定使用 Go 1.27.4。构建和使用 CLI 无需 Docker。

```sh
make build
bin/dbark version --verbose
bin/dbark check-config --config examples/migration.yaml
```

也可直接运行 `CGO_ENABLED=0 go build -trimpath -mod=readonly -o dbark ./cmd/dbark`。
`version --verbose` 列出当前二进制的版本、构建平台、Go 版本、可用的 VCS 信息、已编译适配器和协议版本。默认构建提供检查、规划和封存。DM8 装载、状态查询、恢复、校验和清理需要 `dm8` 构建标签。

机器结果是 stdout 上的单个 JSON 文档。`version` 和 `check-config` 可用 `--out FILE` 改写至新文件。进度和错误只写 stderr。阶段成功与是否允许切换分别见 `status` 和 `ready_for_cutover`。

## PostgreSQL → KingbaseES

按[配置样例](examples/postgresql-kingbasees.yaml)指定 PostgreSQL 17 源 schema、同名账号拥有的空目标 schema 和 KingbaseES 实测档案。使用经授权的 Gokb 原包构建目标适配器。

```sh
export GOKB_ZIP=/path/to/KingbaseES_V009R004C019B0004_GOLANG.zip
make build TAGS=kingbasees
bin/dbark check-config --config examples/postgresql-kingbasees.yaml
```

支持高精度小数、时间、UUID、二进制、文本、布尔、JSON 和 JSONB。单列整数主键可按范围读取，复合整数主键和无键表使用加密整表暂存。支持受控的 B-tree、唯一约束、外键、整数 CHECK 与默认值、存储生成列和普通视图。金仓对可空唯一键的 NULL 处理可能与 PostgreSQL 17 不同，计划会要求逐项审批。包含序列时还须冻结分配并声明每个序列的使用范围。

按物理表分别读取分区和继承层级，展平成独立表前须逐表批准。负尺度等会改变未来写入行为的小数声明也须逐列批准。保持源库停写和目标独占。每条目标连接都检查空串与 NULL 的处理。见[操作步骤、实库结果和故障恢复记录](evidence/postgresql-kingbasees/README.md)。该线路仅支持全量校验，未开放清理和自动接管。

## SQL Server 和 PostgreSQL → OceanBase MySQL

用 `make build TAGS=oceanbase` 构建，选择 [SQL Server 配置](examples/sqlserver-oceanbase_mysql.yaml)或 [PostgreSQL 配置](examples/postgresql-oceanbase_mysql.yaml)。两条线路使用独立的 v14 映射规则，直连 OceanBase CE 4.3.5.6 可写 MySQL 用户租户。要求同名账号、专用空库、停写和全量校验。使用强一致回执、单行预编译写入和加密整表暂存。自增和序列续接会阻断计划。`LOAD DATA` 和外部加载器保持关闭。见[探测权限、类型边界和隐式提交恢复步骤](docs/oceanbase-mysql.md)。

## SQL Server → KingbaseES 和 PostgreSQL → DM8

使用[SQL Server → KingbaseES 配置](examples/sqlserver-kingbasees.yaml)或[PostgreSQL → DM8 配置](examples/postgresql-dm8.yaml)。两条线路分别生成 v13 计划，使用不同的源编码、映射规则和目标能力档案。要求停写、全量校验和独占空目标。无键表使用加密整表暂存。审批前请核对[类型、约束、序列和恢复限制](docs/cross-routes.md)。下文 SQL Server → DM8 的列转换和无键表直传选项只适用于该线路。

## SQL Server → DM8 检查与规划

用[配置样例](examples/migration.yaml)设置源库、源 schema 和目标命名空间。源连接使用下节的 SQL Server URL 格式，私有 CA 可用 `source.ca_file` 指定。将 `target.profile_file` 指向经核对的 DM8 探测档案，同目录应有配套的 `evidence.json`。两个路径相对 YAML 所在目录解析。

```sh
mkdir -m 700 work
bin/dbark inspect --config migration.yaml --out work/inventory.json
bin/dbark plan --config migration.yaml --inventory work/inventory.json --out work/plan
```

- `inspect` 读取 SQL Server 2022 系统目录，先记录整库可见对象，再按 `source.schemas` 原名选择范围。可用 `source.expected_objects` 核对整库清单。需要数据库级 `VIEW DEFINITION` 和范围内的 `SELECT`，有表达式依赖时还需读取 `sys.sql_expression_dependencies`。权限缺口、行过滤或清单差异会使 `inventory_complete=false`，返回 3。
- `plan` 离线读取清单和目标能力证据，不连接源库或目标库。它在新目录生成 `plan.json` 和 `ddl.sql`。审批时请单独保存 `plan_hash`，检查每个对象的裁决、目标映射和数据前提。工件和目录均拒绝覆盖，stdout 输出阶段摘要。
- 新建 v10 计划需要 v5 清单和含 `max_identifier_bytes` 的实测档案。在 `target.schema_mappings` 中逐个列出源 schema，包括 `dbo`。多个 schema 迁入同一命名空间还要分别指定前缀并批准整套映射。排除对象需填写原因及逐项审批。见[整库清单、名称规则与审批示例](evidence/scope/README.md)。
- 有单列整数主键的表按键范围装载。当前的列映射覆盖整数、布尔、精确十进制、金额、浮点、有限长文本和二进制、日期时间、UUID 及 rowversion 历史值。缺少关键实测证据、名称冲突或未处理的不支持项返回 3。工件格式、摘要或配置范围不符返回 7。
- 无主键表默认使用 `table_spool`，封存时按表写入加密数据块，保留重复行。请为 `security.spool_dir` 预留空间并保留这些文件直到校验完成。计划会用 `restart_whole_table_if_direct` 提示改用直传时的代价。如能接受**表回执前中断就整表重读、旧副本占用目标空间**，可显式设置 `policy.no_stable_key: table_generation` 后重新生成计划。按 `restart_whole_table` 逐表核对成本。复合主键或非整数主键仍会阻断。详见[无键表代次和发布](evidence/keyless/README.md)。
- 整数唯一约束、普通及唯一索引、外键、整数默认值、CHECK 和生成列需要 `integer_structure` 实测证据。可空唯一键放宽、约束重新验证、生成列物化或改为虚拟列均须逐项批准。请核对[结构规则及审批示例](evidence/structure/README.md)。
- SQL Server 的 `INT`、`BIGINT` 自增列和序列仅支持非循环、正向步长 1。含自增列须批准续接种子，含缓存序列须批准目标 `NOCACHE`。封存前还要暂停取号、预留号段和重设操作，在冻结证据中说明序列用途。对应实测能力、权限与范例见[自增列与序列续接](evidence/generators/README.md)。
- 若返回 `type_behavior_approval_required`，逐表审阅 `type_mappings` 中的字符长度单位、时间范围和历史版本机制等变化，把同意的 `type_approval_hash` 加入 `policy.type_approvals`，再用新目录生成最终计划。该审批不能放行现有值的精度损失。见[类型规则与审批示例](evidence/types/README.md)。
- 需要舍去 `time(7)` 的第七位小数秒或将 `datetimeoffset` 统一为 UTC 时，按[逐列审批流程](evidence/transformations/README.md)配置 `policy.transformations`。每列须单独核对影响和审批记录，目标档案须有 `checked_projection` 实测证据。保留 `allow_lossy: false`，禁止全局放宽。缺少批准或出现计划外损失时，规划或封存返回 3。

## SQL Server → DM8 封存与装载

仅在授权的隔离环境中预演。先核对[目标权限、冻结证据格式和实测范围](evidence/transfer/README.md)，确认源端已经停写、在途事务已排空、结构已冻结。在线装载保持冻结和审计直到独立校验结束。完整包流程须保持冻结到封存成功，并单独处理此后的源端变化。准备专用空 schema 和同名 DM8 账号，使用已验证的本机 `dm+tls` 网关。可通过 `target.ca_file` 指定私有 CA。

在 `limits` 中分别设置单值、整行、批次、事务块、全局内存和临时盘上限。`chunk_target_rows` 和 `chunk_max_bytes` 绑定 v9 及以上计划。已批准的块超限时请重新规划。调整 `workers`、`batch_rows` 或 `batch_bytes` 不会改变恢复边界。现有驱动仅按有限声明整值读取，`varchar(max)`、`nvarchar(max)`、`varbinary(max)` 和其他无界 LOB 在读取前阻断。查看[预算算法、实测内存与超限处置](evidence/resources/README.md)。

默认 `policy.consistency: frozen_writes` 依赖运维停写。若有独立监视器，在 `source.audit_file` 指定审计记录，使用 v2 冻结证据。对固定只读恢复副本使用 `policy.consistency: immutable_source`，必须提供 v2 记录。请核对[证据格式、时间范围和失效处置](evidence/continuity/README.md)。缺少独立审计时，工具无法保证业务在两次检查之间始终停写。

通过 `security.encryption_key_env` 指定的环境变量提供 32 字节随机密钥的标准 Base64 编码，默认为 `MIGRATE_ARTIFACT_KEY`。请在受控环境生成并安全保管，封存、装载与校验需要同一把密钥。下例的 `PLAN_SHA256` 和 `CAPTURE_SHA256` 分别使用审批方独立保存的摘要。

```sh
make build TAGS=dm8
bin/dbark capture --config migration.yaml --plan work/plan/plan.json \
  --expected-plan-hash "$PLAN_SHA256" --freeze-evidence freeze.json --out work/capture.json

# 审阅本次封存证据并保存 capture_hash 后再执行
bin/dbark apply --config migration.yaml --plan work/plan/plan.json \
  --expected-plan-hash "$PLAN_SHA256" --capture work/capture.json \
  --expected-capture-hash "$CAPTURE_SHA256" --freeze-evidence freeze.json \
  --run-dir work/run --yes
```

`apply` 会创建控制表和所需的序列、业务表，按块提交。有显式索引或序列时，分别预检 `CREATE INDEX` 或 `CREATE SEQUENCE` 权限。键范围和单表 spool 路径在装载前创建适用的本地约束与索引。显式选择 `table_generation` 的无键表先装入独占暂存表，逐表全量校验后才改为正式名称。所有表发布后再补齐延期的约束与索引，建立外键、核对自增列和调整序列。目标命名空间必须由本次运行独占。已有对象时停止，`--yes` 仅确认执行。输出目录必须是新路径。成功时 `work/run/run.json` 记录 `DATA_LOADED`，`ready_for_cutover` 仍为 `false`。失败时保留目标与工件供核对，不要清空对象或以新 run 接管。

## 导出完整包与离线导入

使用 v8 至 v10 计划时，`capture --package-out` 将批准的计划、捕获记录、全部表和独立源证明一起封存。需要核验视图结果时，包内还含视图结果的独立计数和多重集摘要。保存命令返回的 `capture_hash`，连同 `plan_hash` 通过独立渠道交给导入端。密钥与包分开保管。目标端仍需同一份已验证的 DM8 能力档案和相同的迁移契约。详见[文件格式、恢复和故障验证](evidence/package/README.md)。

如果封存后丢失终端输出或 `--out` 写入失败，保留原计划和冻结证据，修正输出路径后重试同一条 `capture` 命令。程序会只读校验整个包并返回原审批摘要，无需连接源库。需要新快照时请另选包目录。

```sh
bin/dbark capture --config migration.yaml --plan work/plan/plan.json \
  --expected-plan-hash "$PLAN_SHA256" --freeze-evidence freeze.json --package-out work/package

# 将完整包复制到导入端，保留受限权限
bin/dbark apply --config offline.yaml --package work/package \
  --expected-plan-hash "$PLAN_SHA256" --expected-capture-hash "$CAPTURE_SHA256" \
  --run-dir work/run --yes
# 仅在原目标装载中断时执行
bin/dbark resume --config offline.yaml --package work/package --run-dir work/run
bin/dbark verify --config offline.yaml --package work/package --run-dir work/run --level full
```

离线命令不读取源凭据或连接源库。导入另一台空目标要新建运行目录。`verify` 核对目标当前内容和封存时的独立源证明，无法发现封存后的源端写入。不要将运行目录、密钥、配置或临时目录放进包目录。

## 用 migrate 分阶段审批

在同一台机器上可用 `migrate` 依次完成配置检查、目录检查、规划、封存、装载和独立校验。选择新的私有工作目录，沿用上述配置、目标独占和停写要求。以下三次调用共享同一份工件，示例使用当前目录中的 `migration.yaml` 和 `freeze.json`。

```sh
bin/dbark migrate --work-dir work
# 审阅 inventory.json、plan/plan.json 和 plan/ddl.sql 后，提供获批摘要
bin/dbark migrate --work-dir work --expected-plan-hash "$PLAN_SHA256"
# 审阅封存结果后，提供两份获批摘要并确认写入
bin/dbark migrate --work-dir work --expected-plan-hash "$PLAN_SHA256" \
  --expected-capture-hash "$CAPTURE_SHA256" --yes
```

每次调用向 stdout 写一份 JSON。`stage` 指出停在哪一步。`PLAN_APPROVAL_REQUIRED`、`CAPTURE_APPROVAL_REQUIRED` 和 `CONFIRMATION_REQUIRED` 均返回 3。修改审批范围、策略或目标时请换目录重新规划。使用完整包时，从封存开始都加 `--package-out package`，导入和校验读取已封存的包。

装载和校验工件保存在 `work/run`。已有 run 时命令停止，先查看 `status`。遇到未决提交或 DDL 时用 `resume` 协调，装载完成后用 `verify` 复验。完整包对应的恢复和校验命令都带 `--package package`。

## 终端界面

`dbark tui` 在终端中引导同一套 `migrate` 流程，适合由人逐步审阅和审批。脚本和自动化继续使用 `migrate`。

```sh
bin/dbark tui                                    # 在表单中填写配置和工作目录
bin/dbark tui --work-dir work --config migration.yaml --freeze-evidence freeze.json
```

- 左侧显示当前步骤，右侧依次为摘要、对象裁决、DDL、JSON 结果和日志。用 Tab 或数字键切换，方向键滚动。阻断原因和待填写的审批哈希在对象页。
- 批准计划或封存时须输入对应摘要的前 8 位以上，也可粘贴审批方提供的完整摘要，此时会逐位核对。**批准计划后立即开始封存**，请先完成停写。写入目标前还须输入目标命名空间。审批只在本次会话有效，重新打开后需再次输入。
- 工作目录已有 run 时只提供状态查询、恢复和校验，不会自动恢复或新建 run。此时打开界面和查询状态不需要源库凭据，恢复和校验仍会检查。恢复前须再次确认。使用完整包时加 `--package-out package`，导入、恢复和校验都读取该包。`cleanup` 仍用命令行执行。
- 第一次 Ctrl+C 停止接收新块并等待活动块，第二次立即退出。规则和退出码与命令行相同。退出后在 stderr 留下最近状态和摘要，退出码取自最后一次操作。
- 标准输入和标准输出都须是终端，否则返回 2。该模式不向 stdout 写 JSON。对象名和 DDL 中的控制字符及不可见格式字符显示为 `<U+XXXX>`。

## SQL Server → DM8 装载中断与恢复

`apply` 在建表前写入 `preparation.json`，用 `bootstrap.json` 记录控制表身份，在首次认领前写入 `recovery.json`。`table_generation` 换代时还会写入 `generations.json`，保留初始凭据和历代物理编号。连同审批工件一起保护和备份整个运行目录。`run.json` 是本地进度缓存。使用装载时的配置和原运行目录执行以下命令。

```sh
bin/dbark status --run-dir work/run --format json
bin/dbark resume --run-dir work/run
```

- 终端分别显示本次读取行数 `read_rows`、目标已确认的总行数 `committed_rows` 和独立校验匹配行数 `verified_rows`。读取会计入重试，进度没有估算百分比。
- 第一次 Ctrl+C 停止接收新块，活动块有 3 秒完成，超时发起取消。第二次立即退出。中断返回 130，未决提交仍要查账本。普通故障返回 4 时可在核对后恢复，返回 5 时须先协调。详见[有限重试和中断](evidence/continuity/README.md#重试和中断)。
- 若断线后无法证明停写连续性，保留现场，换新的一致源重新迁移，或改用已完成且校验通过的完整包。禁止删除运行目录中的 `source-interrupted` 后接续旧块。
- `status` 在目标归属确认后可查看 `PREPARING` 和后续进度，不连接源库、不修改缓存。查看 `target` 中的已提交块数和行数、`cache_state`、`cache` 以及 `differences`。进行中的块可能还没有可见回执。
- `current_generations` 和 `retired_generations` 分别列出当前和已废弃的代次。进度不累计旧副本。`table_generation` 的批次回执只说明本代提交情况，不能用来跳过源端行。重跑前先确保旧事务已结束，并为新副本预留空间。
- 若提交响应丢失，进程返回 5，报告 `RECOVERY_REQUIRED` 和 `chunk_outcome=UNKNOWN`。确认旧控制器已停止、源证据仍有效且目标仍独占后运行 `resume`。它核对版本、审批、冻结证据与目标归属，先协调未决块，再用新的 `attempt_id` 继续原 `run_id`。若协调仍未完成，保留现场核查旧事务。
- `resume` 使用与下方 `verify` 相同的工件路径参数和默认值。建表中断时按已记录意图、目标目录和物理编号协调。同名对象归属不明、编号或结构变化时停止。缺失或损坏的进度缓存可重建。进入装载后必须保留正式恢复凭据。旧版缺少建表阶段凭据的运行不能接续建表。详见[目标归属与 DDL 恢复](evidence/ownership/README.md)和[块级恢复](evidence/recovery/README.md)。

## SQL Server → DM8 独立全量校验

在线校验需保持源端冻结和目标端独占，使用装载时的审批工件、冻结记录、密钥及配置。默认从运行目录的上一级读取 `plan/plan.json`、`plan/ddl.sql` 和 `capture.json`。自定义布局可用 `--plan`、`--capture` 指定文件。配置和冻结记录分别默认为当前目录下的 `migration.yaml` 和 `freeze.json`。

```sh
bin/dbark verify --run-dir work/run --level full
```

- 该命令核对目标归属和目录，在两端各执行独立精确计数和全表扫描。按计划的 `verification.bucket_bits` 对规范行摘要分桶、外部排序并保留重复次数。所需时间和临时空间应纳入停写窗口。
- `security.spool_dir` 相对配置文件所在目录解析。请指定本次运行专用的本地路径，禁止符号链接。临时文件加密存放，受 `limits.temp_disk_budget_bytes` 控制，超限时退出 3，不能降低校验等级。
- 结果保存在 `work/run/verify.json`。差异返回 6。内容不一致时会重读双方，按稳定整数主键定位缺行、多行和变更列，或按完整规范行比较重复次数。查看各表的 `difference_buckets[].rows`，同一运行内可用 `key_fingerprint` 关联跨桶变化。`diagnosis_truncated` 表示诊断详情达到上限。工具不修复业务数据。
- 默认只输出运行专属 HMAC 指纹、差异类别、列号和次数。原始摘要与桶编号加密保存在同目录的 `verify-details.enc`。确有权限查看差异值时，在本次 `verify` 命令中显式加上 `--diagnostic-values`，仅加密详情会包含差异行的规范值。普通复验会替换之前的详情。请先安全归档需要保留的历史报告。
- `scope_complete=true` 仅表示本次批准范围通过全量校验。请对照 `scope` 中的整库预期、实际可见对象、未选 schema 和批准范围，逐项检查 `exclusions` 的原因与审批记录，并核实 `environment_unverified` 中的启动条件。
- 复核 `constraint_status`、各表 `target_structure.members` 中的期望和实际指纹，以及 `structure_changes` 中的未来行为变化。通过且存在结构变更审批或逐列转换时，`conclusion` 为 `passed_with_approved_changes`。逐列转换的影响行数和审批哈希见 `loss_report`，stdout 的 `approved_loss_count` 只统计转换列。
- 含视图时核对 `views.objects` 的 `requested`、`grade` 和 `problem`。`compiled` 表示目标视图定义及依赖通过检查。`result_validated` 另核对了冻结范围内的完整结果和重复次数。只要求编译的计划会留下应用侧结果验收待办。
- 全部通过才将目标作业和本地运行清单置为 `READY_FOR_CUTOVER`。这代表本次批准范围已通过工具校验。程序不切换应用，权限、业务函数和触发器替代方案、应用 SQL 与事务行为仍需人工确认。详见[校验算法、实测结果与适用边界](evidence/verification/README.md)。

### 抽样预演

默认计划使用 `verification.level: full`。只做预演时，在生成计划前把该项设为 `sampled`，按该计划完成封存和装载，再运行 `bin/dbark verify --run-dir work/run --level sampled`。省略 `--level` 时遵循审批计划。显式参数与计划不符会被拒绝。

抽样仍需全表读取、独立计数和完整源证明，仅对选中的内容桶做两端比较。样本外的等行数改动可能漏检。预演通过时命令返回 0，报告的 `level` 和 `conclusion` 为 `sampled`，作业状态为 `SAMPLED`，`scope_complete` 和 `ready_for_cutover` 均为 `false`。正式迁移须另行审批全量计划并使用新的空目标命名空间。

## 清理与业务写入交接

在目标仍独占、装载已完成且没有未决步骤时，用 `cleanup` 预览已废弃的无键表副本。存在废弃代次时需要读取 `SYS.DBA_DEPENDENCIES`，用于识别其他 schema 中的依赖。清理全程不连接源库。完整包加 `--package package`。

```sh
bin/dbark cleanup --run-dir work/run --dry-run
# 核对 run_id、物理编号、代次、行数和文件后，使用预览的 cleanup_hash
bin/dbark cleanup --run-dir work/run --expected-cleanup-hash "$CLEANUP_SHA256" --yes
```

省略 `--dry-run` 仍只预览。执行时在锁内重新核对清单，只删除已确认废弃的数据，保留空表、控制表与回执。要同时删除已通过校验的加密详情，请先按保留策略归档，两条命令都加 `--include-verify-details`。公开报告、恢复工件、源证明、spool、完整包及其他文件均保留。

**先结束迁移窗口，再授予业务写权限。** 完成清理和切换审批、确认控制器已退出后，由 DBA 按[交接步骤](evidence/cleanup/README.md)将目标作业置为 `WRITES_OPEN`。此后禁止用旧 run 恢复、清理或重设序列。`status` 仍可查询。工具不会切换应用，也无法从当前内容还原所有已撤销的授权和历史写入。

## 源端能力探测

先用 `make build` 构建两个命令。把源连接 URL 放入环境变量或受限文件。探测命令仅接受引用，凭据文件的要求与下文配置相同。示例使用两个独立的新输出目录。

```sh
bin/adapter-probe --source sqlserver --dsn-env MSSQL_PROBE_DSN --ca-file root.pem --out ./sqlserver-report
bin/adapter-probe --source postgresql --dsn-file credentials/postgres --out ./postgres-report
```

- SQL Server 使用 `sqlserver` URL，用户名和密码放在 URL 用户信息部分，数据库用 `database` 查询参数指定。PostgreSQL 使用 `postgresql` 或 `postgres` URL，数据库用路径指定。两者均限单主机与密码认证，特殊字符应按 URL 编码。只允许 SQL Server 的 `encrypt=true`、`TrustServerCertificate=false` 和 PostgreSQL 的 `sslmode=verify-full` 作为可选连接参数。
- 客户端强制 TLS 1.2 或更高版本并验证证书链和名称。省略 `--ca-file` 使用系统信任根，指定时仅使用该 PEM 文件中的根证书。
- 使用专用账号，无需业务表读取权限。SQL Server 2022 的测试账号具有 `VIEW SERVER PERFORMANCE STATE` 以观察测试会话。PostgreSQL 两条连接使用同一登录角色。请先让 DBA 评估监控权限。无法观察服务端结束时探测会阻断。
- 探测只读取自身连接的会话、配置和固定合成值。它会触发一次合成除零错误，并分别取消两条 15 秒等待语句，数据库日志中可能出现这些测试事件。默认每个大值 8 MiB，两列合计 16 MiB。`--value-bytes` 接受 1 至 16777216，表示要实际读回的字节数。
- `--out DIR` 要求父目录存在且 DIR 尚未创建。输出包括能力档案 `profile.json` 和观察记录 `evidence.json`。退出码 0 只说明本次源端契约通过。3 表示阻断，已产出的报告保留失败和未验证项。使用前请查阅[实测范围、档案格式和复现方法](evidence/source/README.md)。

## DM8 目标端能力探测

**仅对一次性测试库运行。** 探测会建表、提交合成数据、制造唯一键冲突和死锁、切断连接，并尝试删除本轮创建的表。请先阅读[环境要求、权限和恢复边界](evidence/dm8/README.md)。默认构建不包含 DM8 驱动。再分发许可仍为 `unverified`，请只在获授权的环境内构建和使用。

```sh
make build TAGS=dm8
bin/adapter-probe --target dm8 --disposable-loopback --dsn-env DM8_PROBE_DSN --out ./dm8-direct
bin/adapter-probe --target dm8 --disposable-loopback --dsn-file credentials/dm8-gateway --ca-file root.pem --out ./dm8-gateway
```

- 两种连接都要求 `127.0.0.1`、显式端口和专用空 schema。用户名为 `DBARK_PROBE`，也可在其后加下划线和 1 至 16 个大写字母或数字。用户名和密码放在 URL 用户信息中，特殊字符按 URL 编码。禁止路径、查询参数和片段。
- 第一条命令使用 `dm` URL 直连隔离实例。该版本驱动的原生 TLS 路径无法证明服务端身份，即使事务实验通过，仍会输出档案并以 3 退出。
- 第二条命令使用 `dm+tls` URL，指向 DBA 已部署的本机 TLS 网关。程序先验证证书链和地址，再经网关连接 DM8。可指定 PEM 信任根，省略时使用系统根。失败时不会转为明文。证书校验范围只到网关，后端连接需单独管理。
- 退出码 0 只表示当前测试组合通过探测。两种档案都会保留未实测项，`ready_for_cutover` 始终为 `false`。`--out`、`--value-bytes` 和凭据引用沿用源端探测规则。

## KingbaseES 和 OceanBase MySQL 目标端能力探测

**仅在全新的一次性测试库中运行。** 两个探测器会执行 DDL、提交合成值、制造死锁并切断提交连接。请先按[准备步骤和权限清单](evidence/targets/README.md)配置测试环境。两个驱动均按构建标签引入，可单独构建。金仓需要在构建机上准备 Python 3.10+ 和获授权的原始 Gokb 源码 ZIP。运行生成的命令不需要 Python 或数据库客户端。

```sh
export GOKB_ZIP=/path/to/KingbaseES_V009R004C019B0004_GOLANG.zip
make build TAGS=kingbasees
bin/adapter-probe --target kingbasees --disposable-loopback --dsn-env KES_PROBE_DSN --ca-file kes-ca.pem --out ./kes-report

make build TAGS=oceanbase
bin/adapter-probe --target oceanbase_mysql --disposable-loopback --dsn-env OB_PROBE_DSN --ca-file ob-ca.pem --out ./ob-report
```

- 金仓使用 `kingbase://dbark_probe:密码@127.0.0.1:端口/dbark_probe`。测试角色须拥有同名空 schema。本次只验证 `pg` 模式与 `ora_input_emptystr_isnull=off`。金仓驱动再分发许可保留为 `unverified`。
- OceanBase 使用 `oceanbase://dbark_probe%40租户名:密码@127.0.0.1:端口/dbark_probe`。登录名中的 `%40` 表示 `@`。直连可写 MySQL 用户租户，验证强一致读。默认关闭 `LOAD DATA` 和外部加载器。
- 两者都需要原生 TLS、匹配回环 IP 的证书和显式端口。密码按 URL 编码，不接受额外参数。凭据只经引用传入。退出码 0 仅说明对应环境的探测通过，3 表示阻断。请检查各自的 `profile.json` 和 `evidence.json`，未实测的能力不能用于放行迁移。

## 可编程能力与沙箱探测

目标探测可以同时检查存储过程、函数和触发器能力，导出内置函数清单，并验证沙箱账号是否隔离。请先由 DBA 在同一个一次性实例上按[准备步骤](evidence/programmability/README.md#dba-准备)创建沙箱账号和业务账号，再增加两个凭据引用。以 OceanBase 为例：

```sh
bin/adapter-probe --target oceanbase_mysql --disposable-loopback --dsn-env OB_PROBE_DSN \
  --sandbox-dsn-env OB_SANDBOX_DSN --business-dsn-env OB_BUSINESS_DSN --ca-file ob-ca.pem --out ./ob-report
```

- 两个引用必须同时提供，也可以用 `--sandbox-dsn-file` 和 `--business-dsn-file`。地址须与迁移账号相同。DM8 用户名为 `DBARK_SANDBOX` 和 `DBARK_BUSINESS`。金仓用户名为 `dbark_sandbox` 和 `dbark_business`，数据库仍是 `dbark_probe`。OceanBase 的用户名和数据库同名，用户名后加 `%40租户名`。
- 结果中的 `programmability` 为 `verified` 或 `restricted`。提供了两个引用而结果为 `restricted` 时，即使表迁移契约通过，也以 3 退出，状态为 `target_programs_restricted`。原因见 `profile.json` 的 `programs.restrictions`。
- 不提供这两个引用时，原有检查和退出码不变，档案标记为 `restricted`，只能用于表迁移，不能用于后续的程序编译和测试。已有的旧档案同样如此，无须重新生成即可继续迁移。
- 函数清单保存在同目录的 `functions.json`，请与 `profile.json` 和 `evidence.json` 一起保留。[能力矩阵、判断方法和兼容规则](evidence/programmability/README.md)

## 程序迁移工作流

`dbark prog` 盘点 SQL Server 的存储过程、函数和触发器，判断哪些可以交给编码代理，并检查代理写出的目标 SQL。标量函数、[存储过程](docs/prog-procedures.md)和[受限 DML 触发器](docs/prog-triggers.md)可在 DM8 沙箱编译，默认与操作员提供的源端测试库逐用例对比结果。没有测试库时，操作员可对符合条件的纯函数[逐个批准生产源只读测试](docs/prog-readonly.md)，要求源数据库已经只读。多个代理可以用 `prog next` 分头领取对象，中断后用 `prog status` 接着做。表或视图调用已批准的函数时，可用 [`prog bundle --prereq` 生成前置依赖包](docs/prog-prereq.md)，将包绑定到数据计划并在建表前部署。其他程序经操作员逐项审阅、批准和打包后，可在数据运行通过全量校验且仍未向应用开放时部署。触发器须以双端实测的多行 DML 验证，排在函数和过程之后。过程和触发器只在隔离的双端测试环境中执行。部署会登记到同一运行的 DDL 账本，完成后再次全量校验。明确批准为 `compiled_only` 的程序在切换清单中单列“未经差分测试”。见[程序工作流](docs/prog.md)和[审批、部署与中断恢复](docs/prog-deploy.md)。

[五个 Agent Skills 和离线操作说明](docs/prog-skills.md)随候选包交付。可以用本地模型，也可以由人按同一流程编写和验证。SQL Server → DM8 的[知识卡](skills/dbark-prog-translate/references/tsql-to-dm8.md)逐条区分文档与实测依据。代理表现另看[独立基准](benchmarks/programmability/README.md)。

## 视图转换与验收

`policy.views` 使用 `view_subset_v1`。SQL Server → DM8 对单层普通视图按目录绑定名称、展开星号并检查运算类型，按依赖顺序渲染。需选用含 `view_subset_v1` 实测证据的 DM8 档案，并为装载账号授予 `CREATE VIEW`。装载首行前先在目标编译查询，基础表就绪后再建视图。默认 `verification.views` 为 `result_validated`。只验编译须在审批前显式设置为 `compiled`。

计划被阻断时查看 `objects[].view_plan.failure` 和处置建议。允许改写的视图可在 `policy.view_overrides` 中引用经审核的单条 SELECT 及文件摘要。UDF、跨库、动态依赖和索引视图仍须处置。见[支持范围、覆盖示例、发布中断及验收分级](evidence/views/README.md)。

[纯 Go 解析器](internal/sqlsyntax)按源方言解析视图、DEFAULT、CHECK 和生成表达式。

使用 `CGO_ENABLED=0 go test -count=1 -v ./internal/sqlsyntax` 复核语料，无需数据库。详见[语法裁决](docs/adr/0001-view-subset-v1.md)、[逐条样本](internal/sqlsyntax/testdata/corpus.json)和[候选库及实库对照](evidence/parser/README.md)。

[结构骨架](internal/outline)从 T-SQL 和 PL/pgSQL 的过程、函数及触发器中提取分支、语句、表访问、调用和动态执行点，供后续程序对象评估使用。目前没有命令行入口。分支 id 规则及边界见 [ADR 0002](docs/adr/0002-prog-outline.md)，候选库对照见[实测记录](evidence/outline/README.md)。实库复核使用 `make integration-outline`。

## 配置

复制 [样例](examples/migration.yaml) 到本地 `migration.yaml`。使用一个 YAML 文档，必填 `format_version: 1`、源和目标类型、各自的凭据引用、目标命名空间。例如

```yaml
format_version: 1
source:
  kind: sqlserver
  dsn_env: MIGRATE_SOURCE_DSN
target:
  kind: dm8
  namespace: MIGRATION_TARGET
  dsn_file: credentials/target
```

- `source.kind` 接受 `sqlserver`、`postgresql`，`target.kind` 接受 `dm8`、`kingbasees`、`oceanbase_mysql`。可解析类型不代表已验证支持。
- 每端只能选 `dsn_env` 或 `dsn_file`。前者是环境变量名，连接时才解析值。后者是绝对路径或相对配置文件的路径，指向不超过 64 KiB 的单行普通文件。禁止符号链接。Unix 下要求文件归当前用户所有且权限为 0400 或 0600。Windows 下要求归当前用户所有，访问授权仅限所有者、SYSTEM 和本机管理员组。请勿将连接串放进命令行、YAML 或版本库。
- `check-config` 检查格式和凭据文件，拒绝未知字段、重复字段、多文档、浮点数、空值和别名。它不会连接数据库、验证环境变量的实际内容或认证目标能力。
- 省略 `policy`、`verification`、`limits`、`security` 时按样例取默认值。已有对象和不支持项触发失败，默认禁止有损变更及自动接管，启用 full 校验、TLS 证书验证和敏感工件加密，关闭行值日志。资源值是起始配置，实际容量需实测。
- 当前版本要求 `policy.allow_lossy` 为 `false` 或省略。启用全局有损策略会返回退出码 2。降级需要针对具体对象、列和规则逐项审批。

## 退出码

| 码 | 含义 |
| --- | --- |
| 0 | 当前命令达成其阶段目标 |
| 2 | 用法或配置错误 |
| 3 | 预检或能力阻断 |
| 4 | 操作失败，可按已记录状态恢复 |
| 5 | 提交或 DDL 状态不明，必须协调 |
| 6 | 校验失败 |
| 7 | 工件、身份或安全检查失败 |
| 130 | 操作被中断 |

## 开发与测试

在有相应测试环境和授权的 Linux amd64 构建机上，`make baseline` 比较两种参数写入，`make qualify EDITION=base` 用待打包程序实测连接、取消和两条线路的完整验收。`make release` 对照仓库内已审阅的证据生成本地基础包。扩展包、工具链与操作步骤见[复现说明](docs/release.md#复现候选包)。

```sh
make test         # 含 CLI、配置、SQL 语料和各包单元测试，无需容器
make integration  # 同时运行真实源库与目录定义回读测试
make cross        # Linux、Windows、macOS 各 amd64 和 arm64
make test TAGS=dm8     # 包含 DM8 驱动和档案门禁测试
make integration-dm8   # 单独运行真实 DM8 测试，要求已有获授权的本地镜像
make acceptance ROUTE=sqlserver-dm8  # 一次性隔离库，运行 PRD 第 14 章验收，成功后向 stdout 输出 JSON
make acceptance ROUTE=postgresql-kingbasees  # Linux，需 GOKB_ZIP 和 DBARK_TEST_KINGBASE_SERVER
make integration-transfer    # SQL Server → DM8 封存、装载、回滚与原生回读
make integration-recovery    # 同一线路的进程中断、断网、提交歧义与缓存重建
make integration-resources   # 单值、单行、整块和并发预算，Linux 实测慢目标下的内存峰值
make integration-evidence    # 固定副本、停写审计、源端断线、重试及两阶段中断
make integration-verify      # 同一线路的全量校验、差异检测和预算门禁
make integration-cleanup     # 组合命令、清理中断、跨 schema 引用和业务写入保护
make integration-types       # 核心类型边界、精度与原生值回读
make integration-transform   # 逐列批准、停写期漂移、损失报告和目标篡改
make integration-scope       # 目录权限、同名表、长名称、依赖和审批范围
make integration-views       # 视图绑定、人工覆盖、预检、发布恢复和结果分级
make integration-prog        # 程序盘点、分诊、静态检查、沙箱编译与清理
make integration-prog-queue  # 两个代理共用一个沙箱时的领取、等待与崩溃恢复
make integration-prog-privacy # 程序密钥扫描、敏感工作区加密样本与越界语料沙箱拒绝
make integration-prog-test   # 标量函数差分测试、错误译文语料和测试门禁
make integration-prog-readonly # 只读事务、逐对象授权、执行侧审阅和回放
make integration-prog-deploy # 真实审批复跑、逐步强杀、回包丢失、部署及全量复核
make integration-prog-procedures  # 过程差分、变异拒绝、逐项确认、部署恢复和无孪生库审批
make integration-prog-triggers    # 表和视图触发器、多行与嵌套写入、部署中断和复核
make integration-prog-prereq      # 前置包、建表前中断及离线恢复、约束和视图全量复核
make integration-structure   # 整数键、约束、生成列、外键恢复与结构篡改
make integration-generators  # 自增值、序列预留、续接中断和首次插入
make integration-ownership   # 控制器失锁、所有权和 DDL 中断恢复
make integration-keyless    # 无键表整表重跑、改名协调与重复行核验
make integration-package    # 单表 spool、完整包恢复、离线导入与敏感工件保护
make cross TAGS=dm8    # 六个平台的 DM8 探测构建与导入检查
make integration-kingbasees  # 还需 GOKB_ZIP 和 DBARK_TEST_KINGBASE_SERVER
make acceptance ROUTE=sqlserver-oceanbase_mysql
make acceptance ROUTE=postgresql-oceanbase_mysql
make integration-oceanbase   # 要求已有锁定版本的 OceanBase CE 镜像
```

集成测试需要可用的本机 Docker Engine 和能运行 SQL Server 的 Linux amd64 环境。仅在接受 SQL Server Developer 开发测试许可的环境中运行。默认镜像为 `mcr.microsoft.com/mssql/server:2022-CU27-ubuntu-22.04` 和 `postgres:17.6`。可用 `DBARK_TEST_MSSQL_IMAGE`、`DBARK_TEST_POSTGRES_IMAGE` 指定受控镜像，镜像须自带相应的 sqlcmd 18 和 psql。

测试为每个实例生成随机凭据，仅向回环地址发布临时端口，使用容器内的原生 SQL 客户端独立查询，结束时删除本次创建的容器与匿名卷。sqlcmd 的 `-C` 仅用于测试容器内部的本地连接。交叉构建只验证编译能力，客户端实测范围单独记录。

## 依赖

依赖由 `go.mod` 和 `go.sum` 锁定。YAML 解码使用 `go.yaml.in/yaml/v3` v3.0.6（MIT 和 Apache-2.0），Windows ACL 检查使用 `golang.org/x/sys` v0.50.0，名称归一化和大小写折叠使用 `golang.org/x/text` v0.41.0，后两者均采用 BSD-3-Clause。SQL Server 视图查询使用 `github.com/golang-sql/sqlexp` v0.1.0（BSD-3-Clause）识别结构化消息。[源端驱动及归档哈希](evidence/source/README.md)单独记录。测试镜像独立获取，不随 CLI 分发。
