# 纯函数只读测试实测

对应 [#40](https://github.com/whynpc9/dbark/issues/40) 和 [#32](https://github.com/whynpc9/dbark/issues/32)。2027-01-02 在 Linux amd64、Go 1.27.4、`CGO_ENABLED=0` 上运行。所有数据和函数都是合成的，源端由本机一次性数据库模拟。没有使用生产库或共享服务。

## 复现

```sh
make integration-prog-readonly
```

目标使用仓库的 `internal/testkit`，先运行两个独立源端测试，再为 SQL Server → DM8 启动另一对实例。实测时通过 `ctxferry exec` 进入测试环境，Docker 只使用本地镜像，数据库只绑定回环地址。管理员账号仅用于准备实例和独立验证。测例中的状态切换、写入探针和超时探针都只存在于测试代码。

| 实例 | 验证范围 |
| --- | --- |
| `postgres:17.6` | SQL、PL/pgSQL 整数标量函数，原生只读事务和服务端语句超时 |
| `mcr.microsoft.com/mssql/server:2022-CU27-ubuntu-22.04` | T-SQL 标量函数及单列、单行内联表值函数，数据库已只读，驱动取消和锁等待时限 |
| `dm8_single:dm8_20241022_rev244896_x86_rh6_64` | 标量函数双侧对比和审批复测，NORMAL、`COMPATIBLE_MODE=0`、本机 TLS 网关，见[能力档案](dm8/profile.json) |

| 驱动模块 | 本地模块压缩包 SHA-256 |
| --- | --- |
| `github.com/jackc/pgx/v5 v5.14.1` | `29c05af28e1a75e7d02e892c66dff34d48b37727e873096412cd0a3af5326f1e` |
| `github.com/microsoft/go-mssqldb v1.12.0` | `26985297e82b779034c333c55fd76deb4a80addc9d3432f9cfc32bc166536468` |
| `gitee.com/chunanyong/dm v1.8.23` | `2e394c2500561c1525bff6b0d7bfb23666cab08db831a82535d9589bd069c526` |

## 源端保护

[源端实测](../../internal/prog/readonly/integration_test.go)用独立受限账号执行调用。每一侧额外给测试账号授予对一张探针表的写入权限，确认数据库本身拒绝写入。

- `TestReadonlyPostgreSQL` 通过。批准后运行了声明为 `IMMUTABLE` 的 SQL 函数、`STABLE` 的 PL/pgSQL 函数以及有目录绑定的嵌套调用。拒绝易变函数和间接调用、无目录绑定的调用、写入、序列、动态执行、提权、函数设置、重载、默认参数和缺失对象。开始测试后替换被调函数，下一次调用即被拒绝。探针表保持空表，序列未被使用。
- PostgreSQL 写入探针收到 `25006`。在 10 秒的客户端期限内，12 秒的等待语句受到 5 秒服务端语句超时限制，返回 `57014`。另一个会话确认测试账号没有活动请求或未结束事务。
- `TestReadonlySQLServer` 通过。可写数据库拒绝批准。只读状态下通过受限账号运行嵌套标量调用和内联表值调用，拒绝返回空集或多行的结果、过程、多语句表值函数、直接或间接读表、所有者权限和调用 CLR 的内置函数。更换受限账号、使用管理员、恢复可写状态或替换被调函数均被拒绝。原有探针行数未变。
- `TestReadonlySQLServer` 在旧规则下拒绝了两种无表访问的局部赋值。只读规则 v2 下，`assign40` 和 `add40` 分别通过 `SELECT` 的普通和复合赋值返回预期结果。用 `SELECT` 从表取值的 `lookup40` 仍在授权前被拒绝。
- v2 曾把直接返回 `@@LOCK_TIMEOUT`、调用该函数和用 `SELECT` 读取 `@@VERSION` 的函数判为纯函数。v3 下这三种情况及读取 `@@DBTS`、`@@SERVERNAME` 的函数都在授权前被拒绝。普通和复合赋值、包含 `@@` 文本的注释和字符串通过了相同的实库测试。
- SQL Server 写入探针收到 `3906`。12 秒等待语句收到 5 秒客户端期限取消，驱动将连接标为不可用，回滚返回 `driver.ErrBadConn`。执行器对无法确认的回滚一律拒绝。独立会话检查该账号的运行请求和未结束事务均为零。该试验没有验证断网时的服务端硬时限。
- 两侧还检查了未开始就调用、超期请求、改变参数或类型、加入夹具和超出已批准次数。对缺失或未知特征、扩展过程、CLR、依赖绑定缺口和环路的拒绝另见[纯度和签名测试](../../internal/prog/readonly/request_test.go)。没有安装或运行扩展过程和用户 CLR 程序集。

## CLI、审阅与回放

[命令行实测](../../cmd/dbark/prog_readonly_dm8_test.go)和[回放检查](../../cmd/dbark/prog_readonly_replay_test.go)共同构成 `TestReadonlySQLServerDM8`。先不提供孪生库，代理环境只持有沙箱凭据。操作员环境使用受限源账号和本次测试生成的工件密钥，通过伪终端走实际确认流程。

| 场景 | 实际结果 |
| --- | --- |
| 没有孪生配置，按默认路径测试 | 退出 2，未切换来源 |
| 无授权、对象不符、非纯函数、过程、没有终端、输入错误或确认时更改用例 | 退出 7，未获得可用授权或未执行 |
| 只读数据库中尝试批准读取 `@@LOCK_TIMEOUT` 的函数 | 退出 7，未显示确认提示，也没有写入授权文件。随后显式请求源端诊断同样退出 7 |
| 逐对象批准和只读源诊断，省略目标凭据及整个 `programs` 段 | 退出 0，报告标记 `production_readonly` 和授权摘要，不改变双侧证据。用同一精简配置做双侧测试退出 7 |
| 经批准的正确译文 | 双侧测试退出 0，一例两端各运行两次。同一授权下重复运行得到相同的测试结果摘要 |
| 经批准的错误译文 | 退出 6，报告有一例 `differ`，不能晋级 |
| 缺少操作员密钥、选择错误的密钥、修改用例或译文、源数据库恢复可写、源定义发生变化 | 退出 7 |
| 改用登记的孪生库 | 无生产凭据和工件密钥也能通过，报告及两种审阅材料只标记 `source_twin` |
| 将孪生配置指回已获只读批准的模拟生产源 | 源端诊断和双侧测试都退出 7，没有调用待测函数 |

审批复测用测试实例上的 [`sys.dm_exec_function_stats`](https://learn.microsoft.com/en-us/sql/relational-databases/system-dynamic-management-objects/sys-dm-exec-function-stats-transact-sql?view=sql-server-ver16) 独立核对执行次数。只在准备实例时关闭[标量函数内联](https://learn.microsoft.com/en-us/sql/relational-databases/user-defined-functions/scalar-udf-inlining?view=sql-server-ver16)，使函数执行会进入该计数。成功回放前后相差两次。没有显式选择、选择错误的来源、使用错误密钥、终端确认期间移走授权文件、修改输入或改用新签授权时，退出 7，调用次数不变。审阅后用另一个纯函数体替换源定义，再次回放也退出 7，替换后的函数没有执行。新授权要重新测试和审阅。原审阅和原批准不能复用。

测试还检查了文件权限、普通输出和受保护文件中的敏感标记。生产路径保存的双侧观测值只有按用途分离的带密钥摘要，失败结果也不含返回值或驱动原文。审阅材料不复制观测值摘要。报告和门禁一致性见[差分测试](../../internal/prog/difftest/production_test.go)、[工作区测试](../../internal/prog/workspace/review_test.go)和[审阅投影测试](../../internal/prog/review/test_summary_test.go)。

完整 CLI 路径只验证了 SQL Server 标量函数 → DM8。PostgreSQL 和内联表值函数仅验证源端执行器。未验证生产数据、跨机环境、管理员并发变更或断网时的取消行为。使用条件、审批操作和格式兼容见[只读测试说明](../../docs/prog-readonly.md)和[程序工作流](../../docs/prog.md#版本与兼容)。
