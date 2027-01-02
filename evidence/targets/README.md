# KingbaseES 与 OceanBase MySQL 目标契约

对应 [#5](https://github.com/whynpc9/dbark/issues/5) 及 PRD T001、T002、T003。2027-01-01 为 [#30](https://github.com/whynpc9/dbark/issues/30) 重新测试 OceanBase，为 [#25](https://github.com/whynpc9/dbark/issues/25)、[#26](https://github.com/whynpc9/dbark/issues/26) 和 [#27](https://github.com/whynpc9/dbark/issues/27) 重新测试 KingbaseES。在 Linux amd64 上用 Go 1.27.4 分别构建并运行 `adapter-probe`。每份报告绑定自己的驱动、环境、程序和测试结果。所有会话使用新建的物理连接和原生 TLS。

| 实测环境 | 独立结果 | 档案与证据 |
| --- | --- | --- |
| KingbaseES V009R002C012，pg 模式 | 普通和多行参数 INSERT 均通过。空二进制需要专门编码。CREATE TABLE 可以回滚 | [档案](kingbasees/profile.json) · [观察](kingbasees/evidence.json) · [六平台构建](kingbasees/builds.json) |
| OceanBase CE 4.3.5.6，MySQL 用户租户 | 两种参数写入均通过。确认强一致读。CREATE TABLE 隐式提交，必须按目录协调 | [档案](oceanbase_mysql/profile.json) · [观察](oceanbase_mysql/evidence.json) · [六平台构建](oceanbase_mysql/builds.json) |

退出 0 表示这个环境满足本次契约。[六条迁移线路](../README.md)各自验收。探测不覆盖其他兼容模式、代理路由、分布式故障切换或其他客户端的真实连接。`ready_for_cutover` 保持 `false`。检查失败会保留档案、证据和未验证项并退出 3。命令参数错误或缺少破坏性测试授权时退出 2。

自 [#33](https://github.com/whynpc9/dbark/issues/33) 起，两个探针另外记录 `prog_*` 项目。新档案、函数清单和额外的账号授权见[可编程能力与沙箱隔离](../programmability/README.md)。本目录的档案由已验收试点按编号绑定，保持不变，继续用于表迁移，不能用于程序编译和测试。

## DBA 准备

只使用获授权的隔离实例，准备名称均为 `dbark_probe` 的数据库和专用账号，使用随机密码。URL 格式与传参方式见[运行示例](../../README.md#kingbasees-和-oceanbase-mysql-目标端能力探测)。只允许 `127.0.0.1` 和显式端口，证书需要对应的 IP SAN。禁止代理转发到业务实例。默认使用系统信任根，可用 `--ca-file` 指定 PEM 信任根。连接失败不会回退明文。探测程序只配置当前会话，建库、创建用户和服务端 TLS 由 DBA 或[一次性测试装置](../../internal/testkit/targets.go)负责。

### KingbaseES

使用 UTF-8、pg 模式和由测试角色拥有的同名空 schema。角色不应拥有超级用户、建库或创建角色权限，需能查看自身会话、锁和事务。在该数据库内由管理员执行以下建 schema 操作，账号另行配置。

```sql
CREATE SCHEMA dbark_probe AUTHORIZATION dbark_probe;
```

[金仓适配器](../../internal/target/sqlprobe/kingbase.go)在初始化前读取 `database_mode` 和 `ora_input_emptystr_isnull`，只接受 `pg` 与 `off`。每条连接都设置搜索路径、UTC、读已提交和语句超时，再核对身份、schema OID、角色、TLS、主库状态、只读标记、编码、模式、空串参数及空串表达式。驱动的环境配置可能改变连接行为，启动前清除 `KINGBASE_*`（凭据引用 `KINGBASE_DSN` 除外）、`KCITZ`、`KCIGEQO`。

[PostgreSQL 表迁移](../postgresql-kingbasees/README.md)的探针覆盖 63 字节标识符、38 位定点小数和 `kingbase_basic_v1`。新增 `kingbase_types_v2` 独立测试 1000 位整数、数值 NaN、微秒时间与跨时区瞬间、24 时、UUID、空二进制、Unicode 和含高精度数字及重复键的 JSON 与 JSONB。`kingbase_structure_v3` 在隔离事务内验证可空唯一键、主键、CHECK 和外键的违规拒绝、级联删除、存储生成列、复合索引、视图结果及共享缓存序列。回滚到保存点后 `setval` 写入的位置仍然可见。试取号仅限隔离探针。两端会话均核对 `DateStyle=ISO, YMD`。迁移使用单行预编译写入，独立检查每条物理连接的空串设置、相关角色和数据库默认值及原生表达式。缺少本轮所需实测证据的旧档案会阻断计划。

直接绑定零长度字节切片时，原生 SQL 检测到 NULL。档案保留 `direct_empty_binary=unverified`。金仓黄金记录改用十六进制文本参数和数据库端 `decode` 写入 bytea，零长度、零字节、非空值和 NULL 可区分。大二进制测试只覆盖非空直接绑定。COPY 默认关闭。

### OceanBase MySQL

直连用户租户的 OBServer。一次性机器需提供 MySQL 模式、utf8mb4 和可写主租户。以下为测试装置在该租户内的授权。系统视图含会话和锁信息，DBA 应先确认可见范围。探测不读取其他会话的 SQL 文本。

```sql
GRANT SELECT,INSERT,UPDATE,DELETE,CREATE,DROP ON dbark_probe.* TO 'dbark_probe'@'%';
GRANT SELECT ON oceanbase.DBA_OBJECTS TO 'dbark_probe'@'%';
GRANT SELECT ON oceanbase.DBA_OB_TENANTS TO 'dbark_probe'@'%';
GRANT SELECT ON oceanbase.DBA_OB_TABLE_LOCATIONS TO 'dbark_probe'@'%';
GRANT SELECT ON oceanbase.GV$OB_LOCKS TO 'dbark_probe'@'%';
GRANT SELECT ON oceanbase.GV$OB_TRANSACTION_SCHEDULERS TO 'dbark_probe'@'%';
```

[OceanBase 适配器](../../internal/target/sqlprobe/oceanbase.go)核对登录用户、数据库及唯一可见租户的名称、ID、USER、PRIMARY、NORMAL 和 MYSQL 状态。档案保存租户 ID 和名称的 SHA256，省略原名。每个新会话设置并回读 `ob_read_consistency=STRONG`、可写状态、自动提交、读已提交、UTC、utf8mb4、严格模式以及查询和事务超时。独立会话在提交前后验证可见性。本次为单机 MINI 实例，未覆盖 OBProxy 和滞后副本。

针对 [go-sql-driver/mysql v1.11.0](https://github.com/go-sql-driver/mysql/tree/v1.11.0) 核对了 `dsn.go`、`connector.go`、`packets.go` 和 `infile.go`。使用固定 TCP 地址和校验服务端的 TLS，禁用明文回退、明文及旧密码插件、参数插值、多语句、时间自动解析和匹配行计数。启用 `rejectReadOnly`，按服务端配置读取包大小，丢弃驱动日志。该版本即使 `allowAllFiles=false` 也会声明客户端本地文件能力。探测进程不注册文件或读取器，只执行固定 SQL。LOAD DATA、LOCAL 和外部加载器默认关闭，均无账本保证。实测小数精度截断时 `@@warning_count` 可能为零，写后立即使用 `SHOW COUNT(*) WARNINGS`，非零即拒绝。

[迁移会话](../../internal/target/obdriver/session.go)与探针共用连接初始化。开启 `ANSI_QUOTES`、`NO_BACKSLASH_ESCAPES`、严格模式、`utf8mb4_bin` 和 `READ-COMMITTED`，查询和事务上限均为 24 小时，行锁等待为 2.2 秒。[实测边界](../../internal/target/sqlprobe/oceanbase_limits.go)包括 64 字节表名、16384 字节完整二进制索引键、`DECIMAL(65,30)` 和存储生成列。逐项确认名称或索引多一字节、精度 66、小数位 31 以及违反布尔 CHECK 时服务器拒绝。`transactional_ddl` 必须有隐式提交的实测记录。迁移需要新档案，使用[独立空库和迁移权限](../../docs/oceanbase-mysql.md)，当前装载策略为 `prepared_row`。

## 故障与精度证据

- [两把会话锁](../../internal/target/sqlprobe/schema.go)先于建表。金仓按实际 schema OID 配合第二个键 1、2 调用 `pg_try_advisory_lock`，从 `pg_locks` 验证。OceanBase 以租户 ID、数据库名和键序号调用 `GET_LOCK`，用 `IS_USED_LOCK` 核对持有会话。两边均验证竞争、释放、转移、重新取得和同时持有。清理仅删除本次创建的随机表，确认空库后显式释放两把锁。控制失效时停止开新会话、提交和清理。没有超时抢占，需先由 DBA 确认旧事务结局或销毁整个测试实例。
- [同一套契约](../../internal/target/contract/contract.go)在两个适配器上分别用单行和多行预编译 INSERT 运行。[写入测试](../../internal/target/sqlprobe/transactions.go)核对服务器事务与会话 ID、影响行数、警告、回滚和回执。故意让多行语句的中间记录违反唯一约束，确认不会封存部分结果。多行路径缺少证据时只保留已验证的单行路径。
- 让旧写事务经[单连接 TCP 代理](../../internal/faultproxy/proxy.go)保持未提交状态。新写事务的唯一认领必须等待，通过 `pg_blocking_pids` 或 `GV$OB_LOCKS` 在第三条连接上观察阻塞关系。旧事务提交后，新事务得到匹配回执并跳过回调。旧事务回滚后，新事务认领并仅写入一次。
- 在最后一条事务检查结束后启用代理故障。COMMIT 被转发，收到的首个服务端回复被丢弃。客户端进入 `unknown`，用新连接协调得到 `already_done`，回调没有重放。独立核对已提交行与回执。
- [并发实验](../../internal/target/sqlprobe/contention.go)包含断线重连、真实死锁及取消。两个更新形成环，识别单个死锁受害者后检查两边回滚。取消和 1.5 秒客户端超时都要先观察阻塞关系，随后在 5 秒内确认工作事务消失、原阻塞事务仍在，并检查数据未变。OceanBase 的 `ob_trx_lock_timeout` 设为 2.2 秒，断开客户端后服务端可能继续等待。结果只覆盖这种有服务端时限的行锁等待。
- [黄金值](../../internal/target/sqlprobe/values.go)包括 38 位十进制文本、中文与补充字符、组合字符、尾空格、空串、NULL、UUID 网络字节、闰日和微秒。偏移由本地时间和独立分钟列保留，未宣称原生时间类型能存储原始偏移。两条写入路径均用数据库原生表达式回读。
- 上限是实际测到的样本规模。检查 4097 行有序结果和 EOF、1024 个绑定参数、64 KiB SQL、同一行各 8 MiB 的二进制和文本，并逐字节比对。Linux RSS 为进程高水位。临时目录无遗留文件不证明从未写临时文件。流式大值、驱动预取上界和跨平台真实连接均为 `unverified`。

## 驱动与构建锁定

资料和安装介质核对日期为 2026-12-31。厂商说明用于选定接口和测试条件，支持结论以本目录的独立实测为准。

- 金仓驱动来自[电科金仓下载中心的 GOLANG 分类](https://www.kingbase.com.cn/download.html#drive)，选用 [KingbaseES_V009R004C019B0004_GOLANG.zip](https://kingbase.oss-cn-beijing.aliyuncs.com/upload/KESV9-baseline/sqlserver/V009R004C019/KingbaseES_V009R004C019B0004_Interface/GOLANG/KingbaseES_V009R004C019B0004_GOLANG.zip)。原始 ZIP 实测 SHA256 为 `4dc11d4a114737e83554acb8efba3cf71067d93aab0cd601693cb77e1a06eee6`。下载页归在 V9R4C19 的 SQL Server 兼容版下。本轮以这份源码实连 V9R2C12 的 pg 模式，其他模式尚未验证。再分发许可为 `unverified`，需人工核实，仓库未收录厂商源码、程序、镜像或授权文件。
- [构建辅助程序](../../scripts/with-gokb.py)只接受哈希相符的原始 ZIP，将其中未修改的 `golang/kingbase.com/gokb` 包装为临时本机模块源。内部版本标记为 `v0.0.0-kes.9.4.19.4`。通过临时 mod、sum 和 overlay 接入[厂商接口](../../internal/target/kbdriver/_gokb.go)，使用 Go 自带的模块验证。档案中的 ZIP SHA256 对应厂商原包，`go_sum` 对应模块文件内容。Go 模块缓存会保留编译依赖，仅在获授权的构建环境运行。生成的程序无 Python 运行时依赖。
- 同时试过 [V009R002C017B0006 原包](https://kingbase.oss-cn-beijing.aliyuncs.com/upload/KESV9-baseline/oracle/V009R002C017/V009R002C017_Interface/GOLANG/KingbaseES_V009R002C017B0006_GOLANG.zip)，SHA256 为 `b92fbbe9ceb9a73b6c341ab940403e2a7bf920e04ed2a4e9a4f588f16a37f49d`。在 Go 1.27.4、CGO 关闭时，darwin/amd64 的 `d_unix.go:19` 报 `undefined: syscall.TCP_KEEPCNT`，darwin/arm64 可编译。该候选未用于本目录发布的能力档案。
- OceanBase 使用 [go-sql-driver/mysql](https://github.com/go-sql-driver/mysql/releases/tag/v1.11.0) v1.11.0，MPL-2.0，Go 模块 ZIP SHA256 为 `8dec3a0e7bf03757224eefc6131683193ee0c5547be60118ea43d1382caf7a41`。参阅 [OceanBase 单机测试说明](https://www.oceanbase.com/docs/common-oceanbase-database-cn-1000000002012693)、[锁视图](https://docs.oceanbase.com/oceanbase-database/gv-ob_locks-mysql-compatible-mode)和[会话锁释放](https://docs.oceanbase.com/oceanbase-database/V4.3.5-release_lock-mysql-compatible-mode)。
- 两个锁定驱动各自通过 Linux、Windows、macOS 的 amd64 和 arm64 交叉构建，`CGO_ENABLED=0`。构建检查核对实际链接的驱动版本与内容校验和、ELF 静态属性、PE 和 Mach-O 导入表、可执行文件 SHA256。只在 Linux amd64 上执行了完整契约，构建成功不代表其他平台能连接或恢复。

## 复现

在 Linux amd64 准备 Go 1.27.4、Python 3.10+、Make、本地 Docker 和足够的内存与磁盘空间。集成命令不拉取镜像，不接收外部数据库管理员凭据。测试容器只向本机回环发布随机端口。测试结束后移除本次创建的容器及匿名卷。

1. 从[金仓下载中心](https://www.kingbase.com.cn/download.html)取得获授权的服务端和上述 Gokb ZIP。本轮使用 [V009R002C012B0003 Linux x86-64 安装介质](https://kingbase.oss-cn-beijing.aliyuncs.com/upload/KESV9-baseline/oracle/V009R002C012/KingbaseES_V009R002C012B0003_Lin64_install.iso)，ISO SHA256 为 `aac6af30073504c42f5f3bdedb02b59b162f998cec489eb1acfd0fdfc6addeb2`。指定完整的 Server 目录，含可执行的 `bin/initdb`、`bin/kingbase`、`bin/ksql`、有效的 `bin/license.dat`、`lib/libkci.so.5` 及其他运行库。使用本地 `postgres:17.6` 作为 Linux 基础镜像，仅用其普通用户和基础运行库。测试程序只读挂载 Server，复制到私有容器后运行金仓自带的 initdb、kingbase 和 ksql。
2. 准备 `quay.io/oceanbase/oceanbase-ce:4.3.5.6-106000012026040916`，本轮 manifest 摘要为 `sha256:31086a6900c21c479c2bcd942b6a28c53b17a51f4e9b9eb8eafcc596adfcd2e3`。使用 MINI 默认资源配置。仅测试装置在新容器内安装一次性证书、启动 TLS 和创建用户，探测进程没有系统租户凭据。
3. 从干净源码归档运行，确保没有本机 Git 元数据。两个 `builds.json` 各自对应一个标签。各自 Linux amd64 的 SHA256 应与 `evidence.json` 中程序哈希相同。时间、RSS、租户 ID 及相关摘要可能变化。

```sh
export GOKB_ZIP=/path/to/KingbaseES_V009R004C019B0004_GOLANG.zip
export DBARK_TEST_KINGBASE_SERVER=/path/to/Kingbase/Server
out=$(mktemp -d)
# 分别使用随各自档案提交的源码。
rev=$(git log -1 --format=%H -- evidence/targets/kingbasees/profile.json)
git archive "$rev" | tar -x -C "$out"
cd "$out"
mkdir results
export DBARK_TARGET_EVIDENCE="$out/results"
go mod download
make cross TAGS=kingbasees
make integration-kingbasees
cp bin/probe-builds.json results/kingbasees/builds.json
CGO_ENABLED=1 DBARK_KINGBASEES_INTEGRATION=1 DBARK_OCEANBASE_INTEGRATION=1 \
  python3 scripts/with-gokb.py go test -race -count=1 -tags=kingbasees,oceanbase ./internal/target/sqlprobe
```

最后一条命令单独检查竞态和失锁。它故意放弃命名空间锁，确认旧写事务无法提交、新会话无法启动、清理被拒绝。只有整个测试容器会被销毁。竞态检测需要 CGO，结果不参与无 CGO 可执行文件指纹。

复现 OceanBase 的程序指纹时，从仓库根目录另建干净归档。

```sh
out=$(mktemp -d)
rev=$(git log -1 --format=%H -- evidence/targets/oceanbase_mysql/builds.json)
git archive "$rev" | tar -x -C "$out"
cd "$out"
mkdir results
export DBARK_TARGET_EVIDENCE="$out/results"
go mod download
make cross TAGS=oceanbase
make integration-oceanbase
cp bin/probe-builds.json results/oceanbase_mysql/builds.json
```
