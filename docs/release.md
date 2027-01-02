# dbark v1 候选包操作手册

版本 `v1.0.0-rc.1`，仅供获授权的内部演练。当前实测客户端为 Linux amd64，Go 1.27.4，`CGO_ENABLED=0`。Windows、macOS 的 amd64 和 arm64 以及 Linux arm64 只有交叉构建记录，连接、取消和故障恢复均为 `unverified`，不生成这些平台的候选包。

## 选包和核对范围

每个包有独立的 `bin/dbark` 和 `bin/adapter-probe`，都含 SQL Server、PostgreSQL 两个源驱动，且只含表中的一个目标驱动。解压到不同的空目录。扩展包可单独使用，无需给基础包安装插件。终端不需要 Go、Python、Java、ODBC、数据库命令行客户端或容器运行时。

| 版本 | 两个源端的试点目标 | 额外条件 |
| --- | --- | --- |
| `base` | OceanBase CE 4.3.5.6 MySQL | 社区 MySQL 驱动，原生 TLS，直连可写用户租户，强读。未验证 OBProxy |
| `dm8` | DM8 244896 NORMAL，`COMPATIBLE_MODE=0` | 含 DM 驱动。另需 DBA 部署并管理本机 TLS 网关和后端链路。原生直连未通过服务端身份验证 |
| `kingbasees` | KingbaseES V009R002C012 pg 模式 | 构建时须提供经授权的 Gokb V009R004C019B0004 原始 ZIP。空串设置、数据库模式与主库身份须匹配实测条件 |

`support.json` 按线路列出来源版本、模式、驱动、验收记录摘要、批准范围及现场待办。`included=true` 的两条线路在本包内。六条路线均限合成小库的 `restricted_pilot`，数据库产品名相同不代表新版本、模式、集群、拓扑或业务负载已验收。跨库容灾、生产切换、权限交接和应用 SQL 回归须在现场单独验证。

`build.json` 中的探针摘要来自本次候选包实测。线路验收的 `pilot.source.profile_id` 和 `pilot.target.profile_id` 指向仓库中已审核的规划档案。重跑探测时观察时间和程序摘要参与档案标识，所以两次的 ID 可不同。构建时核对端点环境指纹、版本、模式、驱动及必要契约，并将每条线路的 `pilot.client.executable_sha256` 绑定到交付的 `dbark`。

**分发限制**　这三套包都只在本机构建。构建时按[模块与许可证清单](../evidence/release/licenses.json)逐一核对版本和归档摘要。`sbom.json` 列出实际链接的 Go 模块、版本、Go 校验和、归档 SHA-256 及许可证文件。`licenses/` 保存 Go 和已识别依赖的声明。`NOASSERTION` 表示未确认许可，包含项目自身以及涉及的 DM 或 Gokb 驱动。仓库未收录这两个驱动的再分发授权。构建成功、下载地址公开、驱动包哈希相同都不能替代授权。公开分发前，由负责人按精确版本、归档哈希、分发形式、范围和有效期逐项核实许可、源代码提供义务和通知文件，留存书面批准。未确认前，不向外发送二进制、驱动或归档。打包命令没有公开发布开关。

## 交付检查

1. 从独立可信渠道取得候选包摘要，先核对整个归档的 SHA-256。用 `umask 077` 解压到专用空目录，从该目录运行以下命令。包内校验和仅用于发现文件变化，不能证明来源。

```sh
sha256sum -c SHA256SUMS
bin/dbark version --verbose
```

2. 对照 `build.json` 核对版本、平台、适配器、协议、两个程序及模块锁文件的哈希。任一不符，或目标线路未包含，停止操作。候选版只增加构建时版本标识，未改变配置、计划、封存、离线包或恢复协议。继续旧作业仍须满足原计划、档案、审批哈希、目标归属和数据版本绑定，不能替换其写入策略。
3. 用测试专用凭据和 CA。源端可以用只读探测账号。目标探测会创建和删除对象、提交合成数据、触发冲突和断连，**仅在经授权的一次性回环测试库执行**。不得转发到业务库。数据库、角色和授权准备分别见[源端](../evidence/source/README.md)、[DM8](../evidence/dm8/README.md)及[金仓与 OceanBase](../evidence/targets/README.md)。下例使用基础包，DSN 由受控环境注入，输出目录必须尚不存在。

```sh
umask 077
bin/adapter-probe --source postgresql --dsn-env SOURCE_PROBE_DSN --ca-file source-ca.pem --out source-report
bin/adapter-probe --target oceanbase_mysql --disposable-loopback --dsn-env TARGET_PROBE_DSN --ca-file target-ca.pem --out target-report
```

4. 探测阻断、取消无法在服务端确认或有未验证的必要能力时，查明原因再运行。使用自己环境同一次测试的 `profile.json` 和相邻 `evidence.json`。包中的试点报告不能替代现场档案。将 `examples/` 下匹配的配置复制到新的私有作业目录，调整目标档案路径、映射、证书、限额和独立整库清单。密钥与敏感包分开保管。
5. 按[OceanBase](oceanbase-mysql.md)、[SQL Server 到 DM8](sqlserver-dm8-pilot.md)、[PostgreSQL 到金仓](postgresql-kingbasees-pilot.md)或[交叉线路](cross-routes.md)手册执行。已解压的用户跳过源码构建步骤。先审核目录、计划和 DDL，再审批封存结果。验证前保持停写和目标独占。取消后保留所有工件。遇到 `UNKNOWN`、归属漂移、源连续性中断或校验失败，禁止切换。核实旧会话与账本后，按原运行目录的恢复流程处理，禁止手改回执或直接重发数据。

## 程序迁移技能

`skills/manifest.json` 绑定同包 `dbark` 的版本与可执行文件摘要，列明五个技能及配套资料的 SHA-256、各知识卡引用的能力档案编号。构建时拒绝版本漂移、未打包的本地引用与未经核验的档案。技能文档随各版提供，实际可用的适配器和对象仍以本包 CLI 为准。见[离线操作和凭据隔离](prog-skills.md)。

## 估算迁移窗口

用目标规模、实际限额、网络和日志盘做全流程预演。记录源版本、行数和字节数、分区倾斜、最大值、并发槽、每阶段起止及阻塞原因。把停写确认、capture 预扫、spool、传输、装载、索引、约束、生成器、视图、独立全量验证、业务验收和回退决策都纳入窗口。

- 为每个阶段或可独立执行的表任务画出前置关系。共享写入槽、源读带宽、日志盘或排序空间时，按实际调度加入串行边，或用相同并发下实测的整体耗时。已含网络等待的写入耗时不能再加一次网络耗时。
- 按拓扑顺序计算 `完成时间(v) = 预演耗时(v) + max(前置任务完成时间)`。无前置任务时从零起算。各末端的最大值为执行窗口。另留一次已演练的失败协调、重做和回退决策时间，提前约定最晚撤销时刻。
- 举例，停写和预扫共 12 分钟。两个并行装载分支分别需要 28 和 17 分钟，前者的索引需 6 分钟，后者的约束需 9 分钟。两者完成后再用 5 分钟最终化，独立全量验证 18 分钟，业务验收 6 分钟。关键路径为 `12 + max(28+6, 17+9) + 5 + 18 + 6 = 75` 分钟。另留故障重做 10 分钟和回退决策 15 分钟，停写窗口至少 100 分钟。若只能串行执行两个分支，按相同假设需 126 分钟。
- [性能基线](../evidence/performance/README.md)用于识别瓶颈。单表合成数据的峰值不能直接推算现场整库耗时。若重试代价、磁盘峰值或最慢分支超过现场余量，先调整批次、并发或窗口并重演。

## 复现候选包

以下步骤只在构建机执行。使用已锁定的 Go、Python 3.10+、GNU Make 和受控模块缓存。真实验收另需取得相应测试镜像与许可。金仓需配置 `GOKB_ZIP`，真实验收另需 `DBARK_TEST_KINGBASE_SERVER`。DM8 和金仓扩展包须显式选择。

```sh
make baseline
make qualify EDITION=base
make release
make release EDITION=dm8
make release EDITION=kingbasees
```

- `make baseline` 在一次性 PostgreSQL 和 OceanBase 上做成对实测，成功才生成 `bin/baseline.json`。
- `make qualify EDITION=…` 从源码构建该版的两个程序，实连两个源和一个目标，检查证书、取消和事务，再分别跑两条线路的完整验收。正常迁移、恢复和校验直接使用待打包程序。只有构造故障的进程使用独立的 `dbarkfaults` 构建，归档中排除它。R-T03 在块中取消，R-T06 丢弃提交响应，R-T07 在未决提交上等待并中断协调，再次恢复后核对账本与完整结果。
- 结果写入 `bin/qualification-<edition>/{pilot,release}/`。保留并复核输出后再更新仓库 `evidence/` 下的对应记录。已有输出目录须先移走。只有通过的实测记录才能进入交付审查。
- `make release` 按已审阅的记录重建并核对两个二进制、模块锁、平台、静态导入、驱动和验收结果。只从清单取文件，逐项读回校验后生成 `bin/dbark-v1.0.0-rc.1-<edition>-linux-amd64-internal.tar.gz` 并打印摘要。命令不上传工件。若失败，不能沿用旧产物冒充本轮结果。
