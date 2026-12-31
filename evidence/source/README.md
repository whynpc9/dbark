# P0 源端探测证据

对应 #3、T001 和 T002。2026-12-31 在 Linux/amd64 上运行 Go 1.27.4 构建的 `adapter-probe`。所有值均为合成值。下面的档案只覆盖表内的版本和模式，不能作为目标端或迁移线路的验收。

| 源端 | 客户端模块 | 文件 |
| --- | --- | --- |
| SQL Server 2022 Developer CU27，16.0.4295.3，兼容级别 160 | [go-mssqldb v1.12.0](https://github.com/microsoft/go-mssqldb/tree/v1.12.0)，BSD-3-Clause | [档案](sqlserver/profile.json) · [观察记录](sqlserver/evidence.json) |
| PostgreSQL 17.6，服务端版本号 170006，UTF8 | [pgx v5.14.1](https://github.com/jackc/pgx/tree/v5.14.1)，MIT | [档案](postgresql/profile.json) · [观察记录](postgresql/evidence.json) |

## 实测方法和边界

- [测试装置](../../cmd/adapter-probe/main_test.go)使用一次性测试 CA，镜像为 `mcr.microsoft.com/mssql/server:2022-CU27-ubuntu-22.04` 和 `postgres:17.6`。测试只在隔离环境中创建测试表和账号。两端均验证不受信的 CA 和主机名不匹配会阻断连接并记入 `tls_verify`，错误密码则记入 `authentication`。探测进程使用无测试表读取权限的账号。驱动、TLS 设置与 URL 范围见[连接实现](../../internal/source/connect.go)。
- [会话测试](../../internal/probe/session.go)保持一条观察连接，依次新建两个工作连接，回读并比较版本、模式、字符集、排序规则、加密状态和会话参数。主动取消和 1.5 秒超时分别测试。先观测到工作连接的活动请求，再检查客户端取消结果，随后在 3 秒观察期内确认活动请求消失。查询只按本轮工作会话编号计数，不采集其他会话的 SQL。
- [原生 SQL 和人工黄金值](../../internal/probe/values.go)覆盖 38 位十进制、补充平面字符、组合字符、尾空格、空串、NULL、空二进制、高位字节、UUID 和闰日。SQL Server 单独检查七位小数秒与原始偏移，PostgreSQL 单独检查六位小数秒与瞬间。两端各实际回读一行两个 8 MiB 的 ASCII 值，逐字节检查内容。这是已测载荷，不能据此推算引擎极限、内存上界或流式能力。
- [行流测试](../../internal/probe/stream.go)在读到部分结果后触发除零错误，要求 PostgreSQL 报 22012、SQL Server 报 8134。两条普通二进制行用于验证视图失效和复制所有权。[模拟源](../../internal/probe/contract_test.go)复用同一缓冲区并在关闭时清空它，同时覆盖取消、扫描错误、关闭错误和无损门禁的反例。
- [六平台构建记录](builds.json)列出实际导入库、构建工具链和可执行文件摘要。Linux 检查 ELF 导入和解释器，Windows 检查 PE 导入符号，macOS 检查 Mach-O 动态库。仅检查静态导入表，不能覆盖运行时加载或代替各平台真实连接测试。强一致路由、驱动预取内存、流式 LOB 和跨平台实测保持 `unverified`。

## 档案协议 v1

`profile.json` 中每项能力共用同一份 `environment`、`environment_fingerprint`、`profile_id` 和 `evidence_file`。用能力名查找同目录 `evidence.json` 中的 `observations`。每项记录的含义如下。

| 字段 | 解释 |
| --- | --- |
| `state` | `supported` 通过指定测试，`unsupported` 未满足契约，`unverified` 缺少证据 |
| `provenance` | `tested` 是实测结论，`documented` 记录范围或缺口。关键能力必须同时具备 `tested` 和 `supported` |
| `limitation` | 结论适用条件、数据类型或测试边界 |
| `verified_bytes` | 仅成功的大小测试携带此值，单位为有效载荷字节 |
| `verified_count` | 仅成功的数量测试携带此值，例如目标端的已测参数数量 |

`environment.driver.zip_sha256` 取自固定版本 Go 模块 ZIP 文件本身，`go_sum` 是 Go 的模块内容校验和。[归档测试](../../internal/source/driver_test.go)核对两者，探测程序再核对编入的模块、版本与校验和，拒绝本地替换。环境指纹描述组合和会话配置，不承担数据库实例身份认证。

所有摘要均为 SHA256 小写十六进制。环境指纹使用 [Go 结构定义](../../internal/profile/profile.go)中 `Environment` 的 `encoding/json.Marshal` 紧凑编码。证据摘要覆盖整个证据文件的字节，包含末尾换行。档案 ID 取 `profile_id` 置为空串后的 `Profile` 紧凑编码摘要，包含证据摘要。每次实测记录时间，档案 ID 随实测记录变化。哈希只绑定内容，外部信任与审批仍由操作流程提供。

## 复现

使用锁定依赖、Docker 和 Linux amd64 测试机，遵循[测试许可和环境要求](../../README.md#开发与测试)。以下命令从 #50 合并时的源码在新目录下生成证据，不改写已审阅的文件。验证当前源码时可将版本换成 `HEAD`。

```sh
out=$(mktemp -d)
git archive 38062b1 | tar -x -C "$out"
cd "$out"
mkdir results
make cross
cp bin/probe-builds.json results/builds.json
DBARK_SOURCE_EVIDENCE="$out/results" make integration
```

归档快照不带 Git 工作区元数据。相同工具链和源代码下可将 `results/builds.json` 中 Linux amd64 的摘要和两份观察记录的 `executable_sha256` 核对。其他平台只有交叉构建证据。测试镜像、数据库服务和私钥均不随档案分发。

## 文档依据

2026-12-31 查阅了 [SQL Server Linux TLS](https://learn.microsoft.com/en-us/sql/linux/security/encrypted-connections?view=sql-server-ver17)、[SQL Server 活动请求视图](https://learn.microsoft.com/en-us/sql/relational-databases/system-dynamic-management-objects/sys-dm-exec-requests-transact-sql?view=sql-server-ver17)、[PostgreSQL 17 TLS](https://www.postgresql.org/docs/17/ssl-tcp.html) 和 [PostgreSQL 17 会话统计](https://www.postgresql.org/docs/17/monitoring-stats.html)。文档用于确定配置和观测方式。支持结论依据上列实测记录。

直接驱动许可证见 [Microsoft](https://github.com/microsoft/go-mssqldb/blob/v1.12.0/LICENSE.txt) 和 [pgx](https://github.com/jackc/pgx/blob/v5.14.1/LICENSE)。本次 Linux 探测二进制另使用 civil（Apache-2.0），sqlexp、uuid、x/crypto、x/sync、x/text（BSD-3-Clause），pgpassfile、pgservicefile、puddle 和 shopspring/decimal（MIT），以及 YAML 解码依赖（MIT 和 Apache-2.0）。具体版本由 [go.mod](../../go.mod) 和 [go.sum](../../go.sum) 锁定。
