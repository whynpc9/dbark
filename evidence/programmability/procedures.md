# SQL Server 到 DM8 的存储过程验证记录

2027-01-02，在 Linux amd64、Go 1.27.4、`CGO_ENABLED=0` 下运行 [#38](https://github.com/whynpc9/dbark/issues/38) 的[过程测试](../../cmd/dbark/prog_procedure_dm8_test.go)。使用 [SQL Server 夹具](../../internal/testkit/database.go)和 [DM8 夹具](../../internal/testkit/dm8.go)启动本地临时实例，SQL Server 2022 CU27 与 DM8 rev244896，驱动为 `go-mssqldb v1.12.0` 和 `dm v1.8.23`。DM8 采用[已有实测档案](dm8/profile.json)对应的原生模式。盘点库和从它恢复的测试库都是同一临时容器内的合成数据库。过程调用只在测试库和独立沙箱中进行。另有一项仅编译部署验证，完全没有建立测试库。

```sh
ctxferry exec env CGO_ENABLED=0 GOFLAGS='-p=1 -parallel=1' make integration-prog-procedures
```

四项顶层检查均通过，未跳过。`TestProcedureSQLServerDM8` 有 22 个子测试，[DM8 驱动分类](../../internal/target/dm8/program_constraints_test.go)有 9 个子测试。测试用脚本代理运行独立 CLI 进程。人工确认路径使用 Linux 伪终端和合成审批身份，不代表生产审批。检查普通命令输出，确认不包含夹具值、口令、错误消息和提议中的私有文本。

## 正向和拒绝检查

| 子测试 | 实际检查 |
| --- | --- |
| `dbo.p_adjust` | 两个 IN OUT 参数，紧跟更新取行数。第一组结果按序，第二组按多重集合，含重复行、NULL 和空集。读取主键表和无键表的全部列。 |
| `result-order` | 把第二组结果按相反顺序返回。多重集合比较通过，只把声明改成按序比较就因 `result_sets_differ` 失败。空集仍相等。 |
| `dbo.p_failure` | 成功路径和回滚后抛错路径。两端用户错误编号不同，只检查类别和指定片段。 |
| `dbo.p_commit` | 持久写入和零行提交都识别为提交。沙箱逐次按计划重建，编译证据指向新依赖。 |
| `dbo.p_count` | 首次使用已重建的共享依赖时拒绝原编译证据。重新编译后，核对零行和多行更新。 |
| `classified-errors`、`constraint` | 真实除零、类型转换失败和主键冲突。核对两端类别和事务状态。 |
| `not-null` | SQL Server 515 与 DM8 -6609 都为 `constraint_violation`，两端表内容均无变化。源端回滚而目标端事务保持 `open` 时，结果为 `differ`，原因为 `transaction_differs`，退出 6，且不能申请行为差异。目标端显式回滚后重抛，双方 `rolled_back` 才通过。 |
| `review` | 拒绝未知目录编号、代理自行声明、非终端确认和错误输入。仅接受通过人工确认的一个 OUT 观察项，再单独确认多结果集测试策略。缺任一决定都不返回发布条件，两项齐全后必须给出目录版本、差异编号和两份不同的确认摘要。修改提议后两项旧决定均失效。 |
| `compiled-only` | 代理领取期间不能确认。仅输入全名不会通过，须额外输入“未经差分测试”。状态单列决定，增加用例后不再显示，实测失败后不能改走该路径。 |
| `twin-guard` | 测试库表非空或有触发器时拒绝调用，保留原有数据。 |

四个正向过程各自重复整套测试并核对相同结果哈希，再分别执行 `--side source` 和 `--side target`。诊断前后双端报告和证据完全相同。按用例独立核对零行、单行和多行的实际影响行数，异常未返回行数和 OUT。还核对调用前、调用后和调用方回滚后三份全表摘要。测试结束前独立检查 SQL Server 与 DM8 两张业务夹具表都为空。

## 约束错误分类

`TestProgramConstraintCodesDM8` 在独立 DM8 沙箱中执行下列九种写入，每种先直接执行，再通过存储过程执行。18 次都得到预期编号和 `constraint_violation`，未保留错误原文。每次失败后都检查父表和子表，原始记录未变。

| DM8 场景 | 实测编号 | SQL Server 对照单测 |
| --- | --- | --- |
| 主键冲突、唯一约束冲突 | -6602 | 2627、2601 |
| 向非空列插入或更新 NULL | -6609 | 515 |
| 插入或更新时违反检查约束 | -6604 | 547 |
| 插入或更新时引用不存在的父键、删除仍被引用的父行 | -6607 | 547 |

另外实测漏填非空列及处理器回滚重抛均返回 -6609。只按已知编号归类，不按消息文字推断。独立分类测试不改变双端过程执行的表限制，带外键或检查约束的表仍拒绝装载。常规过程报告不保存厂商编号或消息。

## 可编译的错误译文

下列 11 个变异均先通过静态检查和实库目录回读，随后双端测试退出 6，状态保留为 `compiled`，原因为 `test_failed`。所有拒绝都由测试断言核对。

| 变异 | 门禁原因 |
| --- | --- |
| `swallow` 吞掉异常 | `target_raised_no_error` |
| `changed-category` 用户错误变成除零 | `error_differs` |
| `changed-message` 缺少指定片段 | `error_message_differs` |
| `partial-commit` 把回滚改成提交 | `partial_writes_differ`，且必须记录已提交、部分写入、持久写入和重建 |
| `first-result-only` 少第二组结果 | `result_set_count_differs` |
| `reverse-ordered` 逆序返回 | `result_sets_differ` |
| `drop-duplicate` 丢失重复行 | `result_sets_differ` |
| `wrong-output` 改错一个输出值 | `out_params_differ` |
| `later-rowcount` 读取后续语句的行数 | `rowcount_differs` |
| `wrong-rowcount` 表内容相同、命中行数不同 | `rowcount_differs` |
| `wrong-final-state` 行数相同、表内容不同 | `table_state_differs` |

## 审批、部署与独立复核

[混合部署](../../cmd/dbark/prog_procedure_release_test.go)在同一份数据计划中使用四张表、一个函数和四个过程。以受限签名文件逐项批准，并检查下列路径。

| 检查 | 实际结果 |
| --- | --- |
| [已知差异](../../cmd/dbark/prog_procedure_difference_test.go) | 正、负整数除法各有一处 OUT 差异，另一个用例相等。只确认其中一个后，另一项仍为 `differ`，测试退出 6。全部确认并重新实测后，两项为 `equal_under_approved_diff`。计划保留两个独立决定摘要，`integer_division` 编号只列一次。 |
| `manual_only` | 多结果集过程只批准 `novel` 差异时，状态列出待处理策略并转人工，审阅标为 `pending`，不能批准。补齐策略并复测后，审阅同时绑定行为差异和策略。签发时少一个 `--approve-item` 仍失败。 |
| 事务与重建 | 审批回放再次执行提交型过程，重建其专属夹具表。原审阅摘要、原依赖摘要与新证据一起签署，测试结果摘要不变。单元测试另行拒绝回放时混入其他变化。 |
| `compiled_only` | 未取得单独确认、未显式指定 `--compiled-only`、漏签决定、试图同时选择生产只读、交互时只输入名称都不能通过。审阅、批准、打包及部署都提示“未经差分测试”。依赖的函数未批准时不能打包，批准后先部署函数。 |
| 中断恢复 | 每个过程在实际创建后、登记物理编号前各中断一次。此时目标端有有效过程，账本仍为 `INTENT`，独立复核不就绪。续跑后四个过程均按物理编号回读，账本为 `EXPECTED`。 |
| 切换清单 | 三个已测试过程达到 `migrated_verified`。仅编译过程保留 `compiled_only`，在清单单列并带警示。`prog report`、发布的 `verify.json` 与移走程序工作区后的独立全量复核产生相同的程序清单，四张表均匹配。 |

同文件的 `TestDeployProgramsUntestedWithoutTwin` 单独验证没有测试库登记的场景。批准进程不具备源端、目标数据端或测试库凭据。操作者须先在终端输入警示和完整对象名，再在发布审批时分别确认警示、对象名和审阅摘要。目标对象一经调用就会清空夹具表。部署后独立核对表数据和过程目录，证实数据完好、未生成测试报告、最终状态仍为 `compiled_only`。补入测试文件后原批准失效。

## 回归

在已合入只读规则 `prog_readonly_v3` 的基线 `428c2b28642e1274d1808502865ab5c13fd270bf` 上，用相同的临时实例约束串行执行下列检查。

| 命令 | 实测 |
| --- | --- |
| `make integration-prog` | 17 项通过。包括盘点、隐私、沙箱权限、单侧诊断、间接测试依赖、领取抢占和中断恢复。队列中的四个函数和一个过程共享夹具，并核对七个沙箱对象。 |
| `make integration-prog-deploy` | 5 项通过。包括上述两项过程部署，以及函数部署、丢失创建回包、登记后目标发生变化的拒绝路径。 |
| `make integration-prog-test` | 3 项通过。包括[标量函数变异语料](../../cmd/dbark/prog_corpus_test.go)、错误路径、单侧诊断、测试库无残留。 |

部署回归由三项增加到五项，每项都启动一对临时实例并串行执行。`go test` 整组时间预算从 12 分钟按相同比例调整到 20 分钟。最后一次五项合计 900.253 秒。单次过程调用仍受 5 秒期限约束，测试和部署门禁没有放宽。

另行运行 `TestReadonlySQLServer` 和 `TestReadonlySQLServerDM8`，两项均通过。只读测试限于已逐对象授权的纯函数。未将过程加入生产只读路径。没有运行 `integration-prog-readonly` 中的 PostgreSQL 部分。

同一工作树通过 `gofmt -l`、`git diff --check`、`go mod tidy -diff`、两种配置的 `go vet`、`make test` 和 `make cross`，以及 `python3 -B scripts/test_release.py` 的 9 项测试。默认和 `TAGS=dm8,oceanbase` 分别通过 47、49 个包的测试，均完成六个平台构建。交叉编译不代表已在其他平台运行数据库测试。

比较规则为 `prog_difftest_v3`，目录为 `sqlserver_dm8` 第 2 版。只覆盖[已列出的子集](../../docs/prog-procedures.md#适用范围)。没有在生产库上运行过程，没有用真实业务数据、外部服务或服务器文件和网络包验证。不对未列出的驱动、数据库模式和过程语法作出结论。
