# 程序对象结构骨架对照实验

2027-01-02 · Linux amd64 · Go 1.27.4 · [选型 ADR](../../docs/adr/0002-prog-outline.md)

## 语料

[30 个对象](../../internal/outline/testdata)为手写合成样例，不含业务 SQL。T-SQL 17 个：标量函数 2、内联表函数 1、多语句表函数 1、过程 10、触发器 3。PostgreSQL 13 个。另有 [9 个残缺定义](../../internal/outline/testdata/broken)，分别缺 END、THEN、引号或括号，含未知语句，或使用 CLR、Python 函数体。

[预期清单](../../internal/outline/testdata/corpus.json)按源码人工写出各类分支数、写入目标、调用、动态执行点和无法识别的引用，不取自程序输出。[黄金 id](../../internal/outline/testdata/branches.json) 由程序生成，用于发现 id 的意外变化。

## 骨架实测

- **语料：** 30 个对象均为 `complete`，与预期清单一致。9 个残缺定义均为 `outline_partial`，错误位置与预期一致，其余分支仍然列出。
- **稳定性：** 每个对象随机改写空白、注释和关键字大小写各 40 次，id 不变。[22 组对照](../../internal/outline/outline_test.go)验证哪些修改应当或不应当换 id。
- **实库：** [TestCatalog](../../internal/outline/catalog_test.go) 在 SQL Server 2022 CU27 和 PostgreSQL 17.6 中创建全部对象，用目录回读的定义重新提取，id 和写入目标相同。SQL Server 的 `sys.sql_expression_dependencies` 记录的 40 项依赖都出现在骨架中。核对时排除了目录误列的 UPDATE 别名，以及触发器的 inserted 和 deleted。
- **词法：** TestServerLexing 在实库创建 8 个含特殊空白、单独回车、拆开的运算符和无分号语句的过程，确认扫描器没有漏掉其中的写入。
- **模糊测试：** 最后一次 60 秒运行完成 525,679 次执行，没有崩溃、越界位置、重复 id 或无法回读的 JSON。

## 候选库实测

[逐条输出](comparison.csv)由[独立评估模块](compare/main.go)生成。`parsed` 表示没有报错，且 IF、循环、异常处理、CASE 和 MERGE 的数量与预期一致，树中不表示的结构不参与比较。数量不符会标为 `differs`，本轮没有出现。`-` 表示不支持该方言。

| 候选和锁定版本 | T-SQL | PL/pgSQL | 误收残缺定义 | Go 与许可记录 |
| --- | ---: | ---: | --- | --- |
| dbark 骨架 | 17/17 | 13/13 | 无 | 标准库 |
| [Omni e5ae4bea633d](https://github.com/bytebase/omni/tree/e5ae4bea633d09dcf3a6708d3505c946f561bb54) | 17/17 | 12/13 | 无 | 纯 Go，要求 Go 1.27，MIT |
| [tsqlparser v0.6.1](https://github.com/ha1tch/tsqlparser/tree/v0.6.1) | 13/17 | - | 缺 END、未闭合字符串 | 纯 Go，GPL-3.0 |
| [bytebase/parser 57b6ef7a2640](https://github.com/bytebase/parser/tree/57b6ef7a2640) | 12/17 | 11/13 | 无 | 纯 Go，BSD-3-Clause，T-SQL 文法为 MIT。依赖 Bytebase 的 ANTLR 分支（BSD-3-Clause），使用方也要写 `replace` |
| [go-pgquery 1076f2164d90](https://github.com/wasilibs/go-pgquery/tree/1076f2164d90fe4b4e1bbdc7d9bcac510ad50ab2) | - | 13/13 | 无 | 无 cgo，由 wazero 运行 Wasm。MIT，另含 libpg_query |
| [pg_query_go v6.2.5](https://github.com/pganalyze/pg_query_go/tree/v6.2.5) | - | 13/13 | 无 | 必须启用 cgo，BSD-3-Clause 及 PostgreSQL |

- 三个 T-SQL 候选都接受 CLR 过程，两个 libpg_query 封装都接受 Python 函数。这些定义本身合法，只是没有可分析的函数体，所以不算误收。骨架仍将其标为 `outline_partial`。
- 候选遇到其他残缺定义时只返回错误，没有可用的部分结果。
- Omni 和 libpg_query 的 PL/pgSQL 树把 SQL 和表达式保留为文本，因此这里只能比较控制结构。它们的 13/13 或 12/13 不代表能提取 CASE 表达式、DML 目标或调用。
- 语料与骨架出自同一项目，`17/17` 不能当作对任意业务代码的支持率。

### 第三方语料

[汇总](external.csv)来自所锁定模块自带的测试 SQL，只从模块缓存读取，不复制进仓库。这里没有人工预期，只核对双方都能处理的对象中控制结构数量是否相同。

| 语料 | 对象 | 骨架 complete | 候选 | 候选解析成功 | 双方均成功 | 数量相同 |
| --- | ---: | ---: | --- | ---: | ---: | ---: |
| tsqlparser v0.6.1 测试 SQL | 670 | 670 | Omni | 644 | 644 | 644 |
| | | | tsqlparser | 670 | 670 | 670 |
| | | | bytebase/parser | 619 | 619 | 619 |
| Omni 附带的 PostgreSQL 回归测试 | 535 | 534 | Omni | 533 | 533 | 533 |
| | | | bytebase/parser | 526 | 526 | 525 |
| | | | go-pgquery | 519 | 519 | 519 |
| | | | pg_query_go | 519 | 519 | 519 |

骨架唯一降级的对象是回归测试中故意写错的函数。唯一的数量差异是 bytebase/parser 对一条 MERGE 的计数。候选拒绝而骨架标为 `complete` 的对象包含数据库本身也会拒绝的定义，所以 `complete` 不等于有效。

## 依赖边界

候选版本和校验和只存在于 [compare/go.mod](compare/go.mod) 和 [compare/go.sum](compare/go.sum)，根模块不引用它们。禁用 cgo 构建 pg_query_go 时编译失败，诊断为 `undefined: pg.ParseToJSON` 和 `undefined: pg.ParsePlPgSqlToJSON`。其余候选在禁用 cgo 时可以运行。六个客户端平台均以 `CGO_ENABLED=0` 交叉编译。实库、模糊和候选测试仅在 Linux amd64 运行。

## 复现

在仓库根目录运行。第二条使用[测试镜像及许可前提](../../README.md#开发与测试)，会创建并移除三个临时数据库容器。

```sh
CGO_ENABLED=0 go test -count=1 -v ./internal/outline
make integration-outline
CGO_ENABLED=0 go test -run '^$' -fuzz '^FuzzBuild$' -fuzztime=60s -fuzzminimizetime=1s ./internal/outline
```

候选对照需先下载所锁定的模块。无 cgo 构建与原生构建的前七列应一致，原生构建的输出应与签入的 CSV 一致。

```sh
cd evidence/outline/compare
out=$(mktemp -d)
go mod verify
CGO_ENABLED=0 go run -mod=readonly . > "$out/pure.csv"
CGO_ENABLED=1 go run -mod=readonly -tags native . > "$out/native.csv"
CGO_ENABLED=1 go run -mod=readonly -tags native . -external > "$out/external.csv"
diff -u <(cut -d, -f1-7 "$out/pure.csv") <(cut -d, -f1-7 "$out/native.csv")
diff -u ../comparison.csv "$out/native.csv"
diff -u ../external.csv "$out/external.csv"
```

下面的负向实验预期编译失败。

```sh
CGO_ENABLED=0 go build -mod=readonly -tags native -o "$out/native-disabled" .
```
