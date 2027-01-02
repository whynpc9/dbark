# SQL Server → DM8

dbark `v1.0.0-rc.1` · DM8 244896 NORMAL · `COMPATIBLE_MODE=0` · UTF-8

P 的 `profile_id` 为 `db980a09b988714c4f20f97074bd02372462c6338d935d82e06f424900a1d735`。下表的 `P/能力项` 均定位到这一份[档案][profile]和[观察记录][probe]。`tested` 限探针实际执行的范围，`documented` 仅为手册指引。来源供离线核对，无须联网。换档案或模式时重新取证。当前对象能否使用仍以 `context.json`、lint、编译和双侧测试为准。

| 依据 | 档案项 | 迁移时核对 | 证据 |
| --- | --- | --- | --- |
| documented | `P/prog_function_list` | T-SQL `ISNULL(x,y)` 通常先将替代值转成首参类型，可能截断。DM8 `COALESCE`、`IFNULL` 会隐式转换。先核对类型、长度和小数位，再选显式转换。 | [ISNULL][isnull]、[DM 函数 第 8.4][functions] |
| documented | `P/prog_function_list` | `LEN` 不计尾随空格。按需求区别字符数与字节数，候选为 `LENGTH(RTRIM(x))` 和 `LENGTHB(x)`。不同编码下不要从字节长度反推字符数。 | [LEN][len]、[DM 函数 第 8.2][functions] |
| documented | `P/prog_function_list` | T-SQL 两个整数相除会舍去小数部分。可试 `TRUNC(a / b)`，保持截断位置。补负商、零除、溢出与 NULL，别用 `FLOOR` 代替向零截断。 | [除法][divide]、[DM 函数 第 8.1][functions] |
| documented | `P/prog_language` | 源端开启 `CONCAT_NULL_YIELDS_NULL` 时，字符串加 NULL 得 NULL。改用拼接运算前显式处理 NULL，分别测空串、空格、中文和 NULL。 | [NULL 拼接][concat] |
| documented | `P/prog_language` | 多分支可写 `IF … THEN … ELSIF … THEN … ELSE … END IF;`。区分条件为假和未知，保留提前返回与循环零次路径。 | [DMSQL 控制结构][control] |
| tested | `P/prog_language` | 探针用 `CREATE FUNCTION … RETURN INT AS`、局部变量赋值 `:=`、`FOR … LOOP` 与 `IF` 执行了分支求和。只采用目标签名中给出的名称、类型和引号。 | [语言探针][probe] |
| documented | `P/prog_exception_model` | 逐块核对 `TRY/CATCH` 的捕获边界、`RAISERROR` 的严重级别、用户消息与事务状态。用 `EXCEPTION WHEN … THEN …` 表达目标处理，不能用空处理吞掉异常。 | [TRY/CATCH][catch]、[RAISERROR][raise]、[DM 异常][exceptions] |
| tested | `P/prog_exception_model` | `ZERO_DIVIDE` 返回 -6103，重复键为 -6602。可从处理块取 `SQLCODE`、`SQLERRM`。探针用 `RAISE_APPLICATION_ERROR` 保留了自定义错误与消息。差分比较类别及约定片段。 | [异常探针][probe] |
| documented | `P/prog_procedure_inout_parameters` | 源端 OUTPUT 可带初始值。返回代码、结果集和 OUT 分开处理，不用一个替代另一个。 | [存储过程的返回通道][outputs] |
| tested | `P/prog_procedure_inout_parameters` | DM8 匿名块调用 `IN OUT` 参数时可读入再回写。此项未验证驱动直接绑定。 | [参数探针][probe] |
| tested | `P/prog_default_parameters` | 尾部 IN 参数可写 `DEFAULT`，省略取默认值，具名传参可覆盖。 | [默认参数探针][probe] |
| tested | `P/prog_multiple_result_sets` | 过程中的两条普通 `SELECT` 经一次 `CALL` 返回两组不同列形的结果。逐组保留列别名、类型、顺序、重复行及空集。 | [多结果集探针][probe] |
| tested | `P/prog_refcursor` | 已验证例程之间传递并提取 `SYS_REFCURSOR`，未证明客户端可直接绑定。 | [游标探针][probe] |
| documented | `P/prog_language` | DML 后立即保存 `@@ROWCOUNT`，目标候选为 `SQL%ROWCOUNT`。不要隔一条查询再取，普通 SELECT 在本模式下不可依此读出返回行数。 | [@@ROWCOUNT][rowcount]、[隐式游标][cursor] |
| documented | `P/prog_language` | `SCOPE_IDENTITY()` 只取同一作用域的最后一个自增值。不能拿跨触发器或跨会话的值代替，无法保持时交人。 | [作用域][identity] |
| tested | `P/prog_commit_in_procedure` | 过程内 `COMMIT`、`ROLLBACK` 也结束调用方事务。检查调用方回滚之后的全表状态，禁止用自治事务掩盖差异。 | [事务探针][probe] |
| documented | `P/prog_transition_tables` | 一条 T-SQL DML 的 `inserted` 和 `deleted` 可包含多行。逐行可分解的逻辑才考虑 `FOR EACH ROW` 加 `:NEW`、`:OLD`。验证同键多行、零行、更新前后值和副作用次数。 | [多行 DML][multi]、[伪表][changes]、[DM 触发器][trigger] |
| tested | `P/prog_statement_triggers` | `AFTER INSERT ON … FOR EACH STATEMENT` 在一次三行插入中触发一次。不能把三条单行插入当成这个验证。 | [语句级探针][probe] |
| tested | `P/prog_transition_tables` | `REFERENCING NEW TABLE` 被拒，读 `INSERTED` 的触发器创建后无效。需要整批转换表的逻辑交人重审。 | [转换表探针][probe] |
| tested | `P/prog_instead_of_triggers` | `INSTEAD OF` 行级插入触发器在视图上有效，在表上被拒。 | [替代触发器探针][probe] |
| tested | `P/prog_trigger_recursion` | 自触发可递归，未设停止条件的插入报 -7057 且未留下行。核对触发链和停止条件。 | [递归探针][probe] |
| tested | `P/prog_object_status` | `CREATE` 可只发警告，目录仍为 `INVALID`。等待 CLI 回读状态和依赖，不凭驱动返回成功判定。 | [有效性探针][probe] |

[profile]: https://github.com/whynpc9/dbark/blob/main/evidence/programmability/dm8/profile.json
[probe]: https://github.com/whynpc9/dbark/blob/main/evidence/programmability/dm8/evidence.json
[isnull]: https://learn.microsoft.com/en-us/sql/t-sql/functions/isnull-transact-sql?view=sql-server-ver16
[len]: https://learn.microsoft.com/en-us/sql/t-sql/functions/len-transact-sql?view=sql-server-ver16
[divide]: https://learn.microsoft.com/en-us/sql/t-sql/language-elements/divide-transact-sql?view=sql-server-ver17
[concat]: https://learn.microsoft.com/en-us/sql/t-sql/statements/set-concat-null-yields-null-transact-sql?view=sql-server-ver16
[catch]: https://learn.microsoft.com/en-us/sql/t-sql/language-elements/try-catch-transact-sql?view=sql-server-ver16
[raise]: https://learn.microsoft.com/en-us/sql/t-sql/language-elements/raiserror-transact-sql?view=sql-server-ver16
[rowcount]: https://learn.microsoft.com/en-us/sql/t-sql/functions/rowcount-transact-sql?view=sql-server-ver16
[identity]: https://learn.microsoft.com/en-us/sql/t-sql/functions/scope-identity-transact-sql?view=sql-server-ver16
[outputs]: https://learn.microsoft.com/en-us/sql/relational-databases/stored-procedures/return-data-from-a-stored-procedure?view=sql-server-ver16
[multi]: https://learn.microsoft.com/zh-cn/sql/relational-databases/triggers/create-dml-triggers-to-handle-multiple-rows-of-data?view=sql-server-ver17
[changes]: https://learn.microsoft.com/zh-cn/sql/relational-databases/triggers/use-the-inserted-and-deleted-tables?view=sql-server-ver17
[functions]: https://eco.dameng.com/document/dm/zh-cn/pm/function
[control]: https://eco.dameng.com/document/dm/zh-cn/pm/dm8_sql-various-control
[exceptions]: https://eco.dameng.com/document/dm/zh-cn/pm/dm8_sql-exception-handling.html
[cursor]: https://eco.dameng.com/document/dm/zh-cn/pm/dm8_sql-sql-statement.html
[trigger]: https://eco.dameng.com/document/dm/zh-cn/pm/trigger
