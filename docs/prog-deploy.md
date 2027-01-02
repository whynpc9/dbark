# 审阅、批准和部署函数、过程与 DML 触发器

适用于 [SQL Server → DM8 的程序工作区](prog.md)，对应 [#37](https://github.com/whynpc9/dbark/issues/37)、[#38](https://github.com/whynpc9/dbark/issues/38) 和 [#39](https://github.com/whynpc9/dbark/issues/39)。例子假定在迁移目录下操作，配置为 `migration.yaml`，程序工作区在 `prog/`，数据迁移运行目录在 `run/`。例子中的摘要都要换成自己独立复核的值。

## 分工与前提

- 代理在隔离环境中编写译文和用例，只能取得沙箱和源端测试库凭据。完成双侧测试后运行 `prog release` 交还对象。若采用[生产源只读测试](prog-readonly.md)，代理编译后就交还对象，由操作员批准和执行测试。`done` 表示代理已完成其工作。后面的批准、打包和部署都由人掌握，不能携带 `--claim`。
- 审批人在可信环境中检查工作区和配置，保管签名密钥或用于交互批准的迁移密钥。部署人保管可信公钥指纹、迁移密钥、数据迁移运行目录和最终目标账号。禁止把这些内容挂到代理能访问的位置。**同一系统账号下能读取密钥的代理在技术上可以伪造批准**，也可以操作伪终端。现场须用分开的账号或隔离环境，按需移交工作区。文件锁、摘要和确认提示都不能替代这层隔离。
- 代理环境外仍应按敏感材料保管工作区。可以只用本地模型，也可以由人编写相同的文件，运行相同的检查。所有命令都在本地执行，不需要接入模型服务。
- 盘点和起草可以使用有阻断项的数据计划。本页的普通打包需要能执行的全量计划，每个准备另行部署的程序须先按[数据迁移的逐项排除流程](../evidence/scope/README.md)获得批准，保留计划里的对象编号和目标名。这样数据装载只处理已经核准的表等对象。`prog exclude` 则表示程序本身不迁移，两种排除的作用不同。
- 建议从初始化工作区时就使用最终数据计划。更换计划应重新执行 `prog workspace init`，重新检查、编译、测试、审阅和批准。本页的 `after_full` 阶段不解除表或视图的依赖阻断。建表或建视图前需要的函数请按[前置依赖包流程](prog-prereq.md)处理。仅在[独立审阅数据阶段的延期](prog-triggers.md#先分开两次批准)后，才可先装载触发器的宿主。触发器仍须独立通过多行测试和发布审批。

## 分对象审阅

代理可以写 `disposition.json`。没有这个文件时默认采用 `translate`。重写实现可用 `reimplement`。行为差异目录为 3。新提议使用 2 版格式。策略、影响范围和逐项授权见[过程及行为差异](prog-procedures.md#处置与差异)。

```json
{"format_version":2,"strategy":"translate","reason":"保留原函数行为","differences":[]}
```

`notes.md` 用于说明译法、风险和用例选择。可选的 `provenance.json` 只校验格式。下面是脚本化测试用的来源示例。

```json
{"format_version":1,"agent":"scripted","model":"none","skill_version":"fixture","iterations":1}
```

```sh
dbark prog review dbo.fn_net --json
```

从输出定位对象目录的 `results/review.md` 和 `results/review.json`。逐项核对源端代码、目标名及译文、处置策略、静态检查、编译及目录回读、测试执行侧、用例摘要、覆盖缺口、豁免和风险。`source_side=source_twin` 表示源端在已登记的孪生测试库中执行。`source_side=production_readonly` 表示由操作员在只读生产源执行，须同时核对 `readonly_approval_hash`。只有双侧得出的结果能作为已测试路径的依据，单侧诊断不能代替测试。涉及过程或任何表访问的对象一律不能选择生产源。审阅包不复制用例输入、夹具行、执行返回值或服务端报错原文。需要检查这些内容时，请在受控工作区核对原用例和测试报告。

两份审阅材料都展示源端和目标端疑似凭据的位置、类别与扫描局限。命中时隐藏对应的整段代码，防止多行凭据被部分复制。请在受控目录查阅相应原文件并核对摘要。命中不是泄漏的定论，未命中也不能证明安全。已单独批准样本时，审阅材料会标出敏感工作区、样本模式和批准摘要。不会解密或复制样本文件，也不会将样本审批理由和加密参数写进审阅包。敏感工作区的测试结果摘要沿用双侧报告的去值规则。

来源标为 `self_reported`，格式为 `valid`、`invalid` 或 `absent`。自报信息和说明的文件摘要只供审计，内容及格式都不决定能否批准，不进入 `review_hash`。改动这两个文件后，可以重新生成审阅包供人阅读。直接修改 dbark 生成的审阅包会触发完整性检查。

## 批准一个对象

已测试路径须在审批前保持原沙箱和原测试来源可用。配置和二进制须由操作员提供。CLI 会重新检查静态规则、核对登记的实体及其目录签名，在原两侧重跑测试并比较结果摘要。不会在最终目标运行测试用例。

如果原测试使用生产只读源，下述两种批准方式都须加上 `--production-readonly`，并提供受信配置中的源凭据和工件主密钥。回放会核对原授权签名和摘要、实例及账号、完整定义和用例。授权缺失或已替换、来源不匹配、当前定义或审批输入变化时拒绝执行。原测试使用孪生库时不得添加此选项。只读测试授权和部署批准分别签署，不能互相代替。

交互方式需要标准输入和提示输出都连接终端，并可取得配置中 `security.encryption_key_env` 指定的迁移密钥。

```sh
dbark prog approve dbo.fn_net --approver reviewer --config migration.yaml
```

按提示逐项确认行为差异、人工测试策略、没有用例的分支和未比较的观察项，再输入源对象完整限定名与审阅摘要。等待确认期间不持有对象或沙箱锁。收到答复后再次核对审阅包。交互记录标为 `tty`，用从迁移密钥和本次程序运行编号派生的独立密钥签名。密钥缺失、名称不符或摘要改变时不签发批准。`--yes` 无效。

签名方式可以在没有终端的受控审批环境中运行。只接受受限文件中的 Ed25519 种子，须同时提供审批人已经复核的 `review_hash`。

```sh
dbark prog approve dbo.fn_total --approver reviewer \
  --signing-key /private/approvals/reviewer.seed \
  --expected-review-hash "$REVIEW_SHA256" --json
```

文件放在整个 `prog/` 树之外，使用规范绝对路径。Unix 上使用私有目录和权限 `0400` 或 `0600` 的普通文件，不能有符号链接或额外硬链接。文件为 32 字节种子的标准 Base64，可带一个行尾。CLI 只输出公钥指纹 `signer_sha256`。部署人从独立可信渠道取得审批人原始 32 字节公钥的 SHA-256 小写十六进制指纹，不从待批准的工作区自动采信公钥。签名记录标为 `ed25519`。

存在逐项决定时，签名命令还须重复指定 `--approve-item 摘要`，对应审阅包 `item_approvals` 中逐条独立核对的决定。未给、重复或多给的决定都会被拒绝。`manual_only` 要以 `migrated_verified` 结束，须为每个分诊风险批准测试策略并重跑全部用例。只有用例再次观察到完全一致的已批差异，结果才是 `equal_under_approved_diff`。

函数和过程未提供用例且没有测试证据、豁免和例外提议时，可走[仅编译审批](prog-procedures.md#仅编译过程)。先由人单独确认“未经差分测试”，再给 `review` 和 `approve` 都加 `--compiled-only`。系统只复核沙箱中的真实对象，不运行测试。无法用此选项把失败或缺证据的测试改为通过。禁止与 `--production-readonly` 同用。

批准记录在 `results/approve.json`，包含审批人、时间、方式、签名、公钥、批准的差异清单，以及下列输入。

| 输入 | 核对内容 |
| --- | --- |
| `source_def_hash`、`target_sql_hash`、`disposition_hash` | 源定义、目标文件原始字节、处置文件或默认策略 |
| `verification_mode`、`warning`、`approved_differences`、`item_approval_hashes` | 路径、未经测试提示、实际差异编号和每项人工决定 |
| `test_suite_hash`、`test_result_hash` | 整个用例目录、双侧测试结果。仅编译路径两项都须为空 |
| `rebuild` | 仅在提交触发的沙箱表重建使实体编号变化时出现。同时签署原审阅摘要、原物理依赖以及当前重新核对过的证据 |
| `context_version`、`context_hash`、`catalog_version`、`capability_profile_hash` | 上下文版本和内容、差异目录版本、目标能力档案 |
| `stable_id`、`prog_run_id`、`plan_hash`、`object_digest`、`evidence_hash` | 对象、工作区运行、数据计划、定义属性及大纲、检查规则、沙箱登记、测试执行侧及对应登记或只读授权、依赖、回读及豁免 |

`prog status` 按当前文件在内存中推导状态。已批准输入改变时退回 `drafting`，写入命令确认变化后清除已有各环节的依据。此时把文件改回去也不能恢复批准。受保护文件直接被改写时退出 7。源定义变化需要重新盘点、分诊和初始化工作区。未被任何命令观察到又被还原的临时改动没有历史记录，实际执行的仍须是已经批准的字节。

## 打包与部署

```sh
dbark prog bundle --trusted-signer "$REVIEWER_PUB_SHA256" --json
```

只用交互批准时省略 `--trusted-signer`。有多位签名人时逐个重复提供。核对 `prog/prog-plan.json` 后独立保存 `prog_plan_hash`。包按 `stable_id` 排列对象和部署单元，先安排非触发器的所有依赖层，同层先函数后过程，同类按稳定编号排序。最后按触发器之间的依赖部署，下游先于上游。非触发器依赖晚期触发器时拒绝部署。没有已批准单元、依赖未批准、已测试对象依赖仅编译对象、依赖成环、映射冲突或签名不可信都会阻断。包内有批准摘要和预期目录摘要，不携带可执行 SQL、用例、真实样本、密钥或代理说明。部署时仍需要完整的工作区。

首次部署前，数据运行须通过 `dbark verify` 的 `full` 独立核对并达到 `READY_FOR_CUTOVER`。保持源冻结或使用同一封存包。目标为本次数据运行专用的 DM8 命名空间，部署函数和过程需有 `CREATE PROCEDURE` 权限，部署触发器需有 `CREATE TRIGGER` 权限。应用连接、授权和业务写入都应保持关闭。工具检查目标身份、当前模式及所属账号、运行归属、对象授权和已装载行的写入事务。它无法代替现场对高权限账号及外部连接的管控。

```sh
dbark prog deploy --run-dir run --config migration.yaml \
  --expected-prog-plan-hash "$PROG_PLAN_SHA256" \
  --trusted-signer "$REVIEWER_PUB_SHA256" \
  --plan plan/plan.json --capture capture.json --freeze-evidence freeze.json
dbark prog status --json
dbark prog report --json
```

使用封存包时，在 `prog deploy` 中将 `--plan`、`--capture` 和 `--freeze-evidence` 一起换成 `--package 目录`。首次登记后同一数据运行只能继续同一份程序计划。所有待部署的对象应先完成批准，再登记最终的包。不要在恢复期间重编译、修改工作区、更换签名或清理沙箱。

部署会再次核对批准、用例、依赖和数据计划。发出每个 DDL 前重读对应的 `target.sql`，只允许与批准类型一致的普通 `CREATE FUNCTION`、`CREATE PROCEDURE` 或 `CREATE TRIGGER`。CLI 在程序名之后插入本次运行专有的随机注释，以便在回包丢失后核实归属。不会覆盖、删除或接管同名对象。每步都要回读有效性、实体编号、源文本、签名和依赖。触发器还要核对宿主、事件、时机、粒度和启用状态。所有步骤都成功后再次独立检查数据运行的完整结构、范围和全量内容，复核通过才能恢复 `READY_FOR_CUTOVER`。

## 中断后如何继续

保留原始程序工作区、批准文件和整个数据运行目录，特别是受保护的 `run/programs.enc`、`verify.json` 和 `verify-details.enc`。先查目标 `MIGRATION_JOBS` 和 `DDL_STEPS`。进程被终止时本地状态可能落后于目标，不能只根据旧的就绪文件切换。修复可恢复的原因后，使用相同参数重跑 `prog deploy`。普通 `verify` 不执行程序 DDL，登记或创建未完成时会提示先续跑部署。

1. 在保存私有凭证后，目标在同一事务中撤销就绪状态并为全部单元登记 `PENDING`。此事务前中断，原始完整数据校验仍是准入依据。
2. 执行前写 `INTENT`。回读发现对象不存在时允许尝试创建。执行后仍为 `absent` 则停止并退出 4，检查权限和环境后再继续。
3. 回读为 `expected` 才写 `EXPECTED` 和物理编号并继续下一步。若创建已生效但回包丢失，先核对标记和完整目录，再补登记原实体。已登记对象消失或被替换时停止。
4. 同名外来对象或内容、身份不符为 `conflicting`，退出 7。不要删除、改名或覆盖现有对象来强行续跑。应由 DBA 查明归属，必要时在新的隔离命名空间重新开始。
5. 不确定目标结果或会话归属为 `unknown`，退出 5。先恢复连接、确认原控制器已经退出，再用原命令核对账本及目录。写入开放、未完成的前置条件或没有可信准入依据时退出 3，独立核对发现差异时退出 6，身份或写入证据不符时退出 7。参数和确认错误退出 2。

## 切换前核对

`prog status` 和 `prog/prog-report.json` 反映当前工作区和最近一次部署观察，便于查找未处理的对象。它们离线运行，不能证明目标后来没有改变。独立的 `dbark verify` 可脱离程序工作区，使用受保护的运行凭证再次核对目标。数据运行的 `verify.json` 和 `prog-report.json` 都有 `programmability.objects`，按对象列出 `final_status`、`approved_differences` 和 `pending`。已批准项同时列出 `verification_mode` 和 `catalog_version`。`programmability.compiled_only` 单列部署后已复核的仅编译对象和“未经差分测试”提示。

| 最终状态 | 解释 |
| --- | --- |
| `migrated_verified` | 通过已批准的用例及声明覆盖要求，部署和部署后全量复核成功。没有证明任意输入都等价 |
| `compiled_only` | 未经差分测试。已单独批准，部署和目录复核成功，仍须由现场负责人确认行为风险 |
| `moved_to_app` | 已有人批准转交应用实现，仍须核实接手和交付情况 |
| `excluded_approved` | 已有人批准不迁移该程序 |
| `blocked` | 未完成批准、部署或复核，或超出支持范围，原因见 `pending` |

只有数据运行就绪、验证依据有效并且逐项处置完切换清单，才能由现场负责人决定切换。程序权限、应用行为与业务验收须单独检查。部署时不执行过程调用或触发器测试 DML。[前置依赖包](prog-prereq.md)只接受经双侧差分测试并获批的函数，`compiled_only` 不能解除调用阻断。实测环境和恢复记录见[函数部署证据](../evidence/programmability/dm8/deploy.md)、[过程部署证据](../evidence/programmability/procedures.md)和[触发器证据](../evidence/programmability/triggers.md)。
