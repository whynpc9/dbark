# 程序迁移工作流 `dbark prog`

对应 [#35](https://github.com/whynpc9/dbark/issues/35) 和 [#42](https://github.com/whynpc9/dbark/issues/42)，总体设计见 [#32](https://github.com/whynpc9/dbark/issues/32)。`dbark prog` 不翻译 SQL。它盘点源端程序、给编码代理准备资料，再检查代理写出的目标 SQL 能否在隔离沙箱里编译成预期的对象。

当前版本只打通一条路径：**SQL Server 标量函数 → DM8，从盘点到沙箱编译**。`compiled` 只说明对象有效且签名一致，不说明结果与源端相同，不能据此上线。结果对比、审批和部署由 [#36](https://github.com/whynpc9/dbark/issues/36)、[#37](https://github.com/whynpc9/dbark/issues/37) 实现。

| 环节 | 当前范围 |
| --- | --- |
| `inspect`、`triage` | SQL Server 的存储过程、标量函数、两种表值函数、DML 和 DDL 触发器、同义词、CLR、扩展过程、SQL Agent 作业。后四类只登记 |
| `workspace init`、`context` | 源定义可读且未被阻断的对象 |
| `lint`、`compile` | 仅 DM8 标量函数。其他类型退出 3，原因为 `object_kind_not_supported` |

## 操作步骤

前提：已有可读取的 [SQL Server → DM8 迁移计划](sqlserver-dm8-pilot.md)，并使用[含程序能力的 DM8 档案](../evidence/programmability/README.md)。计划中的程序对象本来就不可执行，所以计划整体为阻断状态也可以使用。程序引用的每张表必须在计划中为可自动迁移，名称和列类型都取自这份计划。

```yaml
programs:
  sandbox: {dsn_env: DBARK_SANDBOX_DSN, namespace: DBARK_SANDBOX}
  witness: {dsn_env: DBARK_WITNESS_DSN, namespace: DBARK_BUSINESS, table: DBARK_WITNESS}
```

- `sandbox` 是专用的空账号，只用于编译。除 `CREATE SESSION` 和建表、视图、过程、触发器的权限外不授予任何权限。
- `witness` 是受保护业务数据的代表：一个业务账号和它的一张表。沙箱账号必须访问不到它。
- 三个命名空间必须互不相同。每个凭据用 `dsn_env` 或 `dsn_file` 二选一，DM8 只接受经验证的 `dm+tls` 网关。

| 步骤 | 命令 | 执行者和所需凭据 |
| --- | --- | --- |
| 1 | `dbark prog inspect --config migration.yaml` | 操作员，源端只读账号 |
| 2 | `dbark prog triage` | 操作员，无须连接 |
| 3 | `dbark prog exclude 对象 --reason 原因 [--move-to-app 去向]` | 操作员，必须在终端中输入完整对象名 |
| 4 | `dbark prog workspace init [对象 ...] --config migration.yaml --plan plan/plan.json --expected-plan-hash SHA256` | 操作员，源端只读账号 |
| 5 | `dbark prog sandbox init --config migration.yaml` | 操作员，目标、沙箱和见证三个账号 |
| 6 | `dbark prog context 对象` | 代理，无须连接 |
| 7 | `dbark prog lint 对象` | 代理，无须连接 |
| 8 | `dbark prog compile 对象 --config migration.yaml` | 代理，仅沙箱账号 |
| 9 | `dbark prog sandbox cleanup --config migration.yaml` | 操作员或代理，仅沙箱账号 |

步骤 6 至 8 由多个代理并行时，先用 `prog next` 领取对象，见[多代理并行](#多代理并行)。

所有命令支持 `--json`、`--dir`（默认 `prog`）和 `--wait`（默认 1 分钟，最长 10 分钟）。JSON 写到 stdout，提示写到 stderr。对象可写 `dbo.fn`、`[dbo].[fn]`、`stable_id` 或它至少 8 位的唯一前缀，区分大小写。

运行代理的环境只应提供沙箱凭据。`compile` 和 `sandbox cleanup` 不解析配置中的其他凭据，但它们无法阻止同一系统账号读取别处的文件。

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
  plan/  profile/               已批准计划和目标档案的副本
  sandbox/registration.json     沙箱身份和隔离检查结果
  sandbox/objects/<id>.json     本次运行在沙箱中创建的对象，每个对象一份
  locks/*.lock                  空文件，只用于进程间加锁。请勿删除
  <stable_id>/
    source.sql  outline.json  context.json  results/*.json  meta.json     由 dbark 维护
    target.sql  disposition.json  tests/  notes.md  provenance.json       由代理编写
```

`stable_id` 与迁移计划中同一对象的编号相同。路径只使用这个编号，不使用对象名。

每条命令都先检查根目录文件，再检查所操作对象的工作区。由 dbark 维护的文件有任何变化，命令退出 7。以下情况同样退出 7：

- 文件、`results/` 或工作区目录被换成符号链接，文件有额外硬链接，或权限不再是仅当前用户可访问
- `results/` 中出现未登记的文件
- 文件名只有大小写不同，例如 `Target.sql`

写入中途崩溃不算篡改。清单会先登记即将写入的内容，下一条命令只接受旧内容或登记过的新内容。

哈希能发现改动，不能证明是谁改的。同一系统账号可以连同清单一起伪造。因此命令每次都从清单、计划和档案重新推导 `outline.json` 与 `context.json`，`compile` 总是重新执行 `lint`。后续审批与部署也必须重新计算，不能只读 `meta.json`。

`source.sql` 含源端正文，可能带有敏感字面量。[#41](https://github.com/whynpc9/dbark/issues/41) 完成前请按敏感文件保管。普通输出不含 SQL 正文和字面量。DM8 的错误原文可能引用 SQL，只写入 `results/compile.json`。

`disposition.json` 已纳入哈希，但当前版本没有命令能解释它。文件存在时 `lint` 报 `disposition_not_supported`，不会忽略。

## 状态

`pending → drafting → lint_ok → compiled`，另有 `blocked` 和 `excluded`。`tested`、`approved`、`deployed`、`verified_after_deploy` 和 `needs_human` 已保留名称，当前版本不会产生。

状态由证据推导，不能直接设置。每个阶段记录它依赖的全部输入摘要，任一输入变化就退回，并在 `reason` 中写明是哪一项：

| 阶段 | 输入 |
| --- | --- |
| `lint` | 源定义、结构、上下文、`target.sql`、`disposition.json`、档案编号、规则版本 |
| `compile` | 以上全部，加沙箱登记、沙箱中的对象、它所依赖的沙箱对象 |

重新编译被调用的函数后，调用者退回 `lint_ok`，须再次编译。源对象变化后工作区标记 `source_changed`，重新执行 `inspect`、`triage` 和 `workspace init` 才能继续，代理写的文件保留不动。`notes.md` 和 `provenance.json` 不影响状态。

## 多代理并行

**锁和领取只用于协调，不保证正确性。** 结果是否有效由哈希和审批决定，领取记录不参与任何哈希或证据。不使用 `dbark` 直接改文件的进程不受锁约束，但改动会使状态退回。

每个代理重复以下过程：

```sh
dbark prog next --as agent-1 --json                  # 领取一个对象，返回 claim 和 next_command
dbark prog context 对象
dbark prog lint 对象 --claim TOKEN
dbark prog compile 对象 --config migration.yaml --claim TOKEN
dbark prog release 对象 --claim TOKEN                # 完成或放弃
```

- `next` 只给出可以开始的对象：结论为 `agent_eligible`，工作区已初始化，没有 `blockers`，无人领取，还有代理能通过的环节，并且它依赖的每个对象都至少为 `compiled`。依赖的状态按当前文件重新推导，不采用 `meta.json` 中的旧值。
- 依赖了已排除对象的调用者仍为 `blocked`，不会被领取。排除意味着目标端没有这个对象，调用它的代码无法编译。请一并排除调用者，或修改源端后重新盘点。
- `manual_only` 对象不会自动分配。操作员决定交给代理时，先初始化它的工作区，再用 `next 对象` 指定领取。已完成的对象也可以这样重新领取。
- `TOKEN` 只在领取时显示一次。其他代理对已领取的对象运行 `lint` 或 `compile` 时退出 3，并看到持有者的名称、主机和时间。`context` 和 `status` 不受限制。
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

输出包括各状态的对象数 `states`，按可处理情况归类的 `queue`，全部领取记录 `claims`，对象明细 `items` 和下一步 `next`。明细默认最多 100 个，用 `--limit` 调整，也可以只列出指定对象。`items_omitted` 是未列出的数量。输出不含 SQL 正文和 `TOKEN`。

确认原持有者已经停止后，用 `claims` 中的 `release_command` 解除领取，再用 `next` 重新领取：

```sh
dbark prog release 对象 --force CLAIM_ID
dbark prog next 对象
```

`CLAIM_ID` 必须是当前这次领取的编号，对象已被别人重新领取时不会误解除。代理写的文件保留不动。原持有者若恢复运行，它的 `TOKEN` 已失效，`lint` 和 `compile` 会拒绝它，但它仍能直接写 `target.sql`，所以请先确认它已停止。

### 进程锁

每条命令运行期间由操作系统加锁，进程退出或被终止后自动释放，不需要清理。

| 范围 | 独占 | 共用 |
| --- | --- | --- |
| 根目录文件 | `inspect` 写入时、`triage`、`exclude` 确认后、`workspace init`、`sandbox init` | 其他命令 |
| 沙箱 | `compile`、`sandbox init`、`sandbox cleanup` | `next` 复核空队列时 |
| 单个工作区 | `context`、`lint`、`compile`、`release`、领取时 | |

- 锁被占用时，命令在 stderr 提示并等待，超过 `--wait` 后以 4 退出，状态为 `busy`，没有做任何改动。同一沙箱的编译依次进行，代理较多时请加大 `--wait`。
- `status` 和 `next` 只读取其他工作区，不等待其中正在运行的命令。
- `next` 首轮找到可领取的对象时无需等待沙箱。若无对象可领，它会尝试取得沙箱读锁并重新检查所有对象。编译或清理正在改写沙箱时，命令直接返回 `queue_waiting`。
- `sandbox cleanup` 会删除所有代理的沙箱对象。请在没有人领取时运行。
- 文件系统不支持文件锁，或锁不起作用时，命令以 3 退出，状态为 `locks_not_supported`，不会在无锁状态下继续。程序只能发现本机上失效的锁。共享目录能否在多台主机之间互斥取决于文件系统，没有实测，请优先使用本地磁盘。不要让 Windows 和 WSL 中的程序同时操作同一目录。
- 一个沙箱只能登记给一个 `prog` 目录。锁不跨目录生效，两个目录共用沙箱时会因互不认识的对象而拒绝编译。

## 静态检查

`lint` 只接受它完全理解的 DM8 子集，其余一律报错，错误带文件、行、列。一个文件只能有一条 `CREATE FUNCTION`，名称、参数和返回类型须与计划一致，不能用 `OR REPLACE`。拒绝的内容包括：

- 动态 SQL、数据修改、事务控制、授权、DDL、标签、自治事务和优化器提示
- 跨命名空间引用、上下文中没有的表和例程、有歧义的列名
- 不在允许名单内的函数。允许名单是人工挑选的纯计算函数与实例函数清单的交集，`UTL_FILE`、`DBMS_SQL` 等系统包不在其中。出现在 `functions.json` 中不代表允许调用
- 隐藏字符、未闭合的注释或字符串、嵌套注释、首个对象之后的任何内容
- 吞掉异常的处理块

`lint` 是第一道过滤，安全边界是沙箱账号的权限。

## 沙箱编译

`sandbox init` 要求沙箱为空，并由属主配合执行完整隔离检查：沙箱账号被拒绝的语句，换成属主必须成功。检查期间持有迁移锁，不能与装载同时进行。

`compile` 每次都核对实例身份、版本和字符集设置，审计沙箱账号的授权，并重复其中只需沙箱账号的拒绝检查。`COMPATIBLE_MODE` 需要更高权限才能读取，只在 `sandbox init` 时核对。修改实例参数或授权后请重新登记。

是否通过只看目录回读：对象存在且 `VALID`，参数名、类型、方向和返回类型一致，保存的正文与提交的相同，依赖没有超出上下文，且没有出现其他对象。`CREATE` 返回成功但对象无效，按失败处理并给出服务端的行列号。

- 依赖的表按计划中的 DDL 在沙箱中创建空表。依赖的函数必须先通过自己的编译。
- 沙箱中有未登记的对象时拒绝编译，也不会删除它。
- 连接在建对象时断开，退出 5。再次运行同一命令会先与实例核对。
- `sandbox cleanup` 默认只预览。实际删除须提供 `--yes --expected-cleanup-hash`，只删除登记过且物理编号一致的对象。

## 退出码

沿用[统一定义](../README.md#退出码)。

| 码 | 在 `prog` 中的常见情况 |
| --- | --- |
| 2 | 参数有误、对象名没有唯一匹配、排除未经确认 |
| 3 | 清单不完整、对象被阻断或类型未支持、缺少前置步骤、依赖未编译、沙箱中有其他对象、对象已被他人领取 |
| 4 | 锁被占用，或剩余对象都在等待其他代理。稍后重试即可 |
| 5 | 沙箱变更结果不明，再次运行即可核对 |
| 6 | `lint` 或 `compile` 未通过 |
| 7 | 文件被改动、哈希或身份不符、隔离被突破 |

## 限制

- 引用视图、序列或同义词的对象会被阻断，原因写在 `context.json` 的 `blockers` 中。
- 参数默认值只比较有无，不比较取值。
- 上下文超过 256 KiB 时拒绝生成，`target.sql` 上限为 1 MiB。
- 沙箱不限制 CPU、内存和磁盘。

## 版本与兼容

`dbark version --verbose` 列出各格式版本。工作区为 2，清单、分诊、排除、上下文、检查报告、编译报告、沙箱登记和状态输出均为 1，检查规则为 `prog_lint_dm8_v1`，分诊规则为 `prog_triage_v1`。读取时拒绝其他版本和未知字段。

工作区版本 2 在 `meta.json` 中增加 `holder`，记录当前领取者。它不在 `manifest_hash` 的范围内。版本 1 的目录可以直接使用，下一条写入命令将其保存为版本 2，已有证据继续有效。旧版本程序读到版本 2 时退出 7。分诊格式和规则没有变化。

规则版本是 `lint` 的输入，规则变化会让已有的 `lint_ok` 和 `compiled` 退回。修改判断逻辑时必须同时更新规则版本。

配置的 `format_version` 仍为 1，`programs` 为可选段。旧版本程序会拒绝含此段的配置。表迁移的计划、哈希和档案格式没有变化。

## 实测范围

2027-01-02 在 Linux amd64、Go 1.27.4 上，用一次性容器中的 SQL Server 2022 CU27 和 DM8 244896（NORMAL、`COMPATIBLE_MODE=0`、本机 TLS 网关）运行：

```sh
make integration-prog
make integration-prog-queue
```

测试以[脚本化的代理](../internal/testkit/agent.go)驱动真实程序，代理只持有沙箱凭据。覆盖两个有依赖关系的正确函数、被检查拦下和创建后无效的错误函数、篡改、授权放宽、实例与档案不符、外来对象和清理。第二组测试让两个代理进程同时在一个 DM8 沙箱中编译互不依赖的函数，并在编译途中终止进程后由他人接手。领取竞争用 32 个并发进程在 Linux 本地磁盘上测试，不需要数据库。在同一台机器上，3000 个对象、每个定义约 10 KB 时，`status` 和 `next` 各约 2 秒。

Windows 和 macOS 的文件锁只经过交叉编译，没有运行。CLR 对象和 KingbaseES、OceanBase 目标没有实测。
