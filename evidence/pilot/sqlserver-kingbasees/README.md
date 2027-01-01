# SQL Server → KingbaseES 独立验收

[T401 · #29](https://github.com/whynpc9/dbark/issues/29) · [机器记录](acceptance.json) · [操作手册](../../../docs/cross-routes.md) · [验收矩阵](../../../internal/cmd/acceptance/cross.go)

## 范围与结论

2027-01-01 在 Linux amd64、Go 1.27.4、CGO 关闭的隔离环境执行。SQL Server 2022 CU27（16.0.4295.3）通过 go-mssqldb v1.12.0 读取，KingbaseES V009R002C012 pg 模式通过授权 Gokb v0.0.0-kes.9.4.19.4 写入和回读。两端验证证书和主机名。见[源端档案](../../source/sqlserver/profile.json)和[目标端档案](../../targets/kingbasees/profile.json)。

PRD 第 14 章中 45 项通过，F07 是 PostgreSQL 分区与继承场景，标记为 `not_applicable`。本次发布范围为 `restricted_pilot`。记录绑定清单 v5、计划 v13、`sqlserver_kingbasees_v1`、规范编码 v2、封存 v6、包 v1、运行 v1、恢复 v3、校验 v8。`pilot` 中保存驱动、可执行文件、输入、清单、计划、封存和报告的摘要。`cases` 逐项列出测试和故障点。

## 独立复核

[建库脚本](../../../cmd/dbark/testdata/pilot/sqlserver-kingbasees.sql)在一次性库中用 `seed=29` 生成数据。[预期清单](../../../cmd/dbark/testdata/pilot/sqlserver-kingbasees-objects.json)与实际范围均为 13 项。分别运行 [sqlcmd 查询](../../../cmd/dbark/testdata/pilot/sqlserver-kingbasees-source.sql)和 [ksql 查询](../../../cmd/dbark/testdata/pilot/sqlserver-kingbasees-target.sql)，须得到 `1` 和 `t`。这些查询独立于迁移编码，也不会试取序列号。

| 对象 | 人工核对值 |
| --- | --- |
| `account29`、`bill29` | 两个账号 7、8。账单 701、702、703 的数量为 9、3、2，单价为 11、19、7，持久化生成值为 99、57、14 |
| 701 | 金额 `-123456789012345678901234567890.12345678`，本地时间 `2024-02-29 23:59:59.123456`，二进制 `00ff0100`，文本含中文、emoji、组合字符和末尾两个空格 |
| 702、703 | 702 含空串、空二进制和精确金额 `0.00000001`。703 对应字段均为 NULL |
| `heap29`、`empty29` | 重复非空行两份、全 NULL 行两份、空串行一份。空表零行 |
| `lines29`、`totals29`、`echo29` | 分别 3、2、5 行。账号 7 合计 156，账号 8 合计 14。后缀拼接保留 NULL 及重复次数 |
| `ticket29` | 源最后分配 703。交接前目标 `last_value=704,is_called=false`。交接后两次应用写入分别得到 704、705，生成值均为 33 |

[实库测试](../../../cmd/dbark/cross_kingbase_test.go)明确批准可空唯一键的 `accept_nulls`、长度单位变化、NUL 限制、二进制宽度和微秒时间域。全量独立扫描及目标回读结果为 `passed_with_approved_changes`，表和视图各 10 行，未决块为零。交接后为 `WRITES_OPEN`。身份列不在批准范围。另用原生十六进制核对 rowversion 和定长二进制、填充、最小 smallmoney 及最大 tinyint。第七位小数秒非零、内嵌 NUL、偏移时间、未获批准的唯一规则和函数依赖受阻。

## 恢复和限制

- 故障代理真实丢弃 COMMIT 回复，另测保留在途事务时的竞争认领、控制会话终止、滞后物理备库、同名同结构表替换和回执篡改。冻结被撤销、源值改变但计数与最大键未变时，原运行不能继续。
- 无键表使用加密整表暂存。R-T15 至 R-T17 检查未封存时重读、已封存块恢复、表回执提交回包丢失及重复行次数。完整包在断开源库后导入，篡改和错误密钥须在写入前被拦截。慢写测试用 96 MiB 预算传输 16,384 行，每行二进制负载 7168 字节。
- v1 停写声明不能独立证明整个窗口内没有变化。生产规模、网络和灾备、驱动分发、函数和触发器替代、应用 SQL 与权限仍须单独验收。测试未授权生产切换。

## 复现

在获得授权的隔离机准备 Docker、SQL Server Developer CU27 镜像、Python 3、有效 KingbaseES 许可、Server 目录和原始驱动包。测试会销毁临时实例、终止测试会话及故意断连。仅发布命令成功产生的完整 JSON。

```sh
set -eu
umask 077
export GOKB_ZIP=/absolute/path/KingbaseES_V009R004C019B0004_GOLANG.zip
export DBARK_TEST_KINGBASE_SERVER=/absolute/path/Kingbase/Server
out=$(mktemp -d)
git archive HEAD | tar -x -C "$out"
cd "$out"
make acceptance ROUTE=sqlserver-kingbasees > pending.json
mv pending.json acceptance.json
```
