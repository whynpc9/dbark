# SQL Server 到 DM8 的存储过程验证记录

2027-01-02，在 Linux amd64、Go 1.27.4、`CGO_ENABLED=0` 下运行 [#38](https://github.com/whynpc9/dbark/issues/38) 的[过程测试](../../cmd/dbark/prog_procedure_dm8_test.go)。使用 [SQL Server 夹具](../../internal/testkit/database.go)和 [DM8 夹具](../../internal/testkit/dm8.go)启动本地临时实例，SQL Server 2022 CU27 与 DM8 rev244896，驱动为 `go-mssqldb v1.12.0` 和 `dm v1.8.23`。DM8 采用[已有实测档案](dm8/profile.json)对应的原生模式。盘点库和从它恢复的测试库都是同一临时容器内的合成数据库。过程调用只在测试库和独立沙箱中进行。

```sh
ctxferry exec env CGO_ENABLED=0 GOFLAGS='-p=1 -parallel=1' make integration-prog-procedures
```

本轮 `TestProcedureSQLServerDM8` 的 20 个子测试全部通过，未跳过。测试用脚本代理运行独立 CLI 进程。人工确认路径使用 Linux 伪终端和合成审批身份，不代表生产审批。校验输出中不包含夹具值、口令、错误消息和提议中的私有文本。

## 正向和拒绝检查

| 子测试 | 实际检查 |
| --- | --- |
| `dbo.p_adjust` | 两个 IN OUT 参数，紧跟更新取行数。第一组结果按序，第二组按多重集合，含重复行、NULL 和空集。读取主键表和无键表的全部列。 |
| `dbo.p_failure` | 成功路径和回滚后抛错路径。两端用户错误编号不同，只检查类别和指定片段。 |
| `dbo.p_commit` | 持久写入和零行提交都识别为提交。沙箱逐次按计划重建，编译证据指向新依赖。 |
| `dbo.p_count` | 首次使用已重建的共享依赖时拒绝原编译证据。重新编译后，核对零行和多行更新。 |
| `classified-errors`、`constraint` | 真实除零、类型转换失败和主键冲突。核对两端类别和事务状态。 |
| `review` | 拒绝未知目录编号、代理自行声明、非终端确认和错误输入。仅接受通过人工确认的一个 OUT 观察项，再单独确认多结果集测试策略。缺任一决定都不返回发布条件，两项齐全后必须给出目录版本、差异编号和两份不同的确认摘要。修改提议后两项旧决定均失效。 |
| `compiled-only` | 代理领取期间不能确认。仅输入全名不会通过，须额外输入“未经差分测试”。状态单列决定，增加用例后不再显示，实测失败后不能改走该路径。 |
| `twin-guard` | 测试库表非空或有触发器时拒绝调用，保留原有数据。 |

四个正向过程各自重复整套测试并核对相同结果哈希，再分别执行 `--side source` 和 `--side target`。诊断前后双端报告和证据完全相同。同时核对调用前、调用后和调用方回滚后三份全表摘要。测试结束前独立检查 SQL Server 与 DM8 两张业务夹具表都为空。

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

## 回归

同样用本地临时实例串行执行 `make integration-prog` 和 `make integration-prog-test`。前者 16 项顶层检查通过，含隐私、并发领取、沙箱权限和进程中断恢复。队列中的四个函数和一个过程共享夹具，核对七个沙箱对象的数量。后者 3 项通过，含[标量函数变异语料](../../cmd/dbark/prog_corpus_test.go)、错误路径、单侧诊断和测试库无残留。

比较规则为 `prog_difftest_v3`，目录为 `sqlserver_dm8` 第 1 版。测试只覆盖[已列出的子集](../../docs/prog-procedures.md#适用范围)。没有使用真实数据、外部服务、生产库、外部文件或网络访问能力做验证。最终发布审批、部署和切换结果依赖 #37，不在本记录的实测范围内。
