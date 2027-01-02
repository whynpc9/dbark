# 可编程对象盲测

这套基准分开回答两个问题。参考端用手算期望和故意写错的译文检查门禁。盲测端由独立的真实 Agent 加载随包技能，自己写 SQL 和用例，封卷后再用隐藏套件复核。前者不能当作后者的成绩，两者都不授予发布、部署或生产访问权。

## 当前入口

[SQL Server → DM8 语料](tsql-to-dm8/manifest.json)按函数、过程、触发器各分易、中、难三级。所有业务设定、对象名、参数、行和数值均为手写合成数据，不来自客户库。每题独立建模，私有参考答案与期望在参评前固定。结果见[本线路证据](../../evidence/programmability/benchmarks/tsql-to-dm8/README.md)。其他线路不继承此处的结论。

准备与提交对应的干净源码、Go 模块、Python 3、Docker 和本机已有的两份测试镜像。仅在授权的隔离机使用 `internal/testkit`，沙箱、源端孪生库和两个数据库的随机账号仅存在于本次回环夹具。使用下面的命令时替换为全新的绝对路径，父目录须已存在。一次只跑一组。`ctxferry exec` 内设置开关，禁止继承共享数据库地址、现场口令或发行版二进制路径。

```sh
ctxferry exec sh -c '
  unset DBARK_DM_URL DBARK_DM_PASSWORD DBARK_KB_URL DBARK_KB_PASSWORD DBARK_RELEASE_BIN
  umask 077
  exec make integration-prog-benchmark BENCH_MODE=reference BENCH_DIR=/tmp/dbark-reference-01
'
```

同一命令换用下表的模式和路径。参考端可省略 `BENCH_DIR`，此时结果仅在临时目录存在。检查测试确实执行了 `TestSkillBenchmarkSQLServerDM8`，不能把跳过当通过。

| BENCH_MODE | 路径 | 操作与工件 |
| --- | --- | --- |
| `reference` | 新目录 | 从可信语料装载源定义和表结构。用真实 CLI 编译、测试并独立复核参考实现，逐个替换成错误译文再跑，写 `reference.json`。 |
| `prepare` | 另一个新目录 | 用 CLI 盘点、分诊并生成工作区。核对档案、脱敏和版本后写 `input/`、`session.json` 和空的 `submissions/`。不会生成答案或观察员记录。 |
| `feedback` | 此次 prepare 的目录 | 只跑参评者自己的用例。冻结各轮文件摘要，输出 `feedback-<摘要>.json`。可追加完整新轮后再次运行。 |
| `score` | 同一目录 | 参评结束后读取独立记录，逐轮重跑并对所有到过 `tested` 的草稿执行隐藏复核，独占写入 `score.json`。 |

每次重建临时夹具。固定源码提交、二进制、协议、档案、语料、技能和输入投影。构建使用 `-buildvcs=false`，所以记录受控工作树的实际提交和修改状态、可执行文件 SHA-256、`dbark version --verbose` 的实际版本及协议。`dev` 表示开发构建，`release_version` 来自发布脚本及技能版本校验。工作树或身份漂移、来源不清、许可不符、取证失败即停止，禁止重写历史。技能、知识卡、语料或规则重大变更后使用新目录和新参评会话。

新构建分别核对 `prog_test` 的报告格式和 `prog_difftest_rules` 的判定规则版本。报告格式相同也可能得到不同结论。旧收据若缺少独立的规则版本字段，只按当时的 `comparison_rules` 解读，不能拿新规则重算后覆盖旧结果。

## 交给 Agent 的内容

1. 由协调人先审查 `input/`。只将这棵树的内容交给没有历史上下文的独立会话。使用独立系统身份、隔离文件系统或纯文本通道。采用纯文本时，工具调用只允许回读指定的公开消息，协调人逐项核对访问记录。禁止访问宿主的仓库、版本历史、网络、可信目录、上轮对话、环境变量或数据库。权限位挡不住同一用户，指令本身也不能隔离文件。说明中应列明核查范围，工具记录无法证明操作系统级封禁。
2. 参评者从 `TASK.md` 和 `skills/dbark-prog/SKILL.md` 开始，按需加载其他技能和本线路卡片。每题只有任务说明、源 SQL、上下文和大纲，带独立源函数的触发器题另附该函数的公开材料。禁止把整份工作区或语料交出去。没有向外部 Agent 服务发送内容的步骤。
3. 协调人原样收回纯文本，保留每次修订的完整副本。先验证路径、权限和脱敏，再放入独立的 `submissions/<id>/attempts/001/`，目录 0700，文件 0600。下一轮用 `002` 等连续三位数，最多十轮。不得编辑、删除或调换旧轮。只收 `target.sql`、`tests/*.yaml`、可选 `notes.md`、`provenance.json` 和 `disposition.json`，配对触发器另见下表。没有有效测试不能通过。不接收命令、压缩包、链接、凭据、审批、结果或覆盖声明文件。协调人提供修复建议、编写或修改答案算人工介入，机械搬运和转发公开诊断不算。
4. 只把本次 `feedback-*.json` 中的公开诊断转给参评者。`own_case_diagnostics` 只给参评者自己套件中的一基序号、原因码、两侧去重的错误类别和事务事件，不给参数、观测值、服务器文本或任何隐藏信号。可信侧运行 `next → lint → compile → test → release`，达到 `tested` 后另取 `review`。允许参评者修 SQL 和补测。已进入比较引擎的案例按语义摘要保留，替换或删减旧案不能取得有效成绩。格式错误可改正后重交。
5. 封卷后协调人独立核实隔离范围、真实 Agent 和技能加载情况，在可信目录创建权限 0600 的 `observer.json`。将 `format_version` 设为 1，填写三个标识 `agent`、`model`、`run`。`isolated` 和 `skills_loaded` 均须为 true，`input_sha256` 与 `session.json` 一致。`human_interventions` 为实际人工介入的任务 id 数组。即使没有也须明确给出空数组。新测量另填 `human_requests`，逐题记录请求人工诊断或接手的任务，没有则给空数组。旧收据缺失时 `human_requested` 为 `null`，不能推作零次请求。三个标识均限制为 1 到 96 个英数字、点、下划线或短横线，以英数字开头。使用脱敏运行编号，不写对话、路径或令牌。自报来源不能替代独立记录。
6. 执行 `score` 后不得向同一参评者透露隐藏结果再收新稿。只发布复核过的脱敏收据及说明，原始草稿、CLI 状态、观察原值、原始错误和传输记录留在隔离环境。无法证明隔离或技能加载时，不产生真实 Agent 成绩。

## 可信端怎样判断

- 所有判断由当前 CLI 执行。核对退出码、状态、源端为 `source_twin`、沙箱登记、当前 SQL 和测试集摘要、每个案例、当前报告版本、差异目录和 `declared` 覆盖。仅编译、单侧诊断、屏蔽观察、待人工决定或带批准差异不能算本基准通过。覆盖是作者声明，不代表运行时插桩。
- 在临时工作区对同一份 SQL 和处置提议换用私有测试集，绝不把参考 SQL 替入 Agent 草稿。核验所有重复调用。标量函数检查返回值、NULL、错误类别和两种目标调用方式。过程核对 OUT、行数、结果集的列与行序、全表多重集合、事务及调用方回滚。源端结果若不符合独立期望，本题不可判定。仅比较有界语料，不声称覆盖所有输入。
- 以整个清单为分母，`reached_tested` 统计曾通过自身用例的任务，`verified_final` 统计最终一轮也通过独立复核的任务，`human_intervention` 统计有人工介入的任务，`human_requested` 独立统计请求接手的任务。列出逐题及总轮数。`intercepted_by_stage_and_reason` 按每轮每种原因记一次，一轮可有多个原因，不混入参考变异。
- 错误等价率按轮次统计。分子为自身用例得到 `tested` 但独立复核不等价的轮次，分母为所有得到 `tested` 且能独立判断的轮次。`unjudged_tested_attempts` 单列。空分母为 `null`。`not_evaluable`、`unsubmitted`、`failed` 分别表示不可评测、未交答卷、未通过。缺题、无法判定、空分母或任一错误等价都不能宣称完整零错误。
- 错误等价即门禁缺陷。保留原始轮次和收据，即使后续修好也不能清零。报告反例，补门禁规则或回归用例，验证失败路径后再做新的独立盲测。禁止改写旧成绩或只改技能。

## 线路共享的 v1 约定

`manifest.json` 包含 `format_version`、`corpus_version`、`route`、`profile_id` 和 `tasks`。各题必填 `id`、`object`、`kind`、`difficulty`。版本 1 对应本交接协议，与 CLI 的标量、过程、触发器用例版本 1、2、3 独立。用例格式适用性由实际构建决定，执行能力须逐线路实测。

在每题目录放 `task.md` 和 `source.sql`，可选可信 `schema.sql`。`reference/target.sql`、`reference/tests/*.yaml` 和手算 `reference/expected.json` 留在可信侧。`mutants/<错误类别>.sql` 每次只替换主译文，`negative/*.yaml` 用于验证用例门禁。表结构不得夹带被测程序。源、目标按可信线路分别确定。

| 线路 | 独立源触发器函数 | 独立目标触发器函数 |
| --- | --- | --- |
| `tsql-to-dm8`、`tsql-to-obmysql` | 无 | 无 |
| `tsql-to-kingbase` | 无 | 必须 |
| `plpgsql-to-dm8`、`plpgsql-to-obmysql` | 必须 | 无 |
| `plpgsql-to-kingbase` | 必须 | 必须 |

- 每个触发器都写 `trigger_table`。PG 源必须有带签名的 `trigger_function`，如 `public.write_log()`，以及 `trigger_function/source.sql`。普通 PG 例程的 `object` 优先使用 `schema + "." + inventory.Object.Name` 的原始目录签名，重载禁止只用显示名。
- 金仓 PG 目标要求 `reference/trigger_function/target.sql` 和每轮的 `trigger_function/target.sql`。`trigger_function/mutants/<错误类别>.sql` 单独替换函数，其余不变。内嵌目标只提交一个 `target.sql`，不能声称函数独立部署。两种源和目标不能相互推断。
- 可信适配器独立解析宿主、触发器和直接函数身份，核对实际依赖边。用例和结果归触发器。须绑定同一轮每个成员的源定义、译文、编译回读、传递依赖、覆盖和触发设置，双侧以真实 DML 联合验证，每题只计一次。至少一条成功语句实测影响多行，多次单行不能替代。禁止直接 SELECT 触发器函数。任一方缺件、换轮、重绑或内容变化均须重测。函数被复用时逐个验证触发器，不传递成绩。

## 接入另一条线路

共用包位于 [internal/testkit/progbench](../../internal/testkit/progbench)。每条线路提供一个可信适配器和独立证据目录，不能直接套用别的线路的错误分类、DML 或物理读回规则。

1. 用 `Load` 检查清单，`Task.Resolve` 将题目绑定到真实目录中的对象和边。`Entry.Name` 必须来自目录的模式与对象名，`Binding` 是实际解析出的对象、宿主和可选函数标识。`Manifest.NeedsTargetFunction` 只根据目标和对象类型判断。
2. 用 `PublicFiles`、`ReleaseSkills`、`Corpus.Challenge` 生成公开输入，`ReadBuild`、`ReadEndpoint` 和 `Session.Prepare` 固定构建与本次交接。保留原始的 `format_version: 1`，语料和预期发生变化时增加 `corpus_version`。
3. 由 `Corpus.Intake` 读取并冻结各轮，按清单顺序对每题调用 `Task.Evaluate`。用本线路的 `Replay` 调用真实 CLI，再用 `Input.Inspect`、`Input.Reviewed` 核对报告和审阅回读。封卷前不给 `Judge` 或参考集。封卷后须用本线路自己的 `Judge` 独立判断 `equal`、`differ` 或 `not_comparable`。`Session.Finish` 分别输出公开反馈或私有收据，`Summary.Complete` 决定本次测量是否完整。
4. 触发器的 `Replay` 应核对当前目录、沙箱登记、触发配置、宿主和逐语句执行凭据，再调用 `Firing.Seal`。`Trial` 是每次复测独立分配的摘要，不能复用其他轮次的成员证明。`MemberProof` 中源侧成员绑定定义摘要，目标侧成员绑定译文与物理回读摘要，两侧都绑定依赖和覆盖。`MaxAffected` 来自一条已由双端实测成功的 DML。将返回摘要填入 `Gate.FiringHash` 才能报告该题通过。密封摘要仅便于核验，不能代替实际校验或人工决定。
