# PostgreSQL → DM8 独立验收

[T401 · #29](https://github.com/whynpc9/dbark/issues/29) · [机器记录](acceptance.json) · [操作手册](../../../docs/cross-routes.md) · [验收矩阵](../../../internal/cmd/acceptance/cross.go)

## 范围与结论

2027-01-01 在 Linux amd64、Go 1.27.4、CGO 关闭的隔离环境执行。源为 PostgreSQL 17.6、pgx v5.14.1。目标为 DM8 244896 单机 NORMAL、`COMPATIBLE_MODE=0`、UTF-8、16 KiB 页，使用 DM 驱动 v1.8.23 和本机证书网关。见[源端档案](../../source/postgresql/profile.json)和[目标端档案](../../dm8/gateway/profile.json)。原生直连的服务端身份验证仍为 `unverified`。

PRD 第 14 章 46 项通过，发布范围为 `restricted_pilot`。记录绑定清单 v7、计划 v13、`postgresql_dm8_v1`、规范编码 v3、封存 v6、包 v1、运行 v1、恢复 v3、校验 v8。`pilot` 中保存驱动、正式及故障构建、夹具、清单、计划、封存和报告的摘要。`cases` 逐项列出本组合实际运行的测试和故障点。

## 独立复核

使用 [建库脚本](../../../cmd/dbark/testdata/pilot/postgresql-dm8.sql)和 `seed=29` 创建一次性库。[整库清单](../../../cmd/dbark/testdata/pilot/postgresql-dm8-objects.json)与实际范围均为 13 项。[psql 查询](../../../cmd/dbark/testdata/pilot/postgresql-dm8-source.sql)须返回 `t`，[达梦断言](../../../cmd/dbark/testdata/pilot/postgresql-dm8-target.sql)须成立。两个原生客户端独立查询，均不调用 dbark 的编码器。

| 对象 | 人工核对值 |
| --- | --- |
| `account29`、`bill29` | 账号 7、8 各一行。账单 701、702、703 的数量为 9、3、2，单价为 11、19、7。虚拟生成值为 99、57、14 |
| 701 | 金额 `-123456789012345678901234567890.12345678`。源 `2024-03-01 07:59:59.123456+08` 在目标为 `2024-02-29 23:59:59.123456 +00:00`。文本含组合重音和尾空格，UTF-8 共 15 字节。二进制为 `00ff0100` |
| 702、703 | 702 的空串、空二进制仍非 NULL，金额为 `0.00000001`。703 的对应列均为 NULL |
| `heap29`、`empty29` | 无键表重复非空行两份、全 NULL 行两份、空串行一份。空表零行 |
| `lines29`、`totals29`、`echo29` | 分别 3、2、5 行。账号 7 合计 156，账号 8 合计 14。重复次数保留 |
| `ticket29` | 源已分配 703，目标交接后两次应用插入取得 704、705，生成列均为 33 |

[实库测试](../../../cmd/dbark/cross_dm8_test.go)对可空唯一键批准 `accept_nulls`，对存储生成列批准 `virtualize`。类型审批覆盖 NaN 限制、时间域与 UTC、无界文本和二进制收窄、行内预算。独立扫描和目标回读验证表及视图各 10 行，结论为 `passed_with_approved_changes`，无未决块。人工交接后 `WRITES_OPEN` 阻止旧运行继续写入。试点不含身份列。

另建分区、继承和小数边界库。`ONLY` 扫描后根表 0 行，两个分区 2 行和 1 行。两个继承父表分别 1 行、0 行，多重继承的子表 3 行，其中两行相同。`numeric(5,-2)` 和 `numeric(3,6)` 经过批准后分别精确保留 `-1234500` 和 `0.000123`。24 点、日历缺口、越界年份、NaN、2001 字符和 7801 字节反例均未产生可用封存。

## 恢复和限制

- 代理转发真实 COMMIT 后丢弃回复，另测在途认领、控制会话丢失、备库、并发控制器、缺失和超前的本地进度。DDL 在意图、已提交和替换状态分别协调。同名同结构表的物理身份改变会阻断。
- 无键表走加密暂存。R-T15 至 R-T17 分别中断未封存的导出、表完成回执前的装载以及回执提交响应。确认原表身份、块数、回执及重复行次数。完整包脱离源端后仍需通过清单和所有块的认证。96 MiB 预算下，额外的无界二进制声明使读取被拒绝，有限长负载单独通过 16,384 × 7168 字节慢写测试。
- 未通过的权限、RLS、外部函数依赖、部分唯一索引、未验证约束和不支持的序列须先处置。v1 停写声明没有独立审计，无法保证整个窗口内源端始终未变。生产容量、应用回归、驱动分发和现场网关的后端链路需再次验收。

## 复现

准备获授权的隔离机、Docker、`postgres:17.6` 和[锁定的 DM8 244896 镜像](../../dm8/README.md)。测试会终止会话、故意断连、修改一次性实例并在结束时移除。只发布退出码为零的完整 JSON。

```sh
set -eu
umask 077
out=$(mktemp -d)
git archive HEAD | tar -x -C "$out"
cd "$out"
make acceptance ROUTE=postgresql-dm8 > pending.json
mv pending.json acceptance.json
```
