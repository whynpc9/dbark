# SQL Server 存储过程到 DM8 的差分测试

按[可编程对象操作步骤](prog.md#操作步骤)完成盘点、分诊、工作区初始化、沙箱和源端测试库登记。过程只在登记的测试库和专用 DM8 沙箱执行。测试命令不读取生产源或迁移目标的凭据。测试库必须可丢弃、独占，且测试期间不能有其他写入者。请先用合成数据验证。

## 适用范围

- 支持可完整解析的 T-SQL 存储过程，参数为 IN 或 OUTPUT。SQL Server 的 OUTPUT 同时可作输入，DM8 签名要写 IN OUT。第一个过程参数在 DM8 目录的位置为 0，函数的 0 位留给返回值。直接复制工作区 `context.json` 的 `target.header` 可以保留计划名称和类型。
- 源端只允许明确绑定到本库的普通表。按 `schema.table` 写出表名。目录和正文须一致，执行身份须为调用人。保守拒绝未解析的访问、动态 SQL、外部依赖、其他例程调用、临时表、分布式事务、命名保存点、返回整数状态的 `RETURN` 及无法比较的提示和严重错误。会话选项仅接受 `SET NOCOUNT` 和 `SET XACT_ABORT`。能编译的过程仍可能无法测试。
- DM8 只允许一个 `CREATE PROCEDURE`，沿用函数的名称、表达式和系统函数白名单。额外允许直接返回结果的 `SELECT`、`INSERT`（明确列名）、`UPDATE`、`DELETE`、`COMMIT`、`ROLLBACK` 和无值的 `RETURN`。写入目标必须在计划内且源过程也写它。禁止跨命名空间访问、其他 DDL、动态执行、授权和自治事务。目录回读仍须证明对象类型、有效性、原文、参数、依赖和沙箱隔离。
- 测试需要实测的语言、过程事务、异常、多结果集、目录状态和重新编译能力。IN OUT 和默认参数分别检查对应能力。当前测试的是普通 `SELECT` 的结果流，未开放 refcursor 输出、表值参数、游标参数或生产源执行。
- 测试库表必须为空，列和主键与盘点一致。拒绝启用的触发器、外键（包括已禁用的外键）、自增列、计算列、行版本、默认值、检查约束、额外唯一索引、行级安全等可能产生未观测行为的表。需要读取定义、执行过程、装载和清空专用夹具表的权限。装载前检查表的 `INSERT` 和 `ALTER` 权限，清空表需要后者。测试库账号不得指向共享数据库。

## 编写用例

过程用第 2 版 YAML。以下为合成示例，表和参数用源名称。测试对象更新库存，立即用 OUTPUT 参数 `affected` 保存本次更新的影响行数，再返回两组结果。

```yaml
format_version: 2
object: dbo.p_adjust
cases:
  - name: update-two
    fixture:
      dbo.Ledger:
        - {id: 1, qty: 2}
        - {id: 2, qty: 3}
      dbo.Events:
        - {code: 1}
        - {code: null}
        - {code: 1}
    call:
      arguments: {delta: 1, affected: null}
    observe:
      out_params: [affected]
      result_sets: [ordered, multiset]
      tables: [dbo.Ledger, dbo.Events]
      rowcount: {out_param: affected}
      error: true
```

| 观察项 | 要求 |
| --- | --- |
| `out_params` | 包含所有 OUTPUT 参数，可写 `true` 或逐个列名。输出参数也要给出初始值，允许 `null`。当前不能省略有默认值的 OUTPUT 参数，因此此类签名无法满足默认值覆盖门禁。未声明输出时可省略。 |
| `result_sets` | 必填，每个结果集指定 `ordered` 或 `multiset`，也可写 `{order: ordered}`。没有结果集时写 `[]`。结果集之间始终按返回顺序比较。 |
| `tables` | 观察全部依赖表，写 `true` 或列出全部表名。未给夹具行的表按空表处理。没有表时可省略。 |
| `rowcount` | 写表时必填。源过程最后一条语句可证明是直接 DML 时用 `true`。有后续语句时，源端紧跟 DML 用 `SET @affected = @@ROWCOUNT`，目标端在对应语句后立即保存 `SQL%ROWCOUNT`，用例指定 `{out_param: affected}`。仅接受可核对的单次直接赋值和整数输出。赋值前存在可能提前返回的路径时无法证明行数。 |
| `error` | 必填。写 `true` 可比较数据库错误。用户抛出的错误须改写为 `{message: 预期片段}`，片段不能为空，两端每次错误消息都必须包含它。 |

每个用例在两端各执行两次。沿用[分支和默认参数门禁](prog.md#覆盖与通过条件)。过程不能屏蔽非确定性观察。只要源或目标读取无法固定的时钟，过程就不能以此取得相等结论。

普通结果集要求列名、顺序和可无损解码的比较类型一致。建议显式写出两端完全相同的别名。整数、布尔、定点、浮点、短文本和二进制只在驱动元数据和取值都符合支持范围时比较。日期时间、LOB 等未证明无损的原生结果列会被拒绝。数值精确比较，不使用容差。每组结果最多 256 列和 100000 行，每次最多 32 个结果集，超限不会截断通过。`multiset` 保留重复行、空集和 NULL。每次正常调用的末尾有一个新生成的投影标记，用于证明驱动没有遗漏后续结果。结果集中途报错导致无法证明完整性时，不会仅凭错误类别放行。

## 事务和夹具

1. 核对已登记的实例、沙箱授权和对象编号。沙箱表用迁移计划的 `SandboxTable` DDL 创建。每轮从空表装载，读回参数和夹具值。先提交合成夹具，再在调用方事务中写入专用标记，因此过程内的回滚不会删除初始夹具。
2. 调用前、调用后和调用方回滚后分别读全表。每张表先独立计数，再扫描全部列，用表迁移相同的 Canonical Value 编码和分桶多重集合摘要比较。行数不一致、读取失败、摘要缺失均不能通过。
3. SQL Server 用会话局部临时表，DM8 用登记在沙箱内、按会话保留行的全局临时表。标记在两次读取中依次为 1、0 表示调用方事务仍打开，为 0、0 表示过程已回滚，为 1、1 表示过程已提交。SQL Server 还检查事务深度和 `XACT_STATE()`。不可提交状态单列，无法确定的嵌套状态拒绝比较。若过程中提交后未恢复调用方的事务深度，SQL Server 可能单独报告 266。这种路径不会视为正常返回。只有在主错误后附带 266 时，才用主错误分类并独立核对事务。
4. 每次执行都恢复空表并重新校验。双端测试遇到 DM8 过程内部提交或持久状态变化，还会在下一次执行前按计划 DDL 重建所有业务夹具表，并重新编译、回读和核对目标对象。第 4 版 `results/test.json` 将过程与触发器观测放在 `effects` 中。`fixture_isolation` 记为 `rebuild`，其余为 `reset`。重建改变物理依赖，其他使用同一张表的工作区会回退并要求重新编译。单侧诊断只清空装载过的表，保留编译和测试证据。中断后发现残留时停止，先检查专用测试库和沙箱，再按清理流程恢复。
5. 错误时也比较事务和两次表状态。`partial_writes` 表示报错后调用方能看到变化或有持久写入，`durable_writes` 表示调用方回滚后内容仍与初始不同。即使两个表最终相同，调用方事务的去向不同也会失败。异常退出没有正常返回的 OUT 值和语句行数，不把缺失值补成零。

比较约束违反、除零、转换失败、用户抛出等类别。用户错误不比较厂商错误编号和整条消息。权限不足、未知类别、歧义错误链、警告、超时或不完整的结果不能作为成功证据。

例如向非空列写入 NULL 时，SQL Server 的 515 和 DM8 的 -6609 都记为 `constraint_violation`。如果一端回滚、另一端仍保留调用方事务，即使没有残留行也会判为 `transaction_differs`。SQL Server 的 547 和 DM8 的检查约束 -6604、外键约束 -6607 也归为约束违反。独立的[错误分类测试](../evidence/programmability/procedures.md#约束错误分类)不改变上文对表结构的限制。

报告不写过程的参数、表行、错误原文或消息片段。敏感工作区隐藏全部过程观察值，包括结果摘要、写入状态和影响行数，仅另记夹具清理方式，不提供差异放行。

## 处置与差异

`dbark prog differences --json` 列出 SQL Server 到 DM8 的第 2 版行为差异目录。目录列出了风险和应验证的行为，不能用来推断某次迁移已经等价。无 `disposition.json` 时默认直接翻译。提供了文件就必须写完整，禁止未知字段和重复键。

```json
{
  "format_version": 2,
  "strategy": "translate",
  "reason": "保留原过程接口",
  "differences": [],
  "testing_strategy": [
    {
      "risk": "multiple_result_sets",
      "plan": "分别确认按序返回、重复行、空集和 NULL",
      "cases": ["update-two"]
    }
  ]
}
```

策略可选 `translate`、`reimplement`、`replace_with_builtin`、`move_to_app` 或 `exclude`。前三项仍要完成全部代码检查。后两项只能提议排除，`move_to_app` 还必须有 `destination`。它们不会通过 SQL 门禁，须由人另行运行 `prog exclude`，并在移交应用时指定 `--move-to-app`。

一次可申请的差异仅限一个用例中一个稳定的标量返回值、一个 OUT 值或一个结果集的内容。结果集个数、列、行数、表状态、事务、异常、超时和多项差异都不能放行。先运行双端测试，使用失败用例 `difference.observation` 和 `difference.difference_hash` 填写 `differences` 的条目。

| 字段 | 内容 |
| --- | --- |
| `id` | 目录编号，例如 `integer_division`。新发现的行为写 `novel` 并增加 `description`。审阅包会突出提示目录外的新差异。 |
| `reason`、`impact` | 解释为何接受、具体影响哪些调用者或功能，不要写凭据和业务值。 |
| `case`、`observation` | 确切用例名和观察项。`return`、`out_params.1`、`result_sets.1` 中编号从 1 开始。每个用例最多一项。 |
| `difference_hash` | 当前双端实测结果返回的 64 位十六进制摘要，绑定用例、两端定义、观察结果、目录和比较规则。 |

## 逐项确认

1. 变更处置文件会使原证据失效。重新运行 `prog compile` 和 `prog test`，确认失败用例的差异与提议完全一致。代理先释放领取的工作区。审批人应在受保护的本地工作区审阅提议、影响范围和测试报告。
2. 人在终端执行下列对应命令，每次只确认一项。普通确认需输入完整限定名。不能用 `--yes`、代理令牌或管道替代。确认时会重新读取输入，过程中发生变化的提议不能通过。
3. 重新运行完整测试。只有再次测到同一处、同一摘要的差异，才判为 `equal_under_approved_diff`。已声明但未证实的差异会阻止通过。未声明的差异仍为 `differ`。

```sh
dbark prog consent dbo.p_adjust --difference update-two --approver DBA --reason '已审阅这一处影响'
dbark prog consent dbo.p_adjust --testing-strategy multiple_result_sets --approver DBA --reason '已核对两组结果的顺序和边界'
```

`manual_only` 可以显式初始化和起草。每个 `context.json` 的 `verdict_reasons` 都需一条测试策略，写明 `risk`、`plan` 和关联的 `cases`，并逐项确认。缺少确认不会伪造测试失败，但报告会列出 `pending_testing_strategies`，不能按 `migrated_verified` 发布。人工决定绑定源定义、译文、上下文、能力档案、测试集、测试库和沙箱登记、处置文件、豁免、比较规则与差异目录版本。内容变化后需重新核对。工作区与审批人使用同一可写系统账号时，文件哈希不能替代身份隔离。

确实无法提供测试时，仅对没有用例、没有测试证据和差异提议、已通过编译的对象开放独立确认。不能把测试失败改列为通过。

```sh
dbark prog consent dbo.p_count --compiled-only --approver DBA --reason '未具备差分测试条件，已单独审阅风险'
```

此处必须输入 `未经差分测试 [dbo].[p_count]`。`prog status --json` 将本页对象的有效决定单列在 `compiled_only_consents`，对象仍为 `compiled`。该列表受对象筛选和 `--limit` 限制。新增用例、修改编译输入或替换编译证据会使决定失效。

## 发布审批的输入

过程通过双端测试且没有待确认的策略时，`prog test --json` 才会返回 `release_conditions`。其中 `verification_mode` 为 `tested`，`catalog_version` 标识目录语义，`approved_difference_ids` 列出实际匹配的差异编号，`item_approval_hashes` 逐项绑定对应的人工决定。两个用例引用同一编号时编号只列一次，但各自需要独立确认。仅编译的路径须显式选择 `compiled_only`，还须核对单独的确认摘要及“未经差分测试”提示。

审阅与发布仍需独立的[审批人和部署人](prog-deploy.md)。单侧诊断、队列的完成状态、`prog consent` 和 `release_conditions` 都不能授权部署。

### 已测试过程

```sh
dbark prog review dbo.p_adjust --json
dbark prog approve dbo.p_adjust --approver DBA --config migration.yaml
```

审阅包在私有工作区的 `results/review.md` 和 `results/review.json`。核对每个行为差异的作用范围、测试策略、逐项决定和覆盖缺口。缺少决定时，普通审阅可列出未决项，验证方式为 `pending`，拒绝签发批准。交互批准时，按提示逐项输入对应的用例名或风险编号，再核对对象名和完整审阅摘要。

使用受限签名文件时，审批人还须从已经独立核对的审阅包中逐项取出 `item_approvals[].approval_hash`。以下示例有一项行为差异和一项测试策略，分别确认。漏项、重复或用另一份决定替换均会失败。

```sh
dbark prog approve dbo.p_adjust --approver DBA --config migration.yaml \
  --signing-key /private/approvals/reviewer.seed \
  --expected-review-hash "$REVIEW_SHA256" \
  --approve-item "$DIFFERENCE_SHA256" --approve-item "$STRATEGY_SHA256"
```

批准会在原测试库和沙箱重跑完整测试，核对结果摘要、目录及每份决定。提交型过程在回放中可能再次重建表。仅在可信回放确实观察到重建、两类物理依赖摘要同时更新、所有其他审批输入和回读均一致时，才允许重新绑定。审批记录同时签署当前证据与 `rebuild` 中的原审阅摘要、原直接及间接依赖摘要。程序计划仍引用人实际核对过的原审阅摘要。其他使用同一组表的对象需重查，不能沿用重建前的授权。

### 仅编译过程

先按上文执行 `prog consent --compiled-only`。须在审阅和发布批准中再次明确选择此路径。

```sh
dbark prog review dbo.p_count --compiled-only --json
dbark prog approve dbo.p_count --compiled-only --approver DBA --config migration.yaml
```

审阅包显示 **未经差分测试**。交互批准必须再次输入该措辞。使用受限签名文件时，仍须指定 `--compiled-only` 和该决定对应的 `--approve-item`。系统只连接沙箱核对登记、代码、编译、实体与依赖，不执行过程，不连接源端，不生成测试报告。`--production-readonly` 不适用于过程，也不能与 `--compiled-only` 组合。

### 切换前

按[打包、部署和中断恢复](prog-deploy.md#打包与部署)执行。部署只创建过程，不调用过程。`prog report` 与独立 `verify.json` 使用相同的 `programmability` 清单。已测试对象须在部署和独立复核都成功后才可列为 `migrated_verified`，并附实际批准的差异编号。仅编译对象的最终状态始终不能升级为 `migrated_verified`，部署及复核完成后另列于 `programmability.compiled_only`。`verified_after_deploy` 表示部署和目录已核实，不代表所有对象都经过差分测试。
