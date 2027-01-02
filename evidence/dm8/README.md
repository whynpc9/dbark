# DM8 目标契约实测

对应 #4、#11、#12、#13、#14、#15、#16、#23 和 PRD 的 T001、T002、T003、T303。2027-01-01 在 Linux amd64 上用 Go 1.27.4 实测 DM8 单机，服务端构建号 `1-4-6-2024.10.09-244896-20119-ENT`，NORMAL、OPEN、兼容模式 0、UTF-8、16 KiB 页。两种写入路径都通过了认领、同事务回执、并发等待和丢失提交响应后的协调。

| 连接 | 结果 | 档案与观察记录 |
| --- | --- | --- |
| 隔离实例直连 | 退出 3。事务测试通过，服务端证书验证缺少证据 | [档案](direct/profile.json) · [记录](direct/evidence.json) |
| 同机 TLS 网关 | 退出 0。客户端验证网关证书链和 IP，后端仅走本机回环 | [档案](gateway/profile.json) · [记录](gateway/evidence.json) |

两组记录都保留 `native_tls_verify=unverified` 和 `redistribution_license=unverified`。客户端到网关的验证不覆盖网关到数据库的连接。两份档案都没有验收迁移线路、跨机接管或切换，不能直接授权生产使用。

[核心类型](../types/README.md)的 `core_types_v2` 覆盖 BIT、浮点位模式、日期、六位时钟和七位时间戳及原始偏移。`max_decimal_precision` 记录实测的 38 位十进制精度。`max_inline_row_bytes` 分别用固定和变长二进制列回读 7,900 字节，独立于 LOB 实验。连接时复核 `IFUN_DATETIME_MODE` 和 `TIME_MODE`。

`checked_projection` 用于检验目标隐式转换。[同一事务内的回读实验](../../internal/target/dm8/readback.go)向 `DECIMAL(38,8)` 写入两个九位小数，两个写入均报告影响一行。回读确认 `1.200000000` 精确保留，并检测到 `1.200000001` 被改变。回滚后独立会话确认两行都未提交。带[逐列转换](../transformations/README.md)的计划要求这项证据。

自 #13 起测量 `max_identifier_bytes`。[探测器](../../internal/target/dm8/schema.go)对带引号的 UTF-8 表名和列名分别实测，128 字节可在系统目录原样读回，129 字节返回 -2051。带引号的 `SELECT` 和内嵌双引号可读回，`ROWID` 作为列名返回 -2111。[v4 计划](../scope/README.md)要求这项证据。

自 #14 起测量 [`integer_structure`](../structure/README.md)。[隔离探针](../../internal/target/dm8/structure_probe.go)分别测试复合唯一约束和唯一索引，包括全空和部分空键。它还测试默认值、虚拟列、CHECK、添加外键时检查存量行、更新置空、级联删除和外键定义回读。

[自增与序列探针](../../internal/target/dm8/generator_probe.go)分别记录 `identity_explicit_insert` 和 `sequence_reseed`。探针在隔离库测试会话开关、历史值与首次自动取号、跨连接读取序列状态、修改续接值、显式 NULL 和默认取值。迁移时的审批、冻结与恢复见[自增列与序列续接](../generators/README.md)。

[普通视图探针](../../internal/target/dm8/view_probe.go)记录 `view_subset_v1`。它编译零行查询，创建测试视图，核对有符号整数除法、余数、聚合结果和 NULL 传播，并从本用户目录回读状态、定义存在性和直接依赖。迁移时的预检和验收见[普通视图](../views/README.md)。

自 #33 起，目标探测另外记录 `prog_*` 项目，新档案、函数清单和证据保存在[可编程能力与沙箱隔离](../programmability/README.md)。本目录的档案由已验收试点按编号绑定，保持不变。它们继续用于表迁移，但没有程序证据，不能用于程序编译和测试。

## DBA 运行条件

1. 使用获授权的一次性单机测试库。只开放本机 `127.0.0.1` 随机端口，设置专用登录角色和同名空 schema。不要连接业务实例。探测不创建用户，不修改全局参数，也不执行外部传入的 SQL。
2. 测试用户为 `DBARK_PROBE` 或带自定义后缀的同类账号。需能创建表、索引、序列和视图，使用 `DBMS_LOCK`、读取自己的目录及本用户的 `DBMS_METADATA.GET_DDL` 约束定义，以及查询下列动态视图。以下是本次隔离容器为已创建的测试用户授予的权限。视图可能暴露其他会话信息，DBA 应评估授权范围。探测只读取所需字段和自建测试对象的定义。

```sql
GRANT CREATE SESSION, CREATE TABLE, CREATE INDEX, CREATE SEQUENCE, CREATE VIEW TO DBARK_PROBE;
GRANT SELECT ON V$INSTANCE TO DBARK_PROBE;
GRANT SELECT ON V$DM_INI TO DBARK_PROBE;
GRANT SELECT ON V$SESSIONS TO DBARK_PROBE;
GRANT SELECT ON V$TRXWAIT TO DBARK_PROBE;
GRANT SELECT ON V$TRX TO DBARK_PROBE;
```

   要同时检查存储过程能力和沙箱，还需授予 `V$IFUN` 查询权限并创建另外两个账号，见[可编程能力的准备步骤](../programmability/README.md#dba-准备)。

3. 按[运行说明](../../README.md#dm8-目标端能力探测)准备凭据引用。直连的 URL 结构为 `dm://用户:密码@127.0.0.1:端口`。网关使用 `dm+tls`，从连接首字节开始协商 TLS 1.2 或更高版本，证书需含 IP SAN。不能将网关 URL 指向原生数据库端口。未受信的网关在登录前被拒绝。
4. 两把数据库会话锁分别使用当前 schema ID 的两倍及该值加一。须与其他应用的锁编号隔离。探测验证竞争、释放与重新取得，并确认有共享写入锁时不能转换为独占模式，释放后才可转换。随后在持锁会话上检查 schema 为空。每个新会话开始前会检查控制会话是否仍持锁。无法取得锁时档案会标明需要外部独占编排，并在建表前停止。控制器和写入会话的分工与故障测试见[目标归属与 DDL 恢复](../ownership/README.md)。
5. 清理只针对成功创建的随机 `DBK_` 前缀表和序列。中断、控制连接丢失或清理失败时检查 `cleanup`、`namespace_guard` 和 `controller_mutex`。请先用独立会话确认旧事务结束，再由 DBA 检查残留对象或销毁整个一次性实例。不要批量删除同名前缀的未知对象。

## 证据如何产生

- [会话与传输](../../internal/target/dm8/connect.go)固定地址，忽略外部服务名映射，关闭读写分离、结果缓存、驱动切换和驱动自动重连。每次物理连接重新核验模式、schema、字符集、会话时区和读写状态。断开代理后，原连接的查询失败，重建会话的配置与初始值相同。自动提交在事务外为 Y，事务内为 N。独立会话只看到旧事务已提交的记录。
- [并发测试](../../internal/target/dm8/concurrency.go)实际构造两个更新互相等待，观察到一个 DM -6403 死锁错误并检查回滚。取消和 1.5 秒超时分别在工作事务持有一行且等待另一行时触发。[连接包装](../../internal/target/dm8/transport.go)在取消时关闭网络连接，防止该版驱动在另一个协程并发清理语句。先通过 `V$TRXWAIT` 确认等待，再在阻塞事务仍持锁时通过 `V$TRX` 确认工作事务在 3 秒内消失，最后才清理。每次握手独用驱动连接器，避免协商属性与已有会话并发读写。
- [共享状态机](../../internal/target/claim.go)只在唯一认领成功后给回调提供同步 writer。任一写入错误、warning、短写、行数不符、缺少摘要或未正常到达 EOF 都阻止封存。回调返回后 writer 失效。[同一组测试](../../internal/target/contract/contract.go)也在模拟目标上运行。[DM8 适配](../../internal/target/dm8/transactions.go)在认领、每行数据与完成回执中分别由服务器写入会话和事务标识，完成时还核对同一事务内的行数。重复键只对 DM -6602 认领冲突进入新鲜回读，描述符不符时停止。
- [目录实验](../../internal/target/dm8/schema.go)在未提交 DML 后执行建表再回滚。两个效果均保留，故 `transactional_ddl=unsupported`。通过 `USER_OBJECTS` 和 `USER_TAB_COLUMNS` 回读状态。临时表改名后编号和列定义保持不变。同名同结构重建后 `OBJECT_ID` 改变。仅验证本次重建，不能推断编号永不复用。
- [精确值](../../internal/target/dm8/values.go)用固定合成输入，经显式类型转换和原生 SQL 格式化回读。覆盖 38 位十进制、带补充平面字符、组合字符和尾空格的文本、空串、空二进制、NULL、闰日、六位小数秒、原始偏移和 UUID 网络字节序。各写入路径使用两个不同的黄金记录。
- `maxRows=0` 通过有序读回 4097 行且正常 EOF 验证。参数数组在中间行触发唯一键冲突并返回错误，回滚前末行不存在。只有精度、回执、错误停止、并发与丢包测试都通过，`environment.settings.write_strategy` 才会选择 `parameter_array`。批量测试不完整而单行路径通过时选择 `prepared_row`。两条路径都不涵盖外部加载器。
- 本轮测试上限为 1024 个参数和 65536 字节的 ASCII SQL，分别验证最后一个参数改变结果、末尾表达式被执行。单行 BLOB 与 ASCII CLOB 各 8 MiB，按整值绑定，逐字节比对内容。`verified_count` 和 `verified_bytes` 记录实际测到的规模，不能推算引擎极限。Linux 的 `process_peak_rss` 取自发布前的进程高水位，含运行时和驱动开销。集成测试检查独立工作目录、HOME 和临时目录中没有遗留文件，未测量瞬时临时文件、驱动预取上界或流式 LOB。

## 故障轨迹

| 操作 | 独立观察及结果 |
| --- | --- |
| 认领后写入并让回调失败 | 其他会话在事务中和回滚后都看不到数据与回执，结局为 `rolled_back` |
| 首次正常提交，再用相同描述符认领 | 首次 `committed`，再次 `already_done`，回调没有重复执行 |
| 旧事务封存回执但不结束 | 新认领在唯一键上等待。旧事务提交后新认领冲突并跳过，旧事务回滚后新认领成功并写入一次 |
| 转发 COMMIT 后丢弃服务端回复 | [单连接 TCP 代理](../../internal/faultproxy/proxy.go)在前一条语句结束后启用，仅在收到转发请求后的真实回复字节时确认丢包。客户端得到 `unknown`，销毁连接。新连接读到匹配回执，协调得到 `already_done`，数据仅有一份 |

## 构建和复现

[六个平台构建记录](builds.json)包含工具链、二进制 SHA256 和导入表。仅 Linux amd64 进行了真实连接测试。默认构建不链接 DM8；启用 `dm8` 标签后检查 VCS 替换、模块版本和校验和。CI 运行模拟目标、故障代理、驱动锁定及交叉构建测试。DM8 实测需要单独准备已授权镜像。

- 使用 [Gitee 的 Go 模块镜像](https://gitee.com/chunanyong/dm/tree/v1.8.23)，模块 `gitee.com/chunanyong/dm` v1.8.23，驱动自报 8.1.4.200。模块 ZIP 的 SHA256 为 `2e394c2500561c1525bff6b0d7bfb23666cab08db831a82535d9589bd069c526`。[驱动锁定测试](../../internal/target/dm8/probe_test.go)比对模块归档和 Go 内容校验和。驱动源文件、镜像和编译产物均未随证据提交。
- 本轮使用[达梦镜像归档](https://download.dameng.com/eco/dm8/dm8_20241022_x86_rh6_64_single.tar)，SHA256 为 `97cc976b618e0eb75a20c831fb4e258c74ccc574ffa3e59b187c0c9bb90f019c`。镜像为 `dm8_single:dm8_20241022_rev244896_x86_rh6_64`，镜像 ID 为 `sha256:f745b299b7623ece3a82fcb072b259d8dad4c131ee4cda4c316a2da91dea79a7`。运行前检查测试授权和有效期。可用 `DBARK_TEST_DM8_IMAGE` 指定具备同等运行参数和 disql 路径的本地镜像，换版本后需重测。
- 2026-12-31 查阅[达梦 Go 编程指南](https://eco.dameng.com/document/dm/zh-cn/pm/go-rogramming-guide.html)、[DBMS_LOCK 包](https://eco.dameng.com/document/dm/zh-cn/pm/dbms_lock-package.html)和[锁等待分析资料](https://eco.dameng.com/document/dm/zh-cn/ops/troubleshooting-sql.html)。驱动原生证书校验限制见[锁定版本的 TLS 实现](https://gitee.com/chunanyong/dm/blob/v1.8.23/security/zzi.go)。文档用于选择测试条件，能力结论来自以上实测。

在拥有本地 Docker 镜像的 Linux amd64 测试机上，从包含 #71 修复的源码版本导出不带 Git 元数据的快照。两个目录下的 `executable_sha256` 均应与构建记录中的 Linux amd64 项一致。实测时间、峰值内存和档案摘要会随运行变化。

```sh
out=$(mktemp -d)
git archive HEAD | tar -x -C "$out"
cd "$out"
mkdir results
make cross TAGS=dm8
cp bin/probe-builds.json results/builds.json
DBARK_DM8_EVIDENCE="$out/results" make integration-dm8
CGO_ENABLED=1 DBARK_DM8_INTEGRATION=1 go test -race -count=1 -tags=dm8 ./internal/target/dm8
```
