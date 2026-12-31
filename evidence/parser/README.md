# T004 解析器对照实验

2026-12-31 · Linux amd64 · Go 1.27.4 · [选型 ADR](../../docs/adr/0001-view-subset-v1.md)

## 语料与结论

[111 条原文及预期裁决](../../internal/sqlsyntax/testdata/corpus.json)中有 68 条视图和 43 条独立表达式。每项标注方言、用途及 `supported` 或 `rejected`。拒绝项还指定原因码和首个出错片段，空片段代表 EOF。这里的支持仅指语法。原型生成 44 棵树，拒绝 67 项，全部匹配预期位置和原因。

- 标有 `catalog: true` 的 20 条来自本次实库回读。每库六个视图，一个默认值、一个 CHECK 和两个计算或生成表达式。用 [SQL Server 2022 CU27 脚本](../../internal/sqlsyntax/testdata/sqlserver.sql)和 [PostgreSQL 17.6 脚本](../../internal/sqlsyntax/testdata/postgresql.sql)创建合成对象。两库的 `v_conditional` 覆盖投影中带聚合的 CASE WHEN，PG 还会回读 `(sum(qty) > 0)::integer`。其余是手写的边界、语法和反例，不含业务 SQL。
- [实库测试](../../internal/sqlsyntax/catalog_test.go)使用 SQL Server 的 OBJECT_DEFINITION、sys.default_constraints、sys.check_constraints 和 [sys.computed_columns](https://learn.microsoft.com/en-us/sql/relational-databases/system-catalog-views/sys-computed-columns-transact-sql?view=sql-server-ver16)，以及 PostgreSQL 的 [pg_get_viewdef 与 pg_get_expr](https://www.postgresql.org/docs/17/functions-info.html)。容器内的原生客户端移除输出首尾空白后，逐项比对定义。仅执行固定建库样例和目录查询，不执行 JSON 中的输入。
- [语料测试](../../internal/sqlsyntax/corpus_test.go)逐条验证 AST 或拒绝。另有[树结构、报错脱敏和模糊测试](../../internal/sqlsyntax/parser_test.go)。模糊测试同时覆盖两种方言、四类入口，检查崩溃、错误区间、确定性及追加第二条语句后的拒绝。一次 90 秒运行完成 5,070,452 次执行。

## 候选库实测

[逐条输出](comparison.csv)和[独立评估模块](compare/main.go)可复现下表。按各自源方言调用，Omni 使用 mssql/parser 和 pg/parser 的对应入口，后者选择 release 17。视图原文直接送入。为比较只有语句入口的候选，CHECK 前加 `SELECT 1 WHERE `，默认值和生成列前加 `SELECT `。不比较包装后的错误位置。

| 候选和锁定版本 | 源方言 | 子集内返回单棵语句树 | 子集外仍返回单棵树 | 其余越界项 | Go 与许可记录 |
| --- | --- | ---: | ---: | --- | --- |
| [Omni e5ae4bea633d](https://github.com/bytebase/omni/tree/e5ae4bea633d09dcf3a6708d3505c946f561bb54) | T-SQL | 22/22 | 27/32 | 3 错误、2 多语句 | 纯 Go，模块要求 Go 1.27，[MIT](https://github.com/bytebase/omni/blob/e5ae4bea633d09dcf3a6708d3505c946f561bb54/LICENSE) |
| 同一 Omni 提交 | PostgreSQL | 22/22 | 31/35 | 3 错误、1 多语句 | 同上，独立 PG 入口 |
| [tsqlparser v0.6.1](https://github.com/ha1tch/tsqlparser/tree/v0.6.1) | T-SQL | 22/22 | 27/32 | 3 错误、2 多语句 | 纯 Go，[GPL-3.0](https://github.com/ha1tch/tsqlparser/blob/v0.6.1/LICENSE) |
| [pg_query_go v6.2.5](https://github.com/pganalyze/pg_query_go/tree/v6.2.5) | PostgreSQL | 22/22 | 31/35 | 3 错误、1 多语句 | 原生 C 和 cgo，[BSD-3-Clause](https://github.com/pganalyze/pg_query_go/blob/v6.2.5/LICENSE) 及 [PostgreSQL](https://github.com/pganalyze/pg_query_go/blob/v6.2.5/LICENSE.POSTGRESQL) |
| [go-pgquery 1076f2164d90](https://github.com/wasilibs/go-pgquery/tree/1076f2164d90fe4b4e1bbdc7d9bcac510ad50ab2) | PostgreSQL | 22/22 | 31/35 | 3 错误、1 多语句 | 默认无 cgo。C 解析器编成 Wasm，由纯 Go 的 wazero 运行。[MIT 封装](https://github.com/wasilibs/go-pgquery/blob/1076f2164d90fe4b4e1bbdc7d9bcac510ad50ab2/LICENSE)另含 [libpg_query](https://github.com/pganalyze/libpg_query#license) 等组件 |

`parsed` 只表示未报错且返回一个顶层节点。`multiple` 表示多个语句节点，`error` 表示出错或无节点，`-` 表示不适用或该次构建未启用。通用解析器能识别 CTE、UDF、窗口等合法语法很正常。这个计数无法衡量迁移支持率，也不保证子树准确。以上许可按所测上游包记录，仅供选型。仓库不附带候选源码、Wasm 或评估二进制。

### 树内差异

[独立断言](compare/ast_test.go)检查两个 T-SQL 解析器对 `SELECT -qty * id, 123456789012345678901234567890.12345678` 的结果。

| 对照项 | 观察 |
| --- | --- |
| SQL Server 计算列 | `( -([qty]*[id]))`，根节点是负号 |
| PostgreSQL 生成列 | `((- qty) * id)`，根节点是乘号 |
| 两个 T-SQL 候选 | 根节点均为乘号，左子树为负号。与 SQL Server 计算列的结合顺序不同 |
| 精确小数 | Omni 保留数字字符串。tsqlparser 的 Token.Literal 保留原文，Value 为 `1.2345678901234568e+29`。原型保留完整数字词素 |

### pg_query_go 与基础构建

[上游 Parse 所在文件](https://github.com/pganalyze/pg_query_go/blob/v6.2.5/pg_query.go)带 `//go:build cgo`。禁用 cgo 后仍可导入部分 Go 类型，但实际调用 `pg.Parse` 的[独立实验](compare/native.go)编译失败，诊断为 `undefined: pg.Parse`。启用 cgo 时才运行该列。go-pgquery 复用上游类型，另提供 Wasm 入口，禁用 cgo 也运行成功。

四个候选的版本和模块校验和仅存在于 [compare/go.mod](compare/go.mod) 和 [compare/go.sum](compare/go.sum)。根模块不引用它们。原型用标准库实现，六个客户端平台分别以 `CGO_ENABLED=0` 编译。实库和模糊测试仅在 Linux amd64 运行。

## 复现

在仓库根目录运行。第一条命令无需 Docker。第二条使用[测试镜像及许可前提](../../README.md#开发与测试)，会创建并移除两套临时数据库。

```sh
CGO_ENABLED=0 go test -count=1 -v ./internal/sqlsyntax
DBARK_INTEGRATION=1 CGO_ENABLED=0 go test -count=1 -run TestCatalog -v ./internal/sqlsyntax
CGO_ENABLED=0 go test -run '^$' -fuzz '^FuzzParse$' -fuzztime=90s -parallel=4 ./internal/sqlsyntax
make cross
```

候选对照需要独立下载所锁定模块。先用无 cgo 构建测前三个可用入口，再在本机有 C 工具链的条件下测原生 PG。前七列结果应一致，第二次运行的完整输出应与签入的 CSV 一致。

```sh
cd evidence/parser/compare
out=$(mktemp -d)
CGO_ENABLED=0 go test -mod=readonly -count=1 -v .
CGO_ENABLED=0 go run -mod=readonly . > "$out/pure.csv"
CGO_ENABLED=1 go run -mod=readonly -tags native . > "$out/native.csv"
go mod verify
cut -d, -f1-7 "$out/pure.csv" > "$out/a"
cut -d, -f1-7 "$out/native.csv" > "$out/b"
diff -u "$out/a" "$out/b"
diff -u ../comparison.csv "$out/native.csv"
```

单独运行下面的负向实验，预期编译失败。它只验证原生 PG 入口的构建约束，不参与基础包 CI。

```sh
CGO_ENABLED=0 go build -mod=readonly -tags native -o "$out/native-disabled" .
```
