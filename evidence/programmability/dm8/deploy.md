# SQL Server 标量函数审阅和 DM8 部署实测

对应 [#37](https://github.com/whynpc9/dbark/issues/37)。2027-01-02 在 Linux amd64、Go 1.27.4 上运行。操作步骤见[审阅、批准和部署](../../../docs/prog-deploy.md)。

## 组合与复现

| 项目 | 实测值 |
| --- | --- |
| 源和孪生库 | SQL Server 2022，`16.0.4295.3`。在一次性实例上从备份恢复到另一个数据库，实际检查身份和定义 |
| 目标 | DM8 `1-4-6-2024.10.09-244896-20119-ENT`，NORMAL，`COMPATIBLE_MODE=0`，只通过本机 TLS 网关连接 |
| DM8 档案 | [profile.json](profile.json) 的 `db980a09b988714c4f20f97074bd02372462c6338d935d82e06f424900a1d735` |
| 源驱动 | `github.com/microsoft/go-mssqldb` v1.12.0，模块压缩包 SHA-256 `26985297e82b779034c333c55fd76deb4a80addc9d3432f9cfc32bc166536468` |
| 目标驱动 | `gitee.com/chunanyong/dm` v1.8.23，模块压缩包 SHA-256 `2e394c2500561c1525bff6b0d7bfb23666cab08db831a82535d9589bd069c526` |
| 数据协议 | 清单 5，计划 10，封存 6，封存包 1，独立复核 9 |
| 程序协议 | 工作区 4，上下文 3，状态输出 2。审阅、处置、来源、差异目录、批准、计划、运行凭证、部署回执、报告、双侧测试、单侧诊断和样本均为 1 |
| 规则 | `prog_lint_dm8_v3`、`prog_secret_scan_v1`、`prog_difftest_v2` |
| 部署语料 v1 | [真实夹具准备](../../../cmd/dbark/prog_deploy_fixture_test.go)、[代理与批准](../../../cmd/dbark/prog_deploy_approval_test.go)、[逐步强杀及全量复核](../../../cmd/dbark/prog_deploy_dm8_test.go)、[回包丢失及写入前复核](../../../cmd/dbark/prog_deploy_reply_test.go) |

```sh
make integration-prog-deploy
# 另测由旧版工具签发首次全量校验结果的运行
DBARK_VERIFY_V8_ROOT=/path/to/previous-build make integration-prog-deploy
```

目标调用带 `dm8` 的实际 CLI，故障用例额外编入 `dbarkfaults`。所有源端、孪生库、沙箱、见证账号、迁移账号和授权只存在于 `internal/testkit` 启动的一次性本地夹具中。程序通过 CLI 交互，测试脚本只在这个夹具中模拟审批人输入和临时签名。脚本化代理只有孪生库和沙箱两侧的测试凭据。以下结果只披露测试名称、状态、摘要和数量，不保存审批种子、测试数据、驱动错误正文或含源码的工作区。

## 现场观察

### 两个有依赖关系的函数

差分规则升级为 `prog_difftest_v2` 后，以当前工具和提交 `94e5b9e` 构建的旧工具分别签发首次数据全量校验报告，重跑了下列端到端部署与恢复检查。另运行 `TestApprovalRequiresFreshGatesAfterChange/test_dependencies`，确认间接依赖记录变化会撤销原批准，恢复输入也不会恢复批准。

`TestDeployProgramsSQLServerDM8` 从 `prog inspect` 起步。数据计划保留一张表，五个程序对象分别经数据计划排除。程序侧两个函数通过审阅批准，一个过程移到应用，一个过程明确排除，一个受阻。部署次序与对象编号排序相反，先部署被调用函数。两个函数在实际目标目录均为 `VALID`。测试通过原生 SQL 调用并检查返回结果，同时联查 `MIGRATION_JOBS`、`DDL_STEPS` 和 `DBA_OBJECTS`，验证每条完成记录属于本次数据运行且实体编号没有变化。

| 故障点 | 次数 | 进程退出后观察及续跑结果 |
| --- | ---: | --- |
| `before_prog_pending` | 1 | 已有私有凭证，目标仍为首次完整校验后的就绪状态。普通 `verify` 退出 3，原计划仍能登记 |
| `after_prog_pending` | 1 | 目标已转为 `VERIFYING`，两个 `PENDING` 一起提交。普通 `verify` 退出 3 |
| `before_prog_create_<id>` | 2 | 逐函数强杀，步骤为 `INTENT`，目标无该函数 |
| `after_prog_create_<id>` | 2 | 函数存在且有效，仍为 `INTENT`，没有登记实体编号。用测试方的表单独保存首次观察到的编号 |
| `after_prog_publish_<id>` | 2 | 步骤变为 `EXPECTED`，原生 SQL 确认账本登记首次编号，再次执行未创建新实体 |

八处中断均由操作系统终止实际进程。运行后移走整个程序工作区，再做数据运行独立 `verify` 和 `cleanup --dry-run --include-verify-details`，均成功。恢复工作区后再次部署同一计划，两个函数的实体编号仍未变化。队列中两个对象为 `done`，两个为 `excluded`。`verify.json` 的 `programmability` 列出两个 `migrated_verified` 及其余三种处置，程序报告与部署计划一致。

首次数据全量校验分别用当前版本和前一版的 `bin/dbark` 执行。旧版工具使用相同的配置、数据计划和封存格式，生成版本 8 的报告与受保护的校验详情，二者均无程序结论。新版部署在以上两种起点都通过首次准入和八处中断恢复，重新独立复核后才签发带程序清单的版本 9 报告。复测旧版时，把 `DBARK_VERIFY_V8_ROOT` 指向可信的旧版构建目录，须包含启用 `dm8` 的 `bin/dbark`。

- 只装载数据、没有创建权限、开放写入，或向其他账号授予表更新、读取或函数执行权限时，部署退出 3。
- 非交互批准、`--yes`、不完整签名参数和错误的人工回答退出 2。无操作员密钥的终端、未信任的签名人、文件权限不符、审阅后修改文件和预期摘要不符均不能签发或采信批准。
- 等待确认时另一条命令可以取得独占锁，确认期间改写审阅包会被拒绝。自报来源内容改变或不合格式不改变审批摘要。删除用例使批准失效，重新编译、测试和逐项豁免后，审阅包仍列出未覆盖分支。
- 在完整测试前运行 `--side source`，状态仍为 `compiled`，审阅包没有双侧测试摘要。两种方式批准后分别运行单侧诊断，原始 `results/test.json`、证据和批准记录均仍有效。
- 用夹具中一张表的合成行测试受限样本流程。分别检查 Markdown 和 JSON 中的 `source_twin`、敏感标记、批准摘要和扫描局限。两种审阅材料都没有样本内容、密文路径、样本批准理由、测试用例正文或返回值。另一个用例在函数注释中放入模拟凭据，审阅材料指出风险，省略命中原文。
- 登记前已有外来同名函数，或在 `INTENT` 后放入同名函数，均报告 `conflicting`，退出 7。原生调用确认外来函数未被替换。篡改账本预期摘要也在执行 DDL 前退出 7。
- 写入意图后撤销创建权限，目录回读为 `absent`，退出 4。恢复权限后能用原计划继续。
- `after_prog_install` 改写一个已装载的非键值，行数保持不变。部署退出 7，目标和本地记录均未回到就绪状态。再次部署退出 3。

### 离线运行、回包丢失与同名替换

`TestDeployProgramsLostReply` 使用独立封存包。部署环境不提供源库、孪生库和沙箱凭据。改变已批准译文后拒绝部署，恢复旧文件仍须重新走检查和批准流程。测试方在 `before_prog_send_<id>` 启用网络故障代理，实际丢弃服务器创建结果，命令退出 5。原生 SQL 观察到函数已创建，账本仍为 `INTENT`。重跑后登记同一实体编号并通过独立封存包扫描，`source_proof` 为 `sealed_independent_scan`。修改 `programs.enc` 后，部署和独立复核都退出 7。替换已登记函数后两者同样退出 7，目标和报告保持非就绪，外来函数仍在。

### 批准时再次访问沙箱，发送前再次读取译文

`TestDeployProgramsChangedAfterIntent` 在通过双侧测试后加入未登记的沙箱对象。即使已有通过的测试报告，批准仍退出 3。移走外来对象后正常批准和打包，再在 `before_prog_create_<id>` 暂停，给已批准文件追加一个换行。继续执行退出 7。原生 SQL 确认账本仍为 `INTENT`，未创建函数。恢复原字节后状态仍为 `drafting`，原部署不能继续。

## 证据边界

测试没有在共享或生产数据库上实施批准、部署或故障注入。这里只验证 SQL Server 标量函数和指定 DM8 组合。未实测跨主机的孪生库、其他操作系统上的运行时行为、其他数据库组合或应用切换。`migrated_verified` 仅说明通过获批用例和声明的覆盖要求，并且目标目录和数据复核通过。其他路径、权限模型和应用语义仍需独立验收。
