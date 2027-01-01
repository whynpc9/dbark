# 迁移线路能力报告

每个单元格都要求独立的[验收记录](../PRD.md#14-验收清单与故障注入)。本页区分端点探测、线路实测和现场切换。交叉构建只证明客户端可以编译。

| 源端 | DM8 原生模式 | KingbaseES pg 模式 | OceanBase MySQL 租户 |
| --- | --- | --- | --- |
| SQL Server | [受限试点](pilot/sqlserver-dm8/README.md) | [受限试点](pilot/sqlserver-kingbasees/README.md) | 未验收 |
| PostgreSQL | [受限试点](pilot/postgresql-dm8/README.md) | [受限试点](pilot/postgresql-kingbasees/README.md) | 未验收 |

## SQL Server → DM8

**`restricted_pilot`**　适用于 SQL Server 2022 CU27、兼容级别 160 → DM8 244896 单机 NORMAL、`COMPATIBLE_MODE=0`、经验证的本机 TLS 网关，Linux amd64，Go 1.27.4，CGO 关闭。见[机器记录](pilot/sqlserver-dm8/acceptance.json)和[操作手册](../docs/sqlserver-dm8-pilot.md)。

- 已演练固定只读源、专用空目标、单列整数主键表、加密暂存的无键表、复合唯一键和外键、精确值、生成列、自增列、序列及子集视图的全量结果验证。另测整表换代、离线包、事务和 DDL 中断恢复。详见[类型](types/README.md)、[结构](structure/README.md)、[视图](views/README.md)和[故障实验](recovery/README.md)。
- 复合主键、无界大值、函数及其未解决依赖、名称冲突等仍会阻断。未获批的语义变化不能继续。业务账号、授权、触发器、函数替代、应用行为和切换决定须单独验收。
- 该结论仅覆盖隔离小库和记录中的故障边界。现场容量、代表性大表、生产语料、异机或高可用拓扑、其他版本及平台仍需各自证明。驱动再分发许可仍待核实。不得据此授权生产切换或宣称六条线路已交付。

## PostgreSQL → KingbaseES

- [独立验收与黄金值](pilot/postgresql-kingbasees/README.md)记录 PostgreSQL 17.6 → KingbaseES V009R002C012 pg 模式的 46 项实测，覆盖 PRD 第 14 章的规划、恢复、验证与安全检查。平台限 Linux amd64 隔离环境。
- [表、结构与视图实测](postgresql-kingbasees/README.md)说明类型、分区和继承展平、整数主外键、约束、正步长序列和普通视图的支持边界。无键表和复合主键使用加密暂存。PG 行帧限 1 MiB。
- 只接受 v1 停写声明和全量校验。缺少独立审计时无法保证源端始终未改动。上线前按[操作手册](../docs/postgresql-kingbasees-pilot.md)完成容量、业务语义和人工交接复核。

## 两条交叉线路

两条线路分别执行[验收矩阵](../internal/cmd/acceptance/cross.go)，每项都指向本次运行的测试。范围限 Linux amd64、Go 1.27.4、CGO 关闭，使用 `frozen_writes` 和全量校验。详见[操作步骤与审批条件](../docs/cross-routes.md)。

- [SQL Server 2022 CU27 → KingbaseES V009R002C012 pg 模式](pilot/sqlserver-kingbasees/README.md)验证 45 项。F07 为 PostgreSQL 分区和继承，标为不适用。仅接受可精确表示的时间，保留 rowversion 历史字节。拒绝 datetimeoffset、identity 及无界大值。
- [PostgreSQL 17.6 → DM8 244896 单机 NORMAL 网关](pilot/postgresql-dm8/README.md)验证 46 项，包括按物理关系读取分区和多重继承表。展平、可空唯一规则变化、无界文本和二进制收窄等须审批。超出实测范围的值会阻断。
- 两条线路均验证加密整表暂存、离线包、提交响应丢失、目录替换与交接保护。回执提交前后按各自目标的物理身份和事务账本协调。未开放无键表直传。现场容量、独立停写审计、应用回归、授权和高可用拓扑仍需单独核实。

## 端点证据

[SQL Server 和 PostgreSQL](source/README.md)、[DM8](dm8/README.md)、[KingbaseES 和 OceanBase](targets/README.md) 的探测分别记录连接、驱动、类型和事务能力。端点可连接或个别契约实测通过，不会自动改变上表中的线路状态。
