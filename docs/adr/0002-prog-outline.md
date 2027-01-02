# ADR 0002　用自写的容错扫描器提取程序对象结构骨架

2027-01-02 · 采纳 · [#34](https://github.com/whynpc9/dbark/issues/34) · [#32](https://github.com/whynpc9/dbark/issues/32) · [ADR 0001](0001-view-subset-v1.md)

## 决定

由 [internal/outline](../../internal/outline) 从 T-SQL 过程、函数、触发器和 PL/pgSQL 函数、过程、触发器函数中提取结构骨架：语句块、分支、表访问、调用点、动态执行点，以及未能理解的位置。它复用 [internal/sqlsyntax](../../internal/sqlsyntax) 的词法规则，在其上新增过程语言的词法入口 [Tokens](../../internal/sqlsyntax/tokens.go)。`view_subset_v1` 的词法、语法和计划哈希输入均未改动。

骨架用于设计测试、统计分支覆盖和分诊。它不绑定名称，不检查类型，也不证明定义能够编译或转换。实现只用 Go 标准库，保持 Go 1.26 和 `CGO_ENABLED=0`。

## 依据

[逐条实测与复现](../../evidence/outline/README.md)用 30 个手写对象和 9 个残缺定义比较五个候选库，另用两套第三方语料做规模对照。30 个对象都在 SQL Server 2022 CU27 或 PostgreSQL 17.6 中创建成功，并从目录回读。

| 方案 | T-SQL | PL/pgSQL | 许可与依赖 | 结论 |
| --- | --- | --- | --- | --- |
| 自写容错扫描器 | 17/17 | 13/13 | 仓库内代码，标准库 | 采用 |
| Bytebase Omni | 17/17 | 12/13 | MIT，纯 Go，要求 Go 1.27 | 离线对照 |
| ha1tch/tsqlparser | 13/17 | 不支持 | GPL-3.0，纯 Go | 不采用 |
| bytebase/parser（ANTLR） | 12/17 | 11/13 | BSD-3-Clause，纯 Go，需用 `replace` 换成其 ANTLR 分支 | 不采用 |
| go-pgquery | 不支持 | 13/13 | MIT 及 libpg_query，以 Wasm 运行，无 cgo | 离线对照 |
| pg_query_go | 不支持 | 13/13 | BSD-3-Clause 及 PostgreSQL，必须启用 cgo | 排除 |

- 复用 ADR 0001 的语法树不可行。它故意拒绝子查询、赋值、DML 和过程语句，并限制 4096 个词法单元。放宽它会影响视图的自动转换。因此只共用词法规则，语法入口各自独立。
- 候选库遇到一处错误就整体失败，仅返回错误，无法列出其余分支。Omni 和 libpg_query 的 PL/pgSQL 树把 SQL 和表达式保留为文本，CASE 表达式、DML 目标和调用仍要另行提取。
- 两个候选会把残缺定义当作成功：tsqlparser 接受缺失的 END 和未闭合的字符串。用它判断完整性会漏掉分支。
- 没有一个候选同时覆盖两种方言、提供容错并适合进入默认依赖。

代价是项目需维护两种方言的语句清单。以后若要做自动翻译，需要完整的语法树和绑定，应重新评估 Omni，不能在骨架上继续堆叠。

## 分支

每个分支是一次判定的一种去向。没有源码的去向也单独列出，并标记 `implicit`。

| kind | role | 说明 |
| --- | --- | --- |
| `if` | `then` `elsif` `else` | 缺少 ELSE 时为隐式。T-SQL 的 `ELSE IF` 与 ELSIF 同样处理 |
| `case` | `when` `else` | PL/pgSQL 的 CASE 语句。缺少 ELSE 时会抛出 CASE_NOT_FOUND，仍列为隐式去向 |
| `case_expr` | `when` `else` | SQL 中的 CASE 表达式，包括 WHERE、SET 和投影 |
| `iif` | `then` `else` | T-SQL 的 IIF |
| `loop` | `body` `zero` | `zero` 指一次也不进入循环，为隐式。PL/pgSQL 裸 LOOP 必定进入，不是分支 |
| `exit` `continue` | `taken` `not_taken` | 仅限带 WHEN 的形式。`not_taken` 为隐式 |
| `try` | `body` `catch` | T-SQL 的 TRY/CATCH |
| `exception` | `body` `handler` `unhandled` | 每个 WHEN 为一个 handler，`conditions` 保存条件名。没有 `OTHERS` 时另有隐式 `unhandled` |
| `merge` | `when` `none` | 某一侧的行可能不命中任何 WHEN 时，有隐式 `none` |
| `on_conflict` | `insert` `conflict` | PostgreSQL 的 ON CONFLICT。`insert` 为隐式 |

AND、OR 的短路，COALESCE、NULLIF、ISNULL、CHOOSE，以及 WHERE 是否命中都不算分支。需要覆盖它们时应由测试用例另行说明。

## 分支 id

id 形如 `if.then.9f86d081884c7d65`，由 kind、role 和 SHA-256 的前 8 字节组成，在同一对象内唯一。跨对象引用时必须同时带上对象标识。摘要的输入是 `BranchIDVersion`、外层分支的 id、本次判定从第一个条件到当前条件的词法单元，以及 role。

| 变化 | 结果 |
| --- | --- |
| 空白、注释、关键字大小写、未加引号名称的 ASCII 大小写，T-SQL 中 `[a]` 与 `"a"` 互换，ELSIF 与 ELSEIF 互换 | 不变 |
| 修改分支体、调整同级判定的顺序、在旁边增删其他判定、加减普通 BEGIN/END、把隐式 ELSE 写成显式 ELSE | 不变 |
| 修改条件，包括字面量和加引号名称的大小写 | 该去向、同一判定中其后的去向，以及它们内部的分支都变 |
| 移入或移出另一分支、TRY、异常块或循环 | 变 |
| 同一位置出现条件完全相同的另一次判定 | 两者都变 |

修改条件必须换 id，因为旧测试证明的是旧条件。后面的 ELSE 也依赖前面的条件，所以一同失效。条件相同的并列判定无法凭条件区分，于是再加入整个判定的文本。文本也相同时，加入序号和总数。这样宁可让旧证据失效，也不会让 id 转移到另一个分支。代价是，修改这类重复判定的分支体也会换 id。

id 是摘要，不是脱敏。可由候选条件反推，应与定义同样保护。源文本未变时 `source_sha256` 也不变。分支体变化只体现在 `source_sha256` 中，id 不变不能说明测试结果仍然有效。

## 动态执行和无法识别的调用

`dynamic` 列出文本在运行时变成 SQL 的位置。这些 SQL 读写了什么不在骨架内。

- T-SQL：`EXEC (...)`、`EXEC (...) AT`、`sp_executesql` 等系统过程，以及 OPENQUERY、OPENROWSET、OPENDATASOURCE。xp_cmdshell、sp_send_dbmail 等会执行文本参数的过程也在内。
- PL/pgSQL：EXECUTE、RETURN QUERY EXECUTE、FOR IN EXECUTE、OPEN FOR EXECUTE、DO，以及 dblink、query_to_xml 等接收 SQL 文本的函数。COPY ... PROGRAM 执行操作系统命令，同样列出。
- `constant` 仅表示文本全由字面量组成，内容同样没有分析。

`calls` 的 `resolution` 为 `builtin`、`qualified`、`unqualified` 或 `unresolved`。`unqualified` 依赖 search_path 或默认 schema，须由目录绑定。`unresolved` 必带 `reason`，如变量过程名、链接服务器、跨库或 CLR 方法。表访问无法确定目标时 `kind` 为 `unresolved`，同样带原因。解析结果都不声称被调对象存在。拿不准是否为调用时按调用列出，因为多列可以排除，漏列无从发现。

不在骨架内的依赖：DML 触发的触发器、自定义运算符和类型转换、重载选择、视图背后的表、动态 SQL 的内容。PostgreSQL 的临时表与普通表写法相同，`kind` 都是 `relation`。写入 CTE 时目标的 `kind` 为 `cte`，实际改动的是 CTE 读取的表。

## 降级

出现下列任一情况，`status` 为 `outline_partial`，`problems` 给出原因码及字节区间、行和列：不认识的语句、缺少的 END 或 THEN、未闭合的字符串或括号、非法编码、CLR 或其他语言的函数体、`E'...'` 形式的函数体，以及超限。其余已识别的部分照常列出。

- 扫描结束后再检查一遍函数体。凡是可能含分支、调用或子查询，却既未分析、也未按语法明确排除的位置，记为 `not_analyzed` 并降级。这样扫描器自身的遗漏也不会显示为 `complete`。
- 源文本上限 1 MiB，嵌套上限 128 层，超限同样降级，不会崩溃。最多保留 100 个问题，更多的不再列出，状态仍为 `outline_partial`。
- 降级对象的分支总数未知，不能据此计算或宣称完整覆盖。
- `complete` 只表示扫描器理解了每条语句的结构。数据库可能仍会拒绝该定义。

## 格式与兼容性

JSON 为单层列表，以分支 id 和 `parent` 下标关联，避开 `internal/artifact` 的嵌套上限。`format_version` 和 `branch_id_version` 均为 1。`Decode` 拒绝未知字段、未知版本和悬空引用。

- 字段、取值含义或原因码变化时提升 `FormatVersion`。
- 同一源文本可能得到不同 id 时提升 `BranchIDVersion`。已有覆盖证据随之失效，须重新采集。[黄金语料](../../internal/outline/testdata/branches.json)会拦住未提升版本的变化。
- 骨架含对象名、函数名和标签，不含字面量和条件原文。文件权限和保护等级应与定义相同。

输入是 `sys.sql_modules.definition` 或 `pg_get_functiondef` 的完整文本。T-SQL 须同时传入 `uses_quoted_identifier`。PostgreSQL 以 `standard_conforming_strings=on` 为前提。对象名以目录为准，因为 `sp_rename` 不改写定义文本。
