# SQL Server → OceanBase MySQL 独立验收

[T401 · #30](https://github.com/whynpc9/dbark/issues/30) · [机器记录](acceptance.json) · [迁移步骤](../../../docs/oceanbase-mysql.md) · [验收矩阵](../../../internal/cmd/acceptance/cross.go)

## 测试范围

2027-01-01 在 Linux amd64、Go 1.27.4、CGO 关闭的隔离环境执行。[源库](../../source/sqlserver/profile.json)为 SQL Server 2022 CU27，兼容级别 160，使用 go-mssqldb v1.12.0。[目标库](../../targets/oceanbase_mysql/profile.json)为 OceanBase CE 4.3.5.6 单机 MINI，直连可写 MySQL 用户租户。驱动 go-sql-driver/mysql v1.11.0，原生 TLS、强读、读已提交、UTF8MB4 和二进制排序规则。

45 项通过。F07 仅适用于 PostgreSQL 的分区和继承，记为不适用。范围为 `restricted_pilot`。清单 v5，计划 v14，规则 `sqlserver_oceanbase_mysql_v1`，规范编码 v2，封存 v6，包和运行 v1，恢复 v3，校验 v8。机器记录绑定本组合的两端档案、正式和故障客户端、输入文件、计划、封存及校验报告摘要。没有未决块。

## 原生复核与审批

[建库脚本](../../../cmd/dbark/testdata/pilot/sqlserver-oceanbase_mysql.sql)使用 `seed=30`。[独立清单](../../../cmd/dbark/testdata/pilot/sqlserver-oceanbase_mysql-objects.json)的 13 项全部纳入。[源端原生检查](../../../cmd/dbark/testdata/pilot/sqlserver-oceanbase_mysql-source.sql)返回 `1`，[目标原生检查](../../../cmd/dbark/testdata/pilot/sqlserver-oceanbase_mysql-target.sql)返回 `1`。两个查询均直接在相应数据库执行。

| 对象 | 手工黄金值 |
| --- | --- |
| `account29`、`bill29` | 账号 7、8 各一行。账单 701、702、703 分别为 4 × 11、3 × 19、2 × 7。存储生成值为 44、57、14 |
| 701 | 金额 `-123456789012345678901234567890.12345678`，二进制 `00FF0100`，文本含补充字符、组合字符和两个尾空格。目标时间 `2024-02-29 23:59:59.123456`，源 datetime2(7) 的第七位为零 |
| 702、703 | 空串与零长度二进制区别于 NULL |
| `heap29`、`empty29` | 无键表五行，两个相同非空行、两个全 NULL 行和一个含空串的行。空表零行 |
| `lines29`、`recent30`、`echo29` | 全量结果分别为 3、2、5 行，筛选后合计 101，重复行次数保留 |

- 审批可空唯一约束放宽、重验原不受信任约束、共同日期范围、微秒精度及字符长度和排序语义。另测带原偏移的七位小数时间、UUID 网络字节、历史 rowversion、定长填充和 money。拒绝亚微秒损失及小数位超过 30 的列。
- F11 验证拒绝缺乏续接证明的 identity 和序列。试点使用应用提供的主键，二者记为 `not_applicable`。交接 `WRITES_OPEN` 后写入第二个 NULL 和 704、705 两笔账单。默认数量为 1，存储生成值为 33。两次插入间的恢复、重验与清理均被拒绝。
- R-T01 至 R-T19 覆盖中断、唯一认领等待、提交回复丢失、控制会话被终止、篡改回执、TRUNCATE、控制表和应用 DDL 隐式提交后中断。R-T08 在实体连接上切换为 WEAK 并验证拒读，未模拟分布式副本。R-T13 额外拒绝中断期间已被外部写入的表。无键表用加密暂存和整表回执验证发布。离线包另测断源和认证失败。
- V08 在 96 MiB 内存预算下暂停一个写事务，另一个工作连接单独完成三块。16,384 行各有 7168 字节二进制负载。首块分 1024 批写入，进程报告峰值 RSS 为 27,004,928 字节，阻塞时独立读取的 VmHWM 为 27,004,928 字节。该用例验证背压和内存上限，未测生产吞吐量。

本轮使用运维停写声明和独立源扫描。源端全程不变仍需独立审计。代理和多副本、现场权限、资源与日志容量、驱动分发和应用回归须另行确认。

## 复现

准备 Docker、`mcr.microsoft.com/mssql/server:2022-CU27-ubuntu-22.04` 及[锁定的 OceanBase 镜像和证书环境](../../targets/README.md)。测试仅操作新建的一次性实例，期间会断开连接、终止进程并修改数据。只保存完整成功的结果。

```sh
set -eu
umask 077
out=$(mktemp -d)
git archive HEAD | tar -x -C "$out"
cd "$out"
make acceptance ROUTE=sqlserver-oceanbase_mysql > pending.json
mv pending.json acceptance.json
```
