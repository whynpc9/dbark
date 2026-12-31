# ADR 0001　用受限的纯 Go 解析器实现 view_subset_v1

2026-12-31 · 采纳 · [#6](https://github.com/whynpc9/dbark/issues/6) · [PRD §3.3、§5.3、§7.2、T004](../../PRD.md)

## 决定

由 [internal/sqlsyntax](../../internal/sqlsyntax) 实现两种源方言共用的词法分析、单层查询语法和按优先级解析的表达式树。方言必须显式指定。视图、默认值、CHECK 和生成列从同一个入口解析，按上下文控制可用构造。配置和解析器共用 `view_subset_v1` 版本。基础包仍只用 Go 标准库解析 SQL，保持 Go 1.26 和 `CGO_ENABLED=0`。

本轮只判定源端语法。解析成功的定义仍须经过目录绑定、类型规则、目标渲染与编译、结果验证。解析结果不能单独授予 `auto`、`compiled` 或 `result_validated`。

## 依据

[逐条实测与复现](../../evidence/parser/README.md)覆盖 68 条视图定义和 43 条独立表达式，其中 20 条直接来自这次创建的 SQL Server 2022 和 PostgreSQL 17.6 测试对象。四个候选库都能为各自方言的子集内样本返回单条语句树，也接受大量产品不允许的语句。它们仍需转成受控 AST 并逐节点审核。

决定选型的差异在树内。两个 T-SQL 候选都把 `-qty * id` 解析为 `(-qty) * id`，SQL Server 的计算列目录回读却是 `-(qty * id)`。PostgreSQL 的生成列目录回读才是前一种结合。中间值溢出可能受运算顺序影响。原型按方言分别建树，并用原始表达式与实库回读表达式交叉测试。参见 [Microsoft 运算符优先级](https://learn.microsoft.com/en-us/sql/t-sql/language-elements/operator-precedence-transact-sql?view=sql-server-ver16) 和 [PostgreSQL 词法及优先级](https://www.postgresql.org/docs/17/sql-syntax-lexical.html)。

- Bytebase Omni 的两套纯 Go 解析器覆盖最广。该提交要求 Go 1.27，且两种方言各有一套 AST。修正上述结合方式还要保留源码中的显式括号信息。
- ha1tch/tsqlparser 只处理 T-SQL。其小数字面量保留原词素，但 `Value` 是 `float64`，直接使用会损失精度。GPL-3.0 依赖也需单独评审。
- pg_query_go 只处理 PostgreSQL，其实际解析入口依赖 cgo。go-pgquery 可在禁用 cgo 时运行编译成 WebAssembly 的 PostgreSQL 解析器，需要额外的运行时和嵌入模块。两者均可作离线对照。
- MySQL 语法树无法证明源端方言覆盖。评估和原型中均不使用 MySQL 回退。

代价是项目需维护两种方言的词法、优先级和错误位置。若常见业务定义大量落到人工处理，或候选库解决了树结构差异，可以用同一份语料和新增实库反例重做评估。扩展语法要更新版本、测试、计划规则及人工审核范围。

## 输入和语法边界

调用者传入稳定对象 ID、方言、对象种类和单个完整定义。SQL Server 以 `QUOTED_IDENTIFIER ON` 为前提，PostgreSQL 以 `standard_conforming_strings=on` 为前提。目录采集者需先确认模式和对象种类。仅凭 SELECT 文本无法识别索引视图、物化视图、外部表或同名用户函数。缺失证据时阻断自动转换。

| 输入 | 允许解析 | 拒绝示例 |
| --- | --- | --- |
| 普通视图 | 单个 SELECT，可带 CREATE VIEW、T-SQL CREATE OR ALTER / ALTER VIEW 或 PG CREATE OR REPLACE VIEW 外壳及列名清单。可有一个结尾分号 | 视图选项、SCHEMABINDING、物化视图、脚本、批分隔符 |
| 投影和来源 | 显式表达式、AS 或普通别名、`*`、`t.*`、`schema.t.*`。表最多两段名，列最多三段名。一个 FROM 来源及按顺序连接的 JOIN、INNER JOIN、LEFT [OUTER] JOIN，均需 ON | 跨库、子查询、动态表源、APPLY、LATERAL、逗号连接、表提示、T-SQL 赋值式别名 |
| 筛选与分组 | WHERE、ON、GROUP BY。投影中的表达式（含 CASE WHEN 条件）允许 COUNT、SUM、AVG、MIN、MAX，限单参数或 COUNT(*) | DISTINCT、嵌套聚合、HAVING、窗口、ORDER BY、TOP、OFFSET、LIMIT、递归及其他 CTE、集合操作 |
| 基本表达式 | 精确数字文本、单引号串、T-SQL `N'…'`、NULL、PG 布尔值、列引用、括号、两种 CASE、CAST、PG `::` | 非白名单函数、限定或带引号的函数、动态 SQL、参数、美元引号、转义串前缀、科学计数法 |
| 运算 | 一元正负、加减乘除及余数、PG 拼接、比较、IS [NOT] NULL、NOT、AND、OR。T-SQL `+` 保留为运算符，按类型再裁决拼接。PG 可以显式转换布尔值，例如 `(qty > 0)::int` | 连续比较（如 `a=b=c`）、自定义运算符、LIKE、IN、BETWEEN、隐式 collation 改写。PG `a%-b` 为一个额外运算符，`a % -b` 才解析为余数和取负 |
| 类型名 | SMALLINT、INT、INTEGER、BIGINT、DATE、DECIMAL / NUMERIC、CHAR / VARCHAR。T-SQL 另有 NCHAR、NVARCHAR、BIT、DATETIME2，PG 另有 TEXT、BOOLEAN、TIMESTAMP | 自定义类型或 schema 限定类型。精度上限为 38，标度限 0 到精度。长度只做语法检查，实际范围留给类型规则 |

支持 UTF-8 标识符、双引号、T-SQL 方括号、双写转义、行注释与嵌套块注释。源码最多 1 MiB、4096 个词法单元、64 层表达式递归。越界或不完整输入整条拒绝。没有正则改写、跳过未知片段或执行原文的路径。

## 共享表达式规则

- `default` 不允许列或聚合。除常量和常规运算外，只识别两边的 CURRENT_TIMESTAMP、T-SQL 的 GETDATE()、SYSUTCDATETIME()、NEWID()、NEXT VALUE FOR，以及 PG 的 now()、gen_random_uuid()、nextval('schema.seq'::regclass)。PG 序列参数限一至两段普通 ASCII 名的固定字符串，regclass 转换可省略。仅记录引用，解析不调用序列。
- `check` 允许列、比较和三值逻辑。T-SQL 要求谓词形状，PG 也可使用布尔列，后续必须验证结果类型。
- `generated` 允许引用列的计算表达式。目录绑定需另查生成时机、依赖、确定性及目标类型。CHECK 和生成列均禁止上述专用默认值、聚合和未知函数。
- 目录可能将缺省名称、隐式转换和括号写回定义。绑定器必须核对实际对象、运算符和函数身份，再处理大小写、重载、NULL、整数除法、精度与排序规则。星号必须绑定源列、展开并冻结顺序。绝不根据同名推断函数等价。

## 处理失败

[Parse](../../internal/sqlsyntax/parser.go) 成功时返回 [Tree](../../internal/sqlsyntax/ast.go)，失败时只返回 `*Rejection`。它带对象 ID、原因、原始 UTF-8 字节区间 `[Start, End)` 以及从 1 开始的行和 Unicode 字符列。EOF 用空区间。受控工具可用区间定位原构造。错误字符串不回显 ID、原 SQL 和字面量。AST、源码、摘录均按敏感工件处理。

越界定义进入阻断或对象级人工审核，不能静默排除或删掉依赖。覆盖、依赖闭合、计划哈希和目标编译由后续阶段执行。位置、注释和展示文本不能替代绑定后的语义指纹。
