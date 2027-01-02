# 建表前部署已批准的函数

SQL Server 的列 DEFAULT、CHECK、生成列或视图调用标量函数时，先用受阻的数据计划审阅函数，再把已批准的前置依赖包交给 `plan`。最终由该数据运行的 `apply` 部署函数。对应 [#43](https://github.com/whynpc9/dbark/issues/43) 和 [#32](https://github.com/whynpc9/dbark/issues/32)。实库结果和边界见[前置函数证据](../evidence/programmability/dm8/prereq.md)。

## 先看阻断原因

1. 使用带[程序能力证据](../evidence/programmability/README.md)的 DM8 档案，保留同目录的 `evidence.json` 和 `functions.json`。使用 `verification.level: full`，需要核对视图结果时选择 `verification.views: result_validated`。准备[测试库和隔离沙箱](prog.md)，不要向编写译文的代理提供审批密钥、迁移密钥或最终目标账号。
2. 用 `dbark inspect --config migration.yaml --out work/inventory.json` 重新盘点。按[范围流程](../evidence/scope/README.md)生成草案，对不作为数据对象迁移的程序逐项申请排除，填写理由、审批引用和审核后的摘要。程序仍保留原 `stable_id` 和目标名。不要用 `prog exclude` 排除待部署的函数。
3. 在草案的 `objects[].bindings` 中核对调用方、依赖的对象编号、列序号和目标名。`missing_prerequisite` 表示已匹配调用，但尚无满足该调用位置要求的已批准函数。`unmatched_function`、`unresolved`、`outside_scope` 等仍需单独处理。持久化生成列改为虚拟列、重新验证约束以及其他[结构变化](../evidence/structure/README.md)仍需各自的批准。先完成这些审批，每次重新规划都用新输出目录。

```sh
dbark plan --config migration.yaml --inventory work/inventory.json --out work/base
```

预期此时退出 3，保留受阻草案。复核并单独记录其 `plan_hash` 为 `BASE_SHA256`。即使数据计划仍有相关调用受阻，也可以用它起草函数。此摘要不能授权装载。

## 分别批准函数和最终数据计划

```sh
dbark prog inspect --config migration.yaml
dbark prog triage
dbark prog workspace init dbo.fn_net --config migration.yaml \
  --plan work/base/plan.json --expected-plan-hash "$BASE_SHA256"
dbark prog sandbox init --config migration.yaml
dbark prog twin init --config migration.yaml
```

上例假设只有 `dbo.fn_net` 需要提前部署。请替换成实际的函数，并列出其余所需函数和它们调用的用户函数。没有对象参数时，`workspace init` 会初始化所有可选对象。其他程序如果读写尚未获批的表，会单独报 `table_not_approved`。

写入 `target.sql` 时，依据[达梦建表使用说明第 11 条](https://eco.dameng.com/document/dm/zh-cn/pm/definition-statement.html)和[存储函数语法与例 2](https://eco.dameng.com/document/dm/zh-cn/pm/dm8_sql-definition-deletion.html)选择声明。DEFAULT 需要在函数名之后、参数列表之前写 `FOR CALCULATE`。生成列需要在返回类型后写 `DETERMINISTIC`，且源端目录要能证明函数确定性。如果两处同时调用同一函数，就要同时满足这两个条件。只允许普通 `CREATE FUNCTION`。部署时仅插入运行归属注释，不会补写修饰符。

按[程序工作流](prog.md)依次完成译文、用例、静态检查、沙箱编译回读和双侧差分测试。上例使用孪生库。没有孪生库时，只有符合[生产源只读测试](prog-readonly.md)条件的函数可以省略 `prog twin init`。此时操作员必须先逐个取得只读授权，测试和批准回放时都明确选择 `--production-readonly`。打包和规划只核验证据，不再调用源函数。

所有可达的用户函数都要单独[审阅并批准](prog-deploy.md#批准一个对象)。批准绑定程序运行、**不含前置包的草案**、定义、目标代码、上下文、测试和能力档案。改动映射、排除、结构审批、源清单或档案后，需要重新取得草案摘要并重建相关工作区和批准。

工作区的审阅、签名和逐项决定沿用[程序发布规则](prog-procedures.md)。`units[].release_conditions` 中的 `verification_mode` 必须是 `tested`。人工测试策略或孪生库实测差异须逐项批准，其决定摘要和实际适用的差异编号一同进入包摘要。只读路径不接受这些例外。缺少对应的实测用例、确认过期、仅有单侧诊断或签署了 `compiled_only` 都不能解除 F09。

由操作员提供 `security.encryption_key_env` 指定的迁移密钥。签名批准还要从独立渠道取得审批人公钥指纹。两次命令都要逐个传入可信指纹。全部使用终端批准时，两次均省略 `--trusted-signer`。

```sh
dbark prog bundle --prereq --config migration.yaml \
  --trusted-signer "$REVIEWER_PUB_SHA256" --json
```

核对 `prog/prog-plan.json` 中的 `phase=before_control_tables`、`base_plan_hash`、`prog_run_id`、目标身份和按依赖排序的 `dag`。独立保存 `prereq_hash` 为 `PREREQ_SHA256`。该文件不含函数正文。普通 `prog bundle` 也使用此文件名，两个阶段的包不能混用。

```sh
dbark plan --config migration.yaml --inventory work/inventory.json --out work/plan \
  --prereq prog/prog-plan.json --expected-prereq-hash "$PREREQ_SHA256" \
  --trusted-signer "$REVIEWER_PUB_SHA256"
```

`plan` 在原程序目录的独占锁下检查工作区、重验各项批准、重算草案和包内容。只交一份复制出来的 JSON 不够。目录或文件受损、摘要不符、信任来源不符、旧批准、缺少依赖或替换目标均不能得到可执行计划。

审核 `work/plan/plan.json` 的 `prerequisites`、逐项 `bindings` 和 `ddl.sql`，只对 `executable=true` 的最终 `plan_hash` 授权。包内容和认证标记都参与计划哈希。译文按获批字节摘要核对后加密保存在 `encrypted_prerequisites`，随机密文使用最终计划摘要作认证关联数据。重复规划可得到相同计划摘要和不同密文。普通输出和 `ddl.sql` 不含函数正文。

发布后的数据计划是独立快照。修改程序目录不能修改已经封存的执行内容。换译文、审批人或批准记录时，先停止使用旧计划，重新批准、打包、规划和封存。不要把新包放进已开始的运行。历史授权是否撤销由现场审批方管理，离线导入不查询在线撤销记录。

## 装载、恢复和复核

照常执行[封存与装载](../README.md#sql-server--dm8-封存与装载)，把最终数据计划和封存的摘要分别传给 `--expected-plan-hash`、`--expected-capture-hash`。也可[导出完整包与离线导入](../README.md#导出完整包与离线导入)。在线或离线都要保留相同的迁移密钥和能力档案。`apply`、`resume` 和 `verify` 无须程序目录、沙箱或测试库。目标必须是已登记实例的空专用命名空间，迁移账号还需要 `CREATE PROCEDURE` 权限。保持目标独占，不要开放应用连接和对象授权。

- `apply` 先核对目标身份、权限及命名空间锁。控制表存在之前，运行目录的 `bootstrap.json` 记录每项函数的 `PENDING → INTENT → EXPECTED`。只有已写入意图、目录中仍不存在的函数才可创建。前置阶段只发普通 `CREATE FUNCTION`，绝不覆盖或删除同名对象。
- 每步回读运行标记、原文摘要、有效状态、物理编号、签名和依赖。只有全部确认后才建控制表。按同一数据 `run_id` 把已确认的函数步骤和后续数据 DDL 意图在同一事务写入 `DDL_STEPS`。函数的 `step_id` 为源对象 `stable_id`。
- 进程中断或回包丢失时，保留整个运行目录。确认原控制器退出后执行 `dbark resume --run-dir work/run`。离线时另给 `--package work/package`。只在本次运行的意图和标记均相符时补登旧实体。遇到同名外来对象、身份或内容变化须停下核查。不要改用新运行接管或手动编辑账本。
- 执行 `dbark verify --run-dir work/run --level full`，离线时仍给同一个包。核对 `verify.json` 中的 `prerequisites.prog_plan_hash` 和 `prerequisites.objects`。它们单列前置函数、测试方式、差异目录版本及已批准差异，`compiled_only` 列表必须为空。数据范围报告仍保留已批准的排除，`programmability` 继续用于[全量校验后部署](prog-deploy.md)的对象。`migrated_verified` 表示已通过批准的用例和声明覆盖要求，并通过本次目录和数据复核。

## 同一计划中还有延期触发器

若表或视图还带有触发器，先按[数据阶段的排除规则](prog-deploy.md)逐项审批。在草案和附包计划中核对相同的 `deferred_triggers` v1。规划和复建都会从清单与排除批准重新推导宿主、定义和批准摘要。更改任何一项都需要重新规划。抽样演练可以记录延期，不能生成前置函数包或授权程序发布。

延期只允许数据阶段暂不安装对应触发器。若要在装载后发布程序，用最终数据计划和摘要重新初始化所需对象的工作区，按[全量校验后部署](prog-deploy.md)重新测试、审阅和批准。前置包中的函数已经归属数据运行，后续程序包不能覆盖它们。复核时分别查看 `prerequisites` 和 `programmability`。

## 支持边界

| 场景 | 本版裁决 |
| --- | --- |
| 选择函数 | 仅 SQL Server → DM8。解析出二段限定名，且系统目录按调用方和列准确绑定同一函数。纳入所需函数及其已批准、闭合、无环的函数依赖。同层按 `stable_id` 排序。无关的批准不进入包 |
| 整数子集 | 输入及返回值为精确映射的 `INT`，参数个数与调用相符。建表前不能读取表。后续沙箱作业也不能把含迁移命名空间函数调用的表定义复制到沙箱。拒绝依赖时钟、未获批准、未完成双侧测试的函数和名称冲突 |
| CHECK、生成列 | 保留原整数表达式和约束验证要求。生成列还要求源表达式确定且精确，目标函数声明 `DETERMINISTIC`。物化为普通列的申请不能用来授权部署函数 |
| 视图 | 仅在已支持的视图子集中扩展已绑定的标量调用。目录存在歧义时需要源端独立重解析确认。人工覆盖不能替代此次调用的绑定 |
| DEFAULT | 只接受调用已批准计算函数的整数表达式，不能引用列。普通确定性函数仍保留 `dm8_default_requires_for_calculate` 和具体的缺失依赖。计算函数不得访问表、使用游标、事务或动态 SQL。依赖中的用户函数也必须是计算函数，沙箱回读的直接调用集合必须与源端和批准集合一致 |
| 其他依赖 | 范围外、跨库、无法解析、调用位置不匹配、非标量函数或未证明的语义继续阻断。包不能覆盖其他类型、结构、权限、独占或数据验证门禁 |

## 格式兼容

`dbark version --verbose` 单列 `prog_prereq=1`、`prereq_inventory=8`、`prereq_plan=15` 和 `prereq_verify=10`。

- SQL Server → DM8 只有保留了调用的清单才使用 v8 和计划 v15。视图调用语法为 `view_subset_v1_prereq_v1`。不提供包时所需调用仍受阻。无此类调用的清单和计划继续使用 v5、v10，其他线路保持原格式。旧运行重放原语法，不就地改写已批准工件。
- 不带包的 v15 草案在程序工作区采用 `prog_lint_dm8_prereq_v1`，纳入上下文与检查输入。修饰符连同原文经静态检查、沙箱编译、目录回读、测试和审批，`for_calculate` 与 `deterministic` 分别进入包摘要。其他工作区仍采用 `prog_lint_dm8_v5`。
- 沿用工作区 v6、上下文 v5、编译与沙箱登记 v3、审阅和批准 v4、双侧测试报告 v4、测试规则 `prog_difftest_v5`、处置 v2、差异目录 v3、逐项决定 v1。单独的只读授权为 v1，规则为 `prog_readonly_v3`。旧版或失效的证据不能拼入前置包，须从相应门禁重新执行。
- 仅带包的运行有 `bootstrap.json` 的可选 `prerequisites` 子记录 v1 和全量校验报告 v10。普通报告仍写 v9。普通程序计划、部署证明与报告 v3，以及封存 v6、封存包 v1、数据运行 v1 和恢复绑定 v3 的协议保持不变。旧工具不能处理含新清单、计划、启动记录或报告的运行。重新规划时从新盘点开始。
