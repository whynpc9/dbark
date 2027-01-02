# 用生产源的只读连接测试纯函数

`prog test` 默认只在登记的源端测试库和目标沙箱运行。没有测试库时，操作员可以对**单个纯函数和一组确定的用例**签发只读测试授权。每次测试和审批回放都要显式选择生产源。工具不会在两条路径之间自动切换。

当前 CLI 只支持 **SQL Server 标量函数 → DM8**。源数据库必须已经处于 `READ_ONLY` 状态，dbark 不改变数据库的读写模式。没有满足条件的只读源时，仍须准备[独立的源端测试库](prog.md#源端测试库)。PostgreSQL 和内联表值函数的实测范围见[下文](#源端执行器的范围)。

## 使用步骤

沿用[程序工作流](prog.md#操作步骤)的盘点、分诊、工作区和沙箱。可以省略 `programs.twin` 和 `prog twin init`。代理完成译文、合成用例、静态检查和沙箱编译后，用 `prog release` 交还领取。生产只读测试不接受 `--claim`。操作员在受控环境中逐项核对源端及依赖的定义、用例的参数、运行次数和预期负载。测试只使用用例中给出的参数，不读取样本行，不建表、不清表、不写夹具。

操作员使用受信二进制和配置，独立保管源端凭据和 `security.encryption_key_env` 指定的工件主密钥。双侧测试和部署审批复测还需沙箱凭据。不要把源端凭据、审批私钥或主密钥交给代理，也不要从可由代理改写的工作区选择配置。普通孪生测试、离线状态和审阅均不需要这些秘密。

`readonly approve` 和 `test --side source --production-readonly` 可以共用一份仅提供源端凭据的配置。保留 `target.kind`、`target.namespace` 等计划信息，可省略目标凭据及整个 `programs` 段。若提供了其他账号的声明，仍会检查凭据格式。双侧测试和部署复测须恢复沙箱及见证账号的配置，运行时只解析源端与沙箱的凭据。

```sh
dbark prog readonly approve dbo.pure40 --config migration.yaml \
  --approver reviewer --reason "仅核对已审核的合成用例"
dbark prog test dbo.pure40 --config migration.yaml --production-readonly
dbark prog review dbo.pure40
dbark prog approve dbo.pure40 --approver reviewer --config migration.yaml --production-readonly
```

1. `readonly approve` 检查本地证据和源端目录，不调用待测函数。标准输入和提示输出都必须是交互终端。核对显示的对象、实例与账号摘要、定义、依赖、用例、输入摘要和超时，再按提示输入完整名称，例如 `READ ONLY [dbo].[pure40]`。不接受 `--yes` 或领取令牌。省略 `--approver` 时使用当前系统用户名。审批人和原因进入私有授权文件，请勿填写敏感信息。
2. 等待确认时不占用工作区锁。确认后重新加锁、核对相同配置和输入，再次从源端读取当前证据。两次一致才签发 `results/readonly-approval.json`。它只批准本对象发起这组调用，不批准被调函数作为其他测试的入口，也不能代替部署批准。
3. `test` 默认选择 `--side both`。每例在两端各执行两次，沿用原来的差分和覆盖门禁。可用 `--side source --production-readonly` 只诊断源端，结果在 `results/diagnosis_source.json`，不晋级、不覆盖双侧测试证据。与 `--side target` 并用为参数错误，退出 2。
4. 在审阅包的 JSON 和 Markdown 中核对 `source_side` 与 `readonly_approval_hash`。部署审批必须在原来的两端复测。若原报告为 `production_readonly`，即使使用受限签名文件批准部署，也须提供原只读授权、受信工件密钥并显式传入 `--production-readonly`。若原报告为 `source_twin`，不得带此选项。切换来源须重新执行双侧测试并重新审阅。

## 授权和结果

- 授权绑定程序运行、计划、对象编号、源定义、所有可达函数、源实例与登录身份、测试文件及类型化参数、译文和当前工作区门禁输入。即使只改动用例的注释，也需要针对新内容重新授权。先诊断、后编译或补充豁免时，输入改变同样需要重新确认。授权可重复用于完全相同的输入，每次运行每个用例最多调用两次。
- 授权用从工件主密钥和程序运行编号派生的 Ed25519 密钥签署。工作区中的公钥仅供离线检查文件一致性。执行前按受信配置重新派生公钥并核对签名，之后才解析源端凭据。实例、账号、数据库、函数实体或依赖变化也会阻止执行。离线 `status` 和 `review` 无法发现尚未重新读取的源端变化。
- 双侧测试报告 `results/test.json` 将执行侧与原授权文件的 SHA-256 纳入 `test_result_hash`，审阅和部署审批的 `evidence_hash` 同样绑定这两项。更换授权不能复用旧审阅，即使是同一人再次批准相同输入。单独签发只读授权不影响已有孪生测试。批准后的测试依据变化按[批准撤销规则](prog-deploy.md#批准一个对象)处理。
- 生产路径始终标记 `values_withheld`，两端返回值只在内存中比较。结果文件不留明文返回值或驱动错误原文。对可表示的值，按授权、用例、执行侧和观察次序记录 `value_hmac_sha256`，使用与只读授权和部署批准分开的派生密钥。审阅包只展示判定和必要的摘要。源定义、译文、测试输入和审阅包本身仍需按敏感文件保管。
- 没有授权、授权不匹配、证据缺失、无法证明纯度、源端身份错误、保护失效、源调用超时或回滚未确认，均安全退出 7。孪生连接指向生产源时，即使已有只读授权也退出 7。两侧比较不通过仍退出 6。不会自动把失败换成另一侧的成功。

## 源端执行器的范围

每个调用使用独立连接和事务。执行器在发出调用的同一事务中复查身份和整条调用链，只能回滚。当前规则 `prog_readonly_v3` 拒绝不完整指纹、不明特征、无法解析或绑定的引用、循环、表和视图访问、动态 SQL、写入、提权、跨库和外部调用。目录依赖和语法分析必须相符。授权前后及测试前后也要复查。现场须在审批和执行期间冻结相关 DDL、权限及扩展变更，不能依靠客户端目录检查排除并发管理员操作。

### SQL Server 2022

- 允许纯表达式通过 `SET` 或 `SELECT` 给局部变量赋值，包括 `SELECT @y += 1`。赋值语句如果从表或视图取值，仍会被拒绝。
- 入口函数或任意被调函数读取 `@@` 全局变量（如 `@@LOCK_TIMEOUT`、`@@VERSION`）都会在授权前被拒绝。注释和字符串里的同名文本不算读取。
- 仅接受调用者权限的 T-SQL 标量函数和内联表值函数，要求保存定义时开启 `ANSI_NULLS` 和 `QUOTED_IDENTIFIER`。只采信支持的内置类型和列明的内置函数。拒绝 CLR、扩展过程、用户自定义类型和未知内置函数。SQL Server 的[函数限制](https://learn.microsoft.com/en-us/sql/relational-databases/user-defined-functions/create-user-defined-functions-database-engine?view=sql-server-ver16)仍允许某些扩展过程调用，所以单凭对象类型不足以批准。
- 使用专用受限账号，需数据库 `VIEW DEFINITION`、`sys.sql_expression_dependencies` 的 `SELECT` 和读取运行身份所需的目录可见性。标量函数入口要求 `EXECUTE`，内联表值函数入口要求 `SELECT`。拒绝切换登录身份、`sysadmin`、`securityadmin`、`CONTROL SERVER`、`db_owner`、`db_securityadmin` 和数据库级 `CONTROL` 或 `ALTER`。无需夹具写权限。
- [go-mssqldb v1.12.0](https://github.com/microsoft/go-mssqldb/blob/v1.12.0/mssql.go) 不支持通过 `TxOptions.ReadOnly` 创建只读事务。执行器检查当前数据库的 `is_read_only` 和 `DATABASEPROPERTYEX`、活动事务、数据库 GUID 与恢复分支、实际登录身份及对象实体。[数据库读写状态切换需要独占访问](https://learn.microsoft.com/en-us/sql/t-sql/statements/alter-database-transact-sql-set-options?view=sql-server-ver16)。连接意向或普通事务末尾回滚都不能提供这项保护。
- [锁等待](https://learn.microsoft.com/en-us/sql/t-sql/statements/set-lock-timeout-transact-sql?view=sql-server-ver16)限制为 4 秒。每次调用另有 5 秒的驱动取消期限，超时后 [驱动发送取消请求](https://github.com/microsoft/go-mssqldb/blob/v1.12.0/token.go)。断网等情况下不能保证服务端在第 5 秒独立停下，要求服务端硬时限的现场请使用孪生库。
- 源侧执行器实测了单列、恰好一行的内联表值函数，空结果或多行会被拒绝。CLI 尚无表值结果比较和目标端适配。

### PostgreSQL 17

- 已验证独立的源侧执行器。当前 `prog` 尚无 PostgreSQL 全量盘点、工作区与目标适配，不能走上述 CLI 流程。
- 沿用源端身份检查，要求 PostgreSQL 17、UTF-8 和非恢复状态，不接受处于恢复状态的备库。使用原生[只读事务](https://www.postgresql.org/docs/17/sql-set-transaction.html)，检查 `transaction_read_only`、固定的 `pg_catalog` 搜索路径和实际生效的事务局部 [5 秒语句超时](https://www.postgresql.org/docs/17/runtime-config-client.html#GUC-STATEMENT-TIMEOUT)。
- 账号须能读取 `pg_control_system()` 的集群身份，须有模式使用和函数执行权限。拒绝超级用户、可创建角色或数据库、有复制或绕过行安全权限的账号。也拒绝[拥有或能切换到函数所有者权限](https://www.postgresql.org/docs/17/functions-info.html)的账号及可在该模式创建对象的账号。
- 仅接受调用者权限的 SQL 或 PL/pgSQL 整数函数，要求声明 `IMMUTABLE` 或 `STABLE`。[易变性声明](https://www.postgresql.org/docs/17/xfunc-volatility.html)本身不能证明无外部副作用。当前支持简单整数表达式，拒绝重载、默认参数、函数级设置、支持钩子和未证明的函数调用。[字符串形式的函数体不记录完整目录依赖](https://www.postgresql.org/docs/17/ddl-depend.html)，因此仅接受在 SQL 标准 `RETURN` 函数体中有目录绑定、且与解析结果一致的被调函数。

实测命令、拒绝用例和环境见[只读测试证据](../evidence/programmability/readonly.md)。
