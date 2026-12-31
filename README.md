# dbark

dbark 是用 Go 编写的离线全量迁移 CLI。当前处于 P0 可行性验证阶段，仅实现版本查询、配置检查与开发测试装置。数据库迁移线路的发布条件见 [PRD](PRD.md)。

## 构建与运行

使用 Go 1.26 或更高版本。CI 固定使用 Go 1.27.4。构建和使用 CLI 无需 Docker。

```sh
make build
bin/dbark version --verbose
bin/dbark check-config --config examples/migration.yaml
```

也可直接运行 `CGO_ENABLED=0 go build -trimpath -mod=readonly -o dbark ./cmd/dbark`。
`version --verbose` 列出当前二进制的版本、构建平台、Go 版本、可用的 VCS 信息、已编译适配器和协议版本。空数组表示没有编入适配器。

机器结果是 stdout 上的单个 JSON 文档。用 `--out FILE` 可写到新文件，已有文件会被拒绝。进度和错误只写 stderr。阶段成功与是否允许切换分别见 `status` 和 `ready_for_cutover`。

## 配置

复制 [样例](examples/migration.yaml) 到本地 `migration.yaml`。使用一个 YAML 文档，必填 `format_version: 1`、源和目标类型、各自的凭据引用、目标命名空间。例如

```yaml
format_version: 1
source:
  kind: sqlserver
  dsn_env: MIGRATE_SOURCE_DSN
target:
  kind: dm8
  namespace: MIGRATION_TARGET
  dsn_file: credentials/target
```

- `source.kind` 接受 `sqlserver`、`postgresql`，`target.kind` 接受 `dm8`、`kingbasees`、`oceanbase_mysql`。可解析类型不代表已验证支持。
- 每端只能选 `dsn_env` 或 `dsn_file`。前者是环境变量名，连接时才解析值。后者是绝对路径或相对配置文件的路径，指向不超过 64 KiB 的单行普通文件。禁止符号链接。Unix 下要求文件归当前用户所有且权限为 0400 或 0600。Windows 下要求归当前用户所有，访问授权仅限所有者、SYSTEM 和本机管理员组。请勿将连接串放进命令行、YAML 或版本库。
- `check-config` 检查格式和凭据文件，拒绝未知字段、重复字段、多文档、浮点数、空值和别名。它不会连接数据库、验证环境变量的实际内容或认证目标能力。
- 省略 `policy`、`verification`、`limits`、`security` 时按样例取默认值。已有对象和不支持项触发失败，默认禁止有损变更及自动接管，启用 full 校验、TLS 证书验证和敏感工件加密，关闭行值日志。资源值是起始配置，实际容量需实测。
- 当前版本要求 `policy.allow_lossy` 为 `false` 或省略。启用全局有损策略会返回退出码 2。降级需要针对具体对象、列和规则逐项审批。

## 退出码

| 码 | 含义 |
| --- | --- |
| 0 | 当前命令达成其阶段目标 |
| 2 | 用法或配置错误 |
| 3 | 预检或能力阻断 |
| 4 | 操作失败，可按已记录状态恢复 |
| 5 | 提交或 DDL 状态不明，必须协调 |
| 6 | 校验失败 |
| 7 | 工件、身份或安全检查失败 |
| 130 | 操作被中断 |

## 开发与测试

```sh
make test         # 进程级 CLI 测试和配置测试，无需容器
make integration  # 同时运行真实源库测试
make cross        # Linux、Windows、macOS 各 amd64 和 arm64
```

集成测试需要可用的本机 Docker Engine 和能运行 SQL Server 的 Linux amd64 环境。仅在接受 SQL Server Developer 开发测试许可的环境中运行。默认镜像为 `mcr.microsoft.com/mssql/server:2022-CU27-ubuntu-22.04` 和 `postgres:17.6`。可用 `DBARK_TEST_MSSQL_IMAGE`、`DBARK_TEST_POSTGRES_IMAGE` 指定受控镜像，镜像须自带相应的 sqlcmd 18 和 psql。

测试为每个实例生成随机凭据，仅向回环地址发布临时端口，使用容器内的原生 SQL 客户端独立查询，结束时删除本次创建的容器与匿名卷。sqlcmd 的 `-C` 仅用于测试容器内部的本地连接。交叉构建只验证编译能力，客户端实测范围单独记录。

## 依赖

依赖由 `go.mod` 和 `go.sum` 锁定。YAML 解码使用 `go.yaml.in/yaml/v3` v3.0.6（MIT 和 Apache-2.0），Windows ACL 检查使用 `golang.org/x/sys` v0.50.0（BSD-3-Clause）。测试镜像独立获取，不随 CLI 分发。
