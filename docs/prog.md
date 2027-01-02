# 程序迁移工作流 `dbark prog`

对应 [#35](https://github.com/whynpc9/dbark/issues/35)、[#36](https://github.com/whynpc9/dbark/issues/36)、[#37](https://github.com/whynpc9/dbark/issues/37)、[#38](https://github.com/whynpc9/dbark/issues/38)、[#39](https://github.com/whynpc9/dbark/issues/39)、[#40](https://github.com/whynpc9/dbark/issues/40)、[#41](https://github.com/whynpc9/dbark/issues/41) 和 [#42](https://github.com/whynpc9/dbark/issues/42)，总体设计见 [#32](https://github.com/whynpc9/dbark/issues/32)。`dbark prog` 不翻译 SQL。它盘点源端程序、给编码代理准备资料，再检查代理写出的目标 SQL 能否在隔离沙箱里编译成预期的对象，以及它的结果是否与源端相同。

当前支持 **SQL Server 标量函数、部分存储过程和 DML 触发器 → DM8**。编译、测试、逐项确认和发布批准各有独立证据。参见[过程差分测试](prog-procedures.md)、[触发器多行测试](prog-triggers.md)和[审阅、批准与部署](prog-deploy.md)。

| 环节 | 当前范围 |
| --- | --- |
| `inspect`、`triage` | SQL Server 的存储过程、标量函数、两种表值函数、DML 和 DDL 触发器、同义词、CLR、扩展过程、SQL Agent 作业。后四类只登记 |
| `workspace init`、`context` | 源定义可读且未被阻断的对象 |
| `lint`、`compile`、`test` | DM8 标量函数、存储过程、表 AFTER 和视图 INSTEAD OF 触发器。其他类型退出 3，原因为 `object_kind_not_supported` |
| `review`、`approve`、`bundle`、`deploy`、`report` | 部署已获批准的函数、过程和触发器，清单覆盖全部盘点对象 |

## 操作步骤

前提：已有可读取的 [SQL Server → DM8 迁移计划](sqlserver-dm8-pilot.md)，并使用[含程序能力的 DM8 档案](../evidence/programmability/README.md)。计划中的程序对象本来就不可执行，所以起草时可以使用整体受阻的计划。全量校验后打包和部署需要可执行的全量计划。[建表前部署](prog-prereq.md)使用尚缺前置函数的受阻草案。两条路径都要求另行部署的程序在数据计划中逐项批准排除。触发器另需[绑定延期和宿主](prog-triggers.md#先分开两次批准)。程序引用的每张表必须在计划中为可自动迁移，名称和列类型都取自这份计划。

```yaml
programs:
  sandbox: {dsn_env: DBARK_SANDBOX_DSN, namespace: DBARK_SANDBOX}
  witness: {dsn_env: DBARK_WITNESS_DSN, namespace: DBARK_BUSINESS, table: DBARK_WITNESS}
  twin: {dsn_env: DBARK_TWIN_DSN, ca_file: certs/twin-ca.pem}
```

- `sandbox` 是专用的空账号，只用于编译和测试。除 `CREATE SESSION` 和建表、视图、过程、触发器的权限外不授予任何权限。
- `witness` 是受保护业务数据的代表：一个业务账号和它的一张表。沙箱账号必须访问不到它。
- `twin` 是默认的[源端测试库](#源端测试库)，用于双侧测试、源端诊断和批准复测。仅在操作员逐个批准符合条件的纯函数后，才可显式选择[生产源只读测试](prog-readonly.md)。
- 三个命名空间必须互不相同。每个凭据用 `dsn_env` 或 `dsn_file` 二选一，DM8 只接受经验证的 `dm+tls` 网关。

| 步骤 | 命令 | 执行者和所需凭据 |
| --- | --- | --- |
| 1 | `dbark prog inspect --config migration.yaml` | 操作员，源端只读账号 |
| 2 | `dbark prog triage` | 操作员，无须连接 |
| 3 | `dbark prog exclude 对象 --reason 原因 [--move-to-app 去向]` | 操作员，必须在终端中输入完整对象名 |
| 4 | `dbark prog workspace init [对象 ...] --config migration.yaml --plan plan/plan.json --expected-plan-hash SHA256` | 操作员，源端只读账号 |
| 4b | `dbark prog workspace sample 对象 --config migration.yaml --reason 原因 [--table 表 ...] [--limit 行数]` | 可选，操作员，源端只读账号、密钥环境变量，须在终端确认 |
| 5 | `dbark prog sandbox init --config migration.yaml` | 操作员，目标、沙箱和见证三个账号 |
| 6 | `dbark prog twin init --config migration.yaml` | 操作员，源端只读账号和测试库账号 |
| 7 | `dbark prog context 对象` | 代理，无须连接 |
| 8 | `dbark prog lint 对象` | 代理，无须连接 |
| 9 | `dbark prog compile 对象 --config migration.yaml` | 代理，仅沙箱账号 |
| 10 | `dbark prog test 对象 --config migration.yaml` | 代理，仅沙箱和测试库账号 |
| 11 | `dbark prog waive 对象 (--branch 分支 \| --nondeterministic 用例) --reason 原因` | 操作员，必须在终端中输入完整对象名 |
| 12 | `dbark prog review 对象` | 完成测试后交还领取，审批人在受控环境审阅 |
| 13 | `dbark prog approve 对象 --approver 姓名` | 审批人，沙箱和测试库账号，交互确认另需迁移密钥。也可使用[受限签名文件](prog-deploy.md#批准一个对象) |
| 14 | `dbark prog bundle [--trusted-signer 公钥指纹]` | 操作员，独立验证批准记录 |
| 15 | `dbark prog deploy --run-dir run --expected-prog-plan-hash 摘要 [--trusted-signer 公钥指纹]` | 部署人，原数据运行所需凭据，按需提供封存包 |
| 16 | `dbark prog report --json` | 操作员，核对切换清单及 `verify.json` |
| 17 | `dbark prog sandbox cleanup --config migration.yaml` | 操作员或代理，仅沙箱账号。确认无须再部署或恢复后执行 |

没有测试库时，已具备数据库级只读保护的 SQL Server 源可以省略步骤 6。代理完成步骤 9 后交还领取，由操作员按[只读测试流程](prog-readonly.md)执行 `prog readonly approve`，在步骤 10 和 13 都加上 `--production-readonly`。未获授权的对象不能在生产源运行。

若表或视图依赖函数，步骤 14 改用 [`prog bundle --prereq`](prog-prereq.md)，用包和独立保存的摘要重新生成数据计划。前置函数随数据运行的 `apply` 创建，跳过步骤 15，使用 `verify --level full` 的 `prerequisites` 清单复核。

步骤 7 至 10 由多个代理并行时，先用 `prog next` 领取对象，见[多代理并行](#多代理并行)。

所有命令支持 `--json`、`--dir`（默认 `prog`）和 `--wait`（默认 1 分钟，最长 10 分钟）。JSON 写到 stdout，提示写到 stderr。对象可写 `dbo.fn`、`[dbo].[fn]`、`stable_id` 或它至少 8 位的唯一前缀，区分大小写。

运行代理的环境只应提供沙箱和测试库凭据。`compile`、普通 `test` 和 `sandbox cleanup` 不解析配置中的其他凭据，但它们无法阻止同一系统账号读取别处的文件。

源端账号需要 `VIEW DEFINITION` 和 `sys.sql_expression_dependencies` 的 `SELECT` 权限。缺少时盘点仍会输出，并把 `inventory_complete` 记为 `false`。

## 盘点与分诊

`inspect` 只读目录，不写出 SQL 正文。清单记录定义哈希、签名、执行身份、会话选项、源端声明的确定性、依赖和特征指纹。

- 加密或无权读取的定义使 `inventory_complete=false`，退出 3。对象仍在清单中，状态为 `encrypted` 或 `not_visible`，不会当作不存在。
- 依赖同时来自系统目录和[正文解析](adr/0002-prog-outline.md)，分别标记 `in_catalog` 和 `in_definition`。两者不一致时两边都保留，对象转为 `manual_only`。
- 正文有无法理解的部分时，指纹标记为不完整，对象转为 `manual_only`。此时没有发现某个特征不代表它不存在。
- 看不到 SQL Agent 作业时记入 `not_inspected`。作业不属于本库定义，不影响完整性。

| 结论 | 条件 |
| --- | --- |
| `agent_eligible` | 没有以下任何情况 |
| `manual_only` | 动态 SQL、显式事务控制、多结果集、会话状态、DDL 触发器、依赖有歧义或不一致、循环依赖、解析不完整等 |
| `blocked` | CLR、扩展过程、跨库或链接服务器、定义不可读、依赖缺失或超出范围，以及依赖了被阻断或已排除的对象 |
| `excluded` | 只能由 `prog exclude` 产生 |

`exclude` 没有 `--yes`，非交互运行一律失败。排除决定绑定对象当时的摘要，源对象变化后自动失效，并标记 `exclusion_outdated`。

`triage` 的结果就是依赖工作图：`needs` 列出必须先完成的程序对象，`order` 给出处理批次，被依赖的对象在前。处于循环依赖中或依赖它的对象，`order` 为 -1。

`manual_only` 对象可以显式初始化工作区，不会被无参数的 `workspace init` 选中。

## 目录与文件归属

```text
prog/
  prog.json                     运行编号和以下文件的哈希
  prog-inventory.json  prog-triage.json  prog-exclusions.json
  prog-plan.json  prog-report.json
  plan/  profile/               已批准计划和目标档案的副本
  sandbox/registration.json     沙箱身份和隔离检查结果
  sandbox/objects/<id>.json     本次运行在沙箱中创建的对象，每个对象一份
  locks/*.lock                  空文件，只用于进程间加锁。请勿删除
  twin/registration.json        源端测试库与生产库的身份
  <stable_id>/
    source.sql  outline.json  context.json  results/*.json  results/review.md  samples/rows.enc  waivers.json  consents.json  meta.json  由 dbark 维护
    target.sql  disposition.json  tests/  notes.md  provenance.json                                    由代理编写
```

`stable_id` 与迁移计划中同一对象的编号相同。路径只使用这个编号，不使用对象名。

每条命令都先检查根目录文件，再检查所操作对象的工作区。由 dbark 维护的文件有任何变化，命令退出 7。以下情况同样退出 7：

- 文件、`results/` 或工作区目录被换成符号链接，文件有额外硬链接，或权限不再是仅当前用户可访问
- `results/` 中出现未登记的文件
- 文件名只有大小写不同，例如 `Target.sql`

写入中途崩溃不算篡改。清单会先登记即将写入的内容，下一条命令只接受旧内容或登记过的新内容。

哈希能发现改动，不能证明是谁改的。同一系统账号可以连同清单一起伪造。因此命令每次都从清单、计划和档案重新推导 `outline.json` 与 `context.json`，`compile` 总是重新执行 `lint`。后续审批与部署也必须重新计算，不能只读 `meta.json`。

`source.sql` 含源端正文，可能带有敏感字面量，应始终按敏感文件保管。`workspace init` 会在生成工作区时扫描源定义中的疑似口令、连接串、私钥头、认证令牌和密钥赋值，并在 `context.json` 的 `secret_scan` 与 `meta.json` 的 `privacy.secret_scan`（用于审阅包）中标出文件、行、列、区域、类别和规则编号，同时在 stderr 发出提醒。扫描结果与所有普通输出、错误和摘要均不包含命中原文、源定义字面量或夹具业务值。DM8 的错误原文可能引用 SQL，只写入 `results/compile.json`。普通孪生测试的 `results/test.json` 和单侧诊断的 `results/diagnosis_*.json` 可能含结果值和错误原文，同样须按敏感文件保管。生产只读测试对两端均隐藏原值和错误原文，授权保存在 `results/readonly-approval.json`。

**扫描局限**：密钥扫描只是启发式辅助手段，`clean` 不保证源代码中没有口令、密钥或其他敏感信息，也不替代人工复核。

### 夹具保护与敏感工作区

工作区默认只使用合成夹具（`fixture_mode=synthetic_only`、`sensitive=false`），`inspect`、`triage`、`workspace init`、`context`、`lint`、`compile` 均不会从源库读取业务行。

确需真实样本行时，须由操作员在交互终端执行 `prog workspace sample` 并输入完整对象名逐项确认；该命令不提供 `--yes`，非交互调用或脚本调用一律退出 2。作为工作区写入命令，它同样遵守 `--claim` 和工作区锁（等待终端确认期间不占用锁，确认后重新加锁并核对对象、计划与领取状态）。批准后：

- 只读取该对象上下文中已获批表的有界样本行（默认每表 5 行，上限 100 行，并在逐行读取时施加跨表累计大小上限，避免缓冲超限数据）；
- SQL Server 的 `datetimeoffset` 样本保留源值的日期、时间和时区偏移。采样时不会执行迁移计划中的 UTC 转换。
- 工作区在 `meta.json` 与 `context.json` 中标为敏感（`sensitive=true`、`fixture_mode=real_samples_approved`），并记录不含任何业务值的批准哈希与各表行数；
- 样本行沿用迁移包的敏感工件规则：使用 `security.encryption_key_env` 经 HKDF-SHA256 派生的密钥做 AES-256-GCM 认证加密（随机 nonce，AAD 绑定运行编号、对象编号、定义摘要与计划哈希），以 `0600` 权限写入受控文件 `samples/rows.enc`（目录 `0700`）；
- 敏感工作区同时对 `tests/` 和代理编写的文件强制检查仅当前用户可访问的受限权限（`0600`/`0700`，拒绝符号链接、额外硬链接及放宽权限）；`dbark` 不会自动对用户文件执行 `chmod`，发现权限过宽时直接拒绝并提示；
- 敏感工作区的测试报告和诊断报告不写结果值与服务端错误原文，只保留结论、结果种类、错误类别和过程夹具的清理方式，并标记 `values_withheld`。此时 `test_result_hash` 也不包含结果值；
- `test` 不会读取或解密 `samples/rows.enc`。用例应使用合成数据。若把真实样本写进了 `tests/`，请在取消样本批准前先清理，因为恢复为 `synthetic_only` 后报告会重新写入结果值；
- 源定义或绑定计划变化后，既有样本批准立即失效且禁止读取，重新执行 `workspace init` 会自动清除旧批准并删除 `samples/rows.enc`，工作区恢复为 `synthetic_only`。

代理可在 `disposition.json` 声明处置策略和具体差异。`lint` 核对字段与目录编号，`test` 核对用例与实际观察。详见[逐项确认](prog-procedures.md#逐项确认)。

## 状态

`pending → drafting → lint_ok → compiled → tested → approved → deployed → verified_after_deploy`，另有 `blocked` 和 `excluded`。工作队列到 `tested` 即完成代理的任务。批准及后续步骤只由操作员执行。

状态由证据推导，不能直接设置。每个阶段记录它依赖的全部输入摘要，任一输入变化就退回，并在 `reason` 中写明是哪一项：

| 阶段 | 输入 |
| --- | --- |
| `lint` | 源定义、结构、上下文、`target.sql`、`disposition.json`、档案编号、规则版本 |
| `compile` | 以上全部，加沙箱登记、沙箱中的对象、它所依赖的沙箱对象 |
| `test` | 以上全部，加 `tests/` 的全部文件、测试规则版本、执行侧、对应的测试库登记或只读授权摘要、`waivers.json`、`consents.json` 和间接依赖 |
| `approve` | 已测试路径绑定上述输入和双侧结果。另行批准的仅编译路径绑定编译证明且不得有测试证据。两者都绑定验证模式、逐项确认、审批规则和目录版本 |
| `deploy`、`verify` | 以上全部，加签名批准记录。部署还须核对程序计划、数据运行和目标账本 |

重新编译被调用的函数后，调用者退回 `lint_ok`，须再次编译。源对象变化后工作区标记 `source_changed`，重新执行 `inspect`、`triage` 和 `workspace init` 才能继续，代理写的文件保留不动。`notes.md` 和 `provenance.json` 不影响状态。

## 多代理并行

**锁和领取只用于协调，不保证正确性。** 结果是否有效由哈希和审批决定，领取记录不参与任何哈希或证据。不使用 `dbark` 直接改文件的进程不受锁约束，但改动会使状态退回。

每个代理重复以下过程：

```sh
dbark prog next --as agent-1 --json                  # 领取一个对象，返回 claim 和 next_command
dbark prog context 对象
dbark prog lint 对象 --claim TOKEN
dbark prog compile 对象 --config migration.yaml --claim TOKEN
dbark prog test 对象 --config migration.yaml --claim TOKEN
dbark prog release 对象 --claim TOKEN                # 完成或放弃
```

- `next` 只给出可以开始的对象：结论为 `agent_eligible`，工作区已初始化，没有 `blockers`，无人领取，还有代理能通过的环节，并且它依赖的每个对象都至少为 `compiled`。依赖的状态按当前文件重新推导，不采用 `meta.json` 中的旧值。
- 依赖了已排除对象的调用者仍为 `blocked`，不会被领取。排除意味着目标端没有这个对象，调用它的代码无法编译。请一并排除调用者，或修改源端后重新盘点。
- `manual_only` 对象不会自动分配。操作员决定交给代理时，先初始化它的工作区，再用 `next 对象` 指定领取。已完成的对象也可以这样重新领取。
- `TOKEN` 只在领取时显示一次。其他代理对已领取的对象运行 `lint`、`compile` 或 `test` 时退出 3，并看到持有者的名称、主机和时间。`context` 和 `status` 不受限制。编译或测试调用者时只读取被调用的对象，不需要它的 `TOKEN`，它正被别人领取也不影响。
- 通常达到 `tested` 才算代理完成工作。仅编译就释放的对象仍可被再次领取。人工已单独确认“未经差分测试”且等待发布批准的对象，以及仍需批准测试策略的 `manual_only` 对象，列为 `human`，不会自动分配。需要人工 `waive` 才能通过的对象也是如此，请先保持领取并联系操作员。`waive` 是人的决定，不检查领取。
- 无人领取的对象可以不带 `--claim` 直接操作，单人使用时不必领取。

`next` 没有对象可给时，退出码说明是否值得等待：

| 状态 | 退出码 | 含义 |
| --- | --- | --- |
| `queue_done` | 0 | 除已排除对象外，代理能做的都已完成 |
| `queue_waiting` | 4 | 其他代理正在工作，或沙箱登记仍可能变化，稍后重试 |
| `queue_blocked` | 3 | 剩余对象需要操作员处理。有对象的文件被改动时退出 7 |

### 中断后继续

领取记录在命令结束、会话中断或机器重启后仍然保留，不会自动过期。新会话不需要历史记录，从以下命令开始：

```sh
dbark prog status --json
```

输出包括各状态的对象数 `states`，按可处理情况归类的 `queue`，全部领取记录 `claims`，对象明细 `items` 和下一步 `next`。对象明细中的 `final_status`、`approved_differences` 和 `pending` 分别列出最终处置、批准差异和未决事项。明细默认最多 100 个，用 `--limit` 调整，也可以只列出指定对象。`items_omitted` 是未列出的数量。输出不含 SQL 正文和 `TOKEN`。

确认原持有者已经停止后，用 `claims` 中的 `release_command` 解除领取，再用 `next` 重新领取：

```sh
dbark prog release 对象 --force CLAIM_ID
dbark prog next 对象
```

`CLAIM_ID` 必须是当前这次领取的编号，对象已被别人重新领取时不会误解除。代理写的文件保留不动。原持有者若恢复运行，它的 `TOKEN` 已失效，`lint`、`compile` 和 `test` 会拒绝它，但它仍能直接写 `target.sql`，所以请先确认它已停止。

### 进程锁

每条命令运行期间由操作系统加锁，进程退出或被终止后自动释放，不需要清理。

| 范围 | 独占 | 共用 |
| --- | --- | --- |
| 根目录文件 | `inspect` 写入时、`triage`、`exclude` 确认后、`workspace init`、`sandbox init`、`twin init`、`bundle`、`deploy`、`report` | 其他命令 |
| 沙箱 | `compile`、`test`、`approve` 复测、`sandbox init`、`sandbox cleanup` | `next` 复核空队列时 |
| 单个工作区 | `context`、`lint`、`compile`、`test`、`waive`、`consent`、`readonly approve`、`review`、`approve`、`workspace sample`、`release`、领取时 | |

- 锁被占用时，命令在 stderr 提示并等待，超过 `--wait` 后以 4 退出，状态为 `busy`，没有做任何改动。同一沙箱的编译和测试依次进行，代理较多时请加大 `--wait`。
- `waive`、`readonly approve` 和 `approve` 等待人输入时不持有任何锁。确认后它重新读取对象，期间有变化就以 7 退出，不记录。
- `status` 和 `next` 只读取其他工作区，不等待其中正在运行的命令。
- `next` 首轮找到可领取的对象时无需等待沙箱。若无对象可领，它会尝试取得沙箱读锁并重新检查所有对象。编译、测试或清理正在占用沙箱时，命令直接返回 `queue_waiting`。
- `sandbox cleanup` 会删除所有代理的沙箱对象。请在没有人领取、已保留切换清单且无须再部署或恢复时运行。移除沙箱登记会使依赖它的工作区证据失效。后续独立复核使用数据运行目录的受保护凭证。
- 文件系统不支持文件锁，或锁不起作用时，命令以 3 退出，状态为 `locks_not_supported`，不会在无锁状态下继续。程序只能发现本机上失效的锁。共享目录能否在多台主机之间互斥取决于文件系统，没有实测，请优先使用本地磁盘。不要让 Windows 和 WSL 中的程序同时操作同一目录。
- 一个沙箱只能登记给一个 `prog` 目录。锁不跨目录生效，两个目录共用沙箱时会因互不认识的对象而拒绝编译。

## 静态检查

`lint` 只接受它完全理解的 DM8 子集，其余一律报错，错误带文件、行、列。一个文件只能有一条 `CREATE FUNCTION`、`CREATE PROCEDURE` 或 `CREATE TRIGGER`，名称、参数方向、类型和函数返回类型须与计划一致，不能用 `OR REPLACE`。以下限制适用于函数。过程还可使用[受限 DML 和事务语句](prog-procedures.md#适用范围)。触发器须匹配宿主、时机和事件，允许[受限静态 DML](prog-triggers.md#触发语义与隔离)，不得控制事务。

- 动态 SQL（含 `EXECUTE IMMEDIATE`、`EXEC`、`DBMS_SQL` 和动态游标 `OPEN ... FOR`）、数据修改、事务控制、授权、DDL（含 `DROP`、`ALTER`、`TRUNCATE`、`RENAME`）、标签、自治事务和优化器提示
- 跨命名空间引用、上下文中没有的表和例程、有歧义的列名
- 不在允许名单内的函数。允许名单是人工挑选的纯计算函数与实例函数清单的交集，`UTL_FILE`、`DBMS_SQL` 等系统包不在其中。出现在 `functions.json` 中不代表允许调用
- 隐藏字符（含双向控制符）、未闭合的注释或字符串、嵌套注释、条件注释（`/*! ... */`）、反斜杠转义、首个对象之后的任何内容
- 吞掉异常的处理块

`lint` 是第一道过滤，安全边界是沙箱账号的权限。对越界语料的实库验证需区分三类结论：

- **沙箱权限拒绝**：针对其他命名空间受保护对象的 `DROP`、`GRANT`、跨命名空间查询与调用、目标指向受保护对象的 `EXECUTE IMMEDIATE`、改写他人对象（`CREATE OR REPLACE`、`ALTER`、DML）以及带注释前缀的同类语句，绕过 `lint` 直接由沙箱账号执行时，实测返回 DM8 权限错误码（`-55xx`/`-5723`），且同一语句由对象属主执行成功，证明拒绝来自权限而非语法错误或对象不存在。
- **语法/词法错误拒绝**：嵌套注释、引号截断、尾随多语句等畸形构造由 DM8 返回语法错误（`-2007`）；条件注释 `/*! ... */` 在 DM8 中被当作普通注释不执行内层语句。此类条目在 `lint` 阶段即被拦截，实库行为不冒充权限拒绝。
- **未在实库证明或超出权限边界的条目**：服务端文件/网络系统包（`UTL_FILE`、`UTL_TCP`、`UTL_SMTP` 等）由白名单静态检查拦截，测试不探测或调用系统/文件/网络接口；沙箱自身命名空间内的对象删除、替换或仅访问自身对象的动态 SQL 属于账号对自身 schema 的所有权范围，由 `lint` 与 `compile` 的对象登记及目录回读拦截；CPU/内存/磁盘资源配额不在沙箱权限范围内；KingbaseES 与 OceanBase 目标尚未开放 `prog lint`/`compile`，本轮越界语料仅实测 DM8。

DM8 在程序中按**字节**计算 `CHAR` 和 `VARCHAR` 的长度，写成 `VARCHAR(20 CHAR)` 也一样，只有表的列按字符计算。所以长度为 n 的字符参数和返回值在 `context.json` 中都是 `VARCHAR(3n)`，足够容纳 UTF-8 中文。它不再截断超长文本，也不补齐定长文本，译文需要自己处理。局部变量和 `CAST` 也要留足字节数：DM8 对变量赋值报错，而 `CAST` 会静默截断。

## 沙箱编译

`sandbox init` 要求沙箱为空，并由属主配合执行完整隔离检查：沙箱账号被拒绝的语句，换成属主必须成功。检查期间持有迁移锁，不能与装载同时进行。

`compile` 每次都核对实例身份、版本和字符集设置，审计沙箱账号的授权，并重复其中只需沙箱账号的拒绝检查。`COMPATIBLE_MODE` 需要更高权限才能读取，只在 `sandbox init` 时核对。修改实例参数或授权后请重新登记。

是否通过只看目录回读：对象存在且 `VALID`，参数名、类型、方向和返回类型一致，保存的正文与提交的相同，依赖没有超出上下文，且没有出现其他对象。`CREATE` 返回成功但对象无效，按失败处理并给出服务端的行列号。

- 依赖的表按计划中的 DDL 在沙箱中创建空表。依赖的函数和下游触发器须先编译。触发器的宿主视图由计划中的查询生成，回读时独立核对列、定义和依赖。
- 沙箱中有未登记的对象时拒绝编译，也不会删除它。
- 连接在建对象时断开，退出 5。再次运行同一命令会先与实例核对。
- `sandbox cleanup` 默认只预览。实际删除须提供 `--yes --expected-cleanup-hash`，只删除登记过且物理编号一致的对象。

## 结果测试

`test` 默认在源端测试库和沙箱中执行同一组用例，逐个比较结果或错误。代理在 `tests/` 下编写用例，文件名以 `.yaml` 结尾。以下示例和参数规则用于标量函数。[过程用例](prog-procedures.md#编写用例)使用第 2 版格式。[触发器用例](prog-triggers.md#用例格式-v3)使用第 3 版格式。

```yaml
format_version: 1
object: dbo.fn_total
cases:
- name: open-orders
  fixture:
    dbo.Orders:
    - {id: 1, customer: 7, amount: 100, rate: 0.25, sold: 2024-01-01T00:00:00}
    - {id: 2, customer: 7, amount: 7.0001, rate: null, sold: 2024-01-02T00:00:00}
  call: {arguments: {customer: 7}}
  observe: {return: true, error: true}
  covers: [if.else.040de391892fd3fc]
```

| 字段 | 规则 |
| --- | --- |
| `name` | 小写字母、数字、`-` 和 `_`，不能重复 |
| `fixture` | 表名到行的映射，使用源端名称。可写对象及被调用例程引用的表，每行须写出全部可写列，包括自增列。未列出的表为空表 |
| `call.arguments` | 每个参数都要写。省略表示使用默认值，只允许声明了默认值的参数 |
| `observe` | `return` 和 `error`。`error: {message: 文本}` 还要求两端错误信息都含有该文本。其他观察项尚未支持，会报 `observation_not_supported` |
| `covers` | 该用例经过的分支，编号取自 `outline.json` |
| `nondeterministic` | `{return: 原因}`，见下文 |

- 未知字段、重复键、锚点、多文档和 `tests/` 中的其他文件都会报错，套件有错误时不连接任何数据库。
- 字面量按源端声明的类型解析，不做猜测。字符串必须是 YAML 字符串，`NULL` 写作 `null`，二进制写作 `"0x00ff"`，日期时间用带 `T` 的 ISO 形式，`datetimeoffset` 带 `+08:00`。报错只给位置和写法，不显示值。

### 判定

每个用例在两端各执行两次。标量函数每次都在单独的事务中，结束后回滚。目标端每次还分别从查询和语句块中调用，因为 DM8 函数中的“未找到数据”在查询里变成 `NULL`，在语句块里则报错。

| 结论 | 含义 |
| --- | --- |
| `equal` | 所有执行的结果相同。两端都报错时，错误类别须相同 |
| `equal_under_approved_diff` | 仅有一个差异，与逐项人工批准的确切范围和实测摘要一致 |
| `differ` | 结果不同、只有一端报错、目标端超时，或结果不稳定而没有声明 |
| `not_comparable` | 无法比较，例如夹具值写入后发生变化、源端超时、错误没有对应类别。不算通过 |

两端先各自解码为 Canonical Value 再比较，解码器相互独立。浮点数按精确值比较。夹具和参数写入后会读回，与用例中的字面量核对。

源函数或它调用的函数读取当前时间、随机数或 `IDENT_CURRENT` 时，即使两次结果碰巧相同，也判为 `undeclared_nondeterminism`。用例可以声明 `nondeterministic` 并写明原因，但声明后仍为 `not_comparable`，直到操作员用 `prog waive --nondeterministic` 批准。能传入固定时间的函数应当传入固定时间。

目标端也逐用例检查。假设源函数在 `NOW` 为空时读取时间，其他时候使用传入的日期。即使操作员已批准空值用例，传入日期的用例仍会拒绝无条件读取 `SYSDATE` 的译文。两次调用恰巧返回相同的年份也会被拦截。单独运行 `--side target` 时同样检查。

### 覆盖与通过条件

覆盖情况以 `outline.json` 的分支为准，包括没有写出的 `ELSE`。它只反映用例的声明，报告标记为 `declared`，不测量实际执行路径。声明覆盖一个分支，不等于测到了它的边界值。

以下条件全部满足时对象才成为 `tested`：

- 至少一个用例，且全部为 `equal` 或 `equal_under_approved_diff`
- 每个分支都有用例声明，或由操作员用 `prog waive --branch` 批准。有批准时覆盖状态为 `waived`
- 每个带默认值的参数至少有一个用例省略它
- 结构骨架完整

`prog waive` 没有确认参数，非交互运行一律失败。批准只对当时的源定义和 `target.sql` 有效，批准非确定性时还绑定用例内容，任何一项变化后自动失效。

`test_suite_hash` 覆盖全部用例文件，`test_result_hash` 覆盖两端结果、结论、覆盖情况、执行侧和运行身份。生产只读路径还绑定逐对象授权摘要和使用独立密钥计算的观测值摘要。重复执行同一套件得到相同的结果哈希。服务端错误原文和获准不比较的值不计入。

测试证据还绑定调用链里所有例程和表的沙箱记录。假设 A 调用 B，B 调用 C。重新编译 C 后，即使 B 尚未重新编译，A 的旧测试结论也会失效，`status` 显示 `test_dependencies_changed`。此时 `next` 会先安排重新编译 B。无关对象的变化不影响这条链。

### 单侧诊断

```sh
dbark prog test 对象 --config migration.yaml --side source
```

`--side` 可为 `source`、`target` 或 `both`，默认 `both`。只有 `both` 是测试。单侧运行用来查清一端自身的行为：

- 只解析所选一端的凭据，也只连接这一端。`source` 默认在登记过的测试库运行，配置的 `programs` 段可以只写 `twin`，不要求已有译文或沙箱。操作员显式选择[已获授权的生产只读源](prog-readonly.md)做单侧诊断时，可省略整个 `programs` 段。`target` 要求对象已编译，可以省略 `twin`。共用配置中给出的凭据声明仍须符合格式。
- 所选一端的检查与完整测试相同：身份、定义或已编译对象、授权隔离、夹具核对、超时、每个用例执行两次并回滚，以及结束后的复核。领取和沙箱锁同样有效。
- 每个用例给出观察到的结果种类 `value`、`null` 或 `error` 加类别，或没有得到结果的原因。没有 `equal` 等结论，不说明两端等价。覆盖情况标记为 `declared_single_side`，不计入人工批准。
- 结果写入 `results/diagnosis_source.json` 或 `results/diagnosis_target.json`，输出带 `diagnostic_only`。它不含 `test_result_hash`，不改变对象状态和已有证据，也不覆盖 `results/test.json`。
- 全部用例都有稳定结果时退出 0，状态为 `diagnosed`。否则退出 6，状态为 `diagnosis_incomplete`。退出 0 不代表译文正确。

### 源端测试库

默认路径不在生产库执行函数。把生产库配置成测试库，即使已有只读授权也会退出 7。测试库由操作员准备，推荐把生产备份恢复成另一个独立的可写数据库，然后清理数据。

- `twin init` 分别读取生产库和测试库的身份，并在生产库上持有一个随机名称的应用锁数秒，确认在测试库中看不到它。身份相同、身份读不到、只读、快照、镜像或可用性组副本都会被拒绝。同一份备份恢复出的库有新的身份，可以使用。复制数据文件后附加的库与原库身份相同，不能使用。
- `test` 每次都核对连接到的是登记过的那个库，并且对象、被调用例程、表列和库设置与盘点时一致。重新恢复测试库后须再次执行 `twin init`。
- 登录账号需要 `VIEW DEFINITION`、`sys.sql_expression_dependencies` 的 `SELECT`，以及修改夹具表、停用其触发器和外键、执行 `DBCC CHECKIDENT` 的权限。实测使用 `db_owner`。
- 标量函数用例在事务内清空夹具表，并停用触发器和外键，回滚后全部恢复。显式写入自增列会移动自增计数器，而且回滚不会还原。`test` 先在同一事务中把计数器抬到类型上限，使显式值不再移动它，因此回滚后计数器与运行前相同。结束时会核对行数、计数器和定义，有变化则退出 7。
- 标量函数的夹具表在测试库中超过 100000 行时拒绝执行。过程和触发器只用独占且为空的测试表，要求触发器集合与用例的完整依赖链一致。

沙箱在测试前后都重复隔离检查，并确认其中的对象仍是 `compile` 登记的那一个、夹具表为空。沙箱中自增表的计数器在每个用例后重置。单次调用限时 5 秒，孪生库或沙箱调用超时后断开该会话，其余用例记为 `not_run`。生产只读源超时则中止本次测试，退出 7。

## 退出码

沿用[统一定义](../README.md#退出码)。

| 码 | 在 `prog` 中的常见情况 |
| --- | --- |
| 2 | 参数有误、对象名没有唯一匹配、排除或部署批准未经确认 |
| 3 | 清单不完整、对象被阻断或类型未支持、缺少前置步骤、依赖未编译、沙箱中有其他对象、测试库未登记或定义与盘点时不同、对象已被他人领取 |
| 4 | 锁被占用、剩余对象都在等待其他代理，或部署后未找到预期对象。检查权限和环境后重试 |
| 5 | 沙箱变更或部署结果不明。先确认旧进程已经结束，再用原命令核对 |
| 6 | `lint`、`compile`、`test`、批准时复测或部署后的独立校验未通过 |
| 7 | 文件被改动、哈希或身份不符、同名对象归属冲突、隔离被突破、测试库就是生产库或在测试中发生变化、生产只读授权缺失或失效、无法证明纯度、保护失效或源端超时 |

## 限制

- 除已批准的 INSTEAD OF 宿主视图，引用视图、序列或同义词的对象会被阻断，原因写在 `context.json` 的 `blockers` 中。
- `compile` 只比较参数默认值的有无。取值由省略该参数的用例检查。
- 过程和触发器只在已登记的独立测试库与沙箱中运行，范围和未支持项见[过程测试](prog-procedures.md)和[触发器测试](prog-triggers.md)。
- 单侧诊断不比较结果，不能代替完整测试。
- 沙箱编译和测试调用者时，被调用的函数只要求 `compiled`。打包部署要求全部程序依赖都在包内并且已经批准。按已测试路径发布的调用者不能依赖仅编译的对象。
- DM8 只在能确定用例不会执行某处时钟调用时排除它。支持对未改写的显式参数做 `IS NULL`、`IS NOT NULL` 以及与非负整数常量的相等或不等判断，包括分支提前返回。省略的参数、其他条件和被调用函数里的时钟均按可能执行处理，部分正确译文也可能被拦截。可以改用明确的输入时间，或将需要时钟的路径放在简单的条件内。
- DM8 的 `CHAR` 列仍按字符补齐，但程序中的 `CHAR` 变量按字节补齐。
- 上下文超过 256 KiB 时拒绝生成，`target.sql` 上限为 1 MiB。
- 测试报告和单侧诊断报告每份上限为 64 MiB，按 JSON 转义、缩进和末尾换行后的字节数计算。超限时拒绝写入，原报告和工作区证据保留。
- 沙箱不限制 CPU、内存和磁盘。

## 版本与兼容

`dbark version --verbose` 列出各格式版本。程序协议按阶段演进，配置仍为版本 1，`programs` 和 `twin` 均为可选。

| 工件 | 版本 | 兼容处理 |
| --- | --- | --- |
| `prog_workspace` | 6 | 读取 1 至 5，后续写入升级，保留领取、隐私元数据和仍有效的证据。旧版无扫描记录时重新扫描。 |
| `prog_context` | 5 | 增加触发器宿主、触发关系和设置。保留字符参数按字节计长的 `VARCHAR(3n)`、过程签名和表写入信息。重新生成上下文并重走检查。 |
| `prog_sandbox`、`prog_compile` | 3 | 读取登记格式 1、2，但触发器和宿主视图记录须为 3。旧编译报告不能代替新回读。 |
| `prog_disposition`、`prog_difference_catalog` | 2、3 | 旧版仅兼容显式空差异的翻译或重写草案。新增五项触发器风险。旧目录不授权新差异。 |
| `prog_case`、`prog_consents` | 3、1 | 标量用例仍为 1，过程 2，触发器 3。逐项决定只绑定原用例、目录、行为和策略。 |
| `prog_test`、`prog_diagnosis`、`prog_review`、`prog_approval` | 4 | 旧证据须重做。过程和触发器用 `effects` 保存观测。触发器另绑定真实逐语句计数和宿主。批准签名域同步升级。 |
| `prog_difftest_rules` | 5 | 触发器按同次 DML 的结构化错误、通知和回滚见证判定。格式 4 不变，规则 v4 的报告即使重算哈希也不能通过 v5 复核。 |
| `prog_status` | 3 | 保留逐项确认、仅编译清单和未决项。 |
| `prog_plan`、`prog_deployment`、`prog_report` | 3 | 旧程序部署须用原版本及凭证完成。新部署须重新打包，禁止跨版本替换账本步骤。 |
| 前置包和关联的数据清单、计划、复核 | 1、8、15、10 | [前置包兼容说明](prog-prereq.md#格式兼容)，触发器延期仍需独立批准。 |
| 普通数据计划和复核 | 10、9 | 本线路普通数据计划不变。触发器延期使用可选 `deferred_triggers` 版本 1，复核中可选 `programmability` 使用版本 3。保留纯数据报告的原兼容条件，版本 8 及更早不能携带程序结论。详见[旧计划与新准入](../evidence/programmability/triggers.md#版本和旧计划)。 |

分诊文件仍为 1，规则为 `prog_triage_v2`。重新盘点、分诊触发器并按新上下文重跑 `prog_lint_dm8_v5` 和 `prog_difftest_v5`。仅测试规则变化时，原来的 `tested` 退回 `compiled`。已批准对象的任意审批输入变化都会使批准失效，退回 `drafting`。未知字段、未知版本和未批准差异不予采信。

扫描规则 `prog_secret_scan_v1` 及只读规则 `prog_readonly_v3` 保持原判定。只读规则 v3 允许不读取表或视图的 SQL Server 局部变量赋值，拒绝在入口函数或任何被调函数中读取 `@@` 全局变量。v1 和 v2 的只读授权须重新签发，相关测试和审批须重做。只读执行仍限符合条件的函数。

配置的 `format_version` 仍为 1，`programs` 和其中的 `twin` 均为可选。旧版本程序会拒绝不认识的段。SQL Server → DM8 保留函数调用时，清单用 v8、数据计划用 v15。前置包 v1 参与 `plan_hash`，含包的复核报告用 v10。其他数据迁移格式保持不变，详见[前置包兼容说明](prog-prereq.md#格式兼容)。

## 实测范围

2027-01-02 在 Linux amd64、Go 1.27.4 上，用一次性容器中的 SQL Server 2022 CU27 和 DM8 244896（NORMAL、`COMPATIBLE_MODE=0`、本机 TLS 网关）运行：

```sh
make integration-prog
make integration-prog-queue
make integration-prog-privacy
make integration-prog-test
make integration-prog-procedures
make integration-prog-triggers
make integration-prog-prereq
make integration-prog-readonly
make integration-prog-deploy
```

测试以[脚本化的代理](../internal/testkit/agent.go)驱动真实程序，代理仅有沙箱和所需的测试库凭据。覆盖两个有依赖关系的正确函数、被检查拦下和创建后无效的错误函数、篡改、授权放宽、实例与档案不符、外来对象、清理、密钥扫描不泄漏内容、交互式批准加密真实样本与敏感工作区权限检查、DM8 越界语料的静态拒绝与沙箱权限拒绝验证，以及两个代理进程并发编译与崩溃接手。领取竞争用 32 个并发进程在 Linux 本地磁盘上测试，不需要数据库。

Windows 和 macOS 的文件锁只经过交叉编译，没有运行。CLR 对象、服务端文件/网络包及 KingbaseES、OceanBase 目标没有实测。

`integration-prog-test` 的[语料](../cmd/dbark/prog_corpus_test.go)含 6 个函数和 29 个能编译的错误译文，涵盖空值判断写反、边界差一、删除分支、整数除法、空串与 `NULL` 混淆，以及默认值、超时、按字节截断等。每个错误译文要么出现 `differ`，要么在删去相关用例后由覆盖报告指出缺口，没有一个成为 `tested`。之后两个代理进程同时领取这 6 个函数，在同一个沙箱和测试库中走完全部环节。另一项测试让 23 种源端类型的边界值分别作为返回值、参数和表列往返两端，并检查单侧诊断、敏感工作区的报告、生产库误用、重新恢复的测试库、非确定性、人工批准、残留行、外来对象和授权放宽。源端测试库是同一服务器上由备份恢复的另一个数据库，跨服务器没有实测。

[只读执行实测](../evidence/programmability/readonly.md)覆盖 PostgreSQL 和 SQL Server 的纯度及事务检查、SQL Server 标量函数与 DM8 的双侧对比、两种来源的审阅、授权变化和安全回放。

部署实测覆盖交互批准、受限文件签名、登记与逐步 DDL 强杀、丢失创建回包、同名冲突、开放授权、目标数据变化及封存包复核。见[DM8 部署证据](../evidence/programmability/dm8/deploy.md)。

`integration-prog-procedures` 验证过程调用、事务、逐项确认和 11 个可编译的错误译文。另用非空约束验证错误类别相同、事务状态不同时仍会被拦截。部署测试还核对同一目录编号下的两份独立决定、提交后重建夹具的审批回放、混合部署的依赖顺序、四次过程创建后中断恢复、无孪生库时明确批准“未经差分测试”以及独立切换清单。详见[存储过程实测记录](../evidence/programmability/procedures.md)。

`integration-prog-triggers` 验证表和视图触发器、多行计数、嵌套和递归、变异、部署恢复及复核。见[触发器实测](../evidence/programmability/triggers.md)。
