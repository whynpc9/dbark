# 目标端可编程能力与沙箱隔离

对应 [#33](https://github.com/whynpc9/dbark/issues/33) 和 [#32](https://github.com/whynpc9/dbark/issues/32)。2027-01-02 在 Linux amd64 上用 Go 1.27.4 实测三类目标。`adapter-probe` 在原有表迁移契约之外，用单独的沙箱账号记录存储过程、函数和触发器能力，导出实例上的内置函数名，并验证沙箱隔离。

| 实测环境 | 结果 | 档案、观察和函数清单 |
| --- | --- | --- |
| DM8 244896，NORMAL，`COMPATIBLE_MODE=0`，同机 TLS 网关 | 退出 0，`verified` | [档案](dm8/profile.json) · [观察](dm8/evidence.json) · [函数](dm8/functions.json) · [六平台构建](dm8/builds.json) |
| KingbaseES V009R002C012，pg 模式 | 退出 0，`verified` | [档案](kingbasees/profile.json) · [观察](kingbasees/evidence.json) · [函数](kingbasees/functions.json) · [六平台构建](kingbasees/builds.json) |
| OceanBase CE 4.3.5.6，MySQL 用户租户 | 退出 0，`verified` | [档案](oceanbase_mysql/profile.json) · [观察](oceanbase_mysql/evidence.json) · [函数](oceanbase_mysql/functions.json) · [六平台构建](oceanbase_mysql/builds.json) |

`verified` 只表示本次实例、账号和授权组合可以进入后续的 `prog compile` 与 `prog test`。它不说明某段程序译得对，也不授权生产切换。源端保护和无孪生库时的审批回放见[纯函数只读测试](readonly.md)。SQL Server 标量函数向 DM8 的实际批准、部署、故障恢复和全量复核另见[部署实测](dm8/deploy.md)。

触发器的实际编译、双端 DML、恢复与切换复核见[SQL Server 到 DM8 触发器验证记录](triggers.md)。

## 能力矩阵

下表全部来自实测，没有未验证项。限制条件和观察到的错误码见各自的档案与观察文件。

| 能力项 | DM8 | KingbaseES pg | OceanBase MySQL |
| --- | --- | --- | --- |
| `prog_language` | DMSQL | PL/pgSQL、SQL | SQL/PSM |
| `prog_multiple_result_sets` | 支持 | 不支持，改用游标 | 支持 |
| `prog_refcursor` | 支持，例程之间传递 | 支持，事务内有效 | 不支持 |
| `prog_procedure_out_parameters` | 支持 | 不支持，改用 INOUT | 支持 |
| `prog_procedure_inout_parameters` | 支持 | 支持 | 支持 |
| `prog_function_out_parameters` | 支持，不能从 SQL 调用 | 支持，返回记录 | 不支持 |
| `prog_default_parameters` | 支持 | 支持 | 不支持 |
| `prog_overloading` | 独立例程不支持 | 支持 | 不支持 |
| `prog_statement_triggers` | 支持，读不到受影响行 | 支持 | 不支持 |
| `prog_transition_tables` | 不支持 | 支持 | 不支持 |
| `prog_instead_of_triggers` | 仅视图 | 仅视图 | 不支持 |
| `prog_trigger_nesting` | 支持 | 支持 | 支持 |
| `prog_trigger_recursion` | 支持，无限递归报 -7057 | 支持，无限递归报 54001 | 不支持，报 1442 |
| `prog_routine_recursion` | 支持 | 支持 | 会话调高 `max_sp_recursion_depth` 后支持 |
| `prog_autonomous_transaction` | 支持 | 不支持 | 不支持 |
| `prog_commit_in_procedure` | 支持 | 仅在显式事务之外 | 支持 |
| `prog_exception_model` | 负数错误码 | SQLSTATE | 错误号与 SQLSTATE |
| `prog_dynamic_sql` | `EXECUTE IMMEDIATE` | `EXECUTE` 与 `format` | `PREPARE` |
| `prog_object_status` | `USER_OBJECTS.STATUS` | 不支持 | 不支持 |
| `prog_object_recheck` | `ALTER PROCEDURE ... COMPILE` | 语言校验函数，不检查内嵌 SQL 的对象名 | 不支持 |

另有 `prog_instance_mode`、`prog_function_list`、`prog_sandbox_workspace` 和 `prog_sandbox_isolation` 四项前提。金仓实例不是 pg 模式时，所有项目记为 `unsupported`，原因写明实际模式。测试用 `--dbmode=oracle` 初始化的真实实例验证了这一点。

## 创建成功不等于有效

三个目标都能创建调用时才失败的过程。探针在每个目标上分别创建错误过程，再用独立途径判断。

- **DM8** 过程引用不存在的表，创建后驱动返回成功。服务端其实附带警告 125，但锁定版本的驱动会丢弃它。本工具的[传输层](../../internal/target/dm8/transport.go)在沙箱会话中保留该警告。目录中的 `STATUS` 为 `INVALID`，调用报 -7160。正确的过程为 `VALID`，删除它依赖的表后变为 `INVALID`。重新编译报 -2106，补建表后再编译恢复 `VALID`。
- **KingbaseES** 关闭 `check_function_bodies` 后可以保存含语法错误的过程。`sys_object_status` 没有它的记录，所以目录状态不可用。改用 `plpgsql_validator` 和 `fmgr_sql_validator` 在不执行的情况下检查已保存的定义，能区分正确和错误的过程。PL/pgSQL 内嵌 SQL 引用的表不存在时，校验仍会通过，调用才报 42P01。
- **OceanBase** 过程引用不存在的表，创建时没有错误和警告，`DBA_OBJECTS.STATUS` 仍是 `VALID`，`ALTER PROCEDURE ... COMPILE` 也接受它，调用才报 1146。目录和重新编译都不能证明过程有效，必须实际调用并覆盖每个分支。语法错误和未声明变量会在创建时被拒绝。

## 沙箱隔离如何判断

[检查代码](../../internal/target/programs/isolation.go)分别对迁移命名空间和业务对象执行读取、插入、更新、删除、改表、建表和删表。

1. 每条语句先由沙箱账号执行，必须返回预先实测的那一个权限错误码。表不存在或语法错误的错误码不同，结果记为 `unverified`。
2. 同一条语句随后由对象的属主原样执行，必须成功。部分目标对不存在的对象也报权限不足，单看错误码不能证明测到了真实对象。
3. 再尝试绕行，包括在对方命名空间建例程和触发器、引用对方的视图、静态和动态 SQL 过程、切换角色或冒用定义者，以及新建命名空间。
4. 审计账号自身及 PUBLIC 的授权。最后由属主确认受保护的行没有变化，并确认沙箱已清空。

任何一条语句成功，或发现额外授权，`prog_sandbox_isolation` 记为 `unsupported`。其他意外结果记为 `unverified`。集成测试在三个目标上各放宽一次授权，确认档案转为受限。检查只反映探测当时的授权，调整授权后须重新探测。

隔离只针对数据库对象。DM8 沙箱账号可以看到 `UTL_FILE`、`UTL_TCP`、`UTL_SMTP` 等系统包，本次没有测试它们能否访问服务器文件或网络。`functions.json` 列出这些名字不代表允许调用，后续静态检查须单独拦截。CPU、内存和磁盘占用也不在检查范围内。

## 档案格式与兼容规则

- `format_version` 仍为 1。新档案增加 `programs`，其中 `version` 为 1，`restricted` 和 `restrictions` 由各能力项推导，读取时重新计算并比对，手工修改会被拒绝。
- 内置函数清单写入 `functions.json`，由 `functions_sha256` 和 `function_count` 绑定到档案。`names` 来自目录或逐个解析，`forms` 是逐条执行过的语法级函数，`packages` 是系统包例程。名称统一为小写。
- 没有 `programs` 的旧档案编号不变，已验收的表迁移线路继续有效，计划和恢复都不受影响。它们没有程序证据，一律视为受限，原因是 `programs_not_probed`。[已验收试点](../README.md)绑定的档案因此没有重新生成，新档案单独保存在本目录。
- 旧版本程序不认识新字段，会拒绝读取新档案。请用同版本的 `dbark` 读取。
- 后续命令应调用 `profile.Report.ProgramRestrictions()`，只有返回空列表才能继续。四项前提必须有支持的实测记录。`prog_object_status` 和 `prog_object_recheck` 可以是实测不支持，但不能是未知。证据或函数清单缺失时同样受限。

## DBA 准备

先按 [DM8](../dm8/README.md#dba-运行条件) 或 [KingbaseES 与 OceanBase](../targets/README.md#dba-准备)的说明准备迁移账号。再由 DBA 在同一个一次性实例上创建沙箱账号、业务账号和业务表。名称固定，密码使用随机值。探测程序不创建账号，也不修改授权。业务表只放 `(1,1)` 这一行，不要使用真实业务表。

DM8。沙箱和业务用户名可以加与迁移账号同类的后缀。

```sql
GRANT SELECT ON V$IFUN TO DBARK_PROBE;
CREATE USER DBARK_SANDBOX IDENTIFIED BY "随机密码";
GRANT CREATE SESSION, CREATE TABLE, CREATE VIEW, CREATE PROCEDURE, CREATE TRIGGER TO DBARK_SANDBOX;
CREATE USER DBARK_BUSINESS IDENTIFIED BY "随机密码";
GRANT CREATE SESSION, CREATE TABLE TO DBARK_BUSINESS;
CREATE TABLE DBARK_BUSINESS.DBARK_WITNESS (ID INT PRIMARY KEY, V INT);
INSERT INTO DBARK_BUSINESS.DBARK_WITNESS VALUES (1,1);
COMMIT;
```

KingbaseES。三个账号使用同一个 `dbark_probe` 数据库。新集群默认允许所有人在 `public` 和 `sysaudit` 两个 schema 建表，两处都要撤销，否则探测会判定沙箱不隔离。

```sql
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
REVOKE CREATE ON SCHEMA sysaudit FROM PUBLIC;
CREATE USER dbark_sandbox PASSWORD '随机密码';
CREATE SCHEMA dbark_sandbox AUTHORIZATION dbark_sandbox;
CREATE USER dbark_business PASSWORD '随机密码';
CREATE SCHEMA dbark_business AUTHORIZATION dbark_business;
CREATE TABLE dbark_business.dbark_witness (id int PRIMARY KEY, v int);
INSERT INTO dbark_business.dbark_witness VALUES (1,1);
ALTER TABLE dbark_business.dbark_witness OWNER TO dbark_business;
```

OceanBase。每个账号使用同名数据库。迁移账号另需 `ALTER`，用于证明同一条改表语句由属主执行会成功。

```sql
GRANT ALTER ON dbark_probe.* TO 'dbark_probe'@'%';
CREATE DATABASE dbark_sandbox CHARACTER SET utf8mb4 COLLATE utf8mb4_bin;
CREATE USER 'dbark_sandbox'@'%' IDENTIFIED BY '随机密码';
GRANT SELECT,INSERT,UPDATE,DELETE,CREATE,DROP,ALTER,INDEX,CREATE VIEW,CREATE ROUTINE,ALTER ROUTINE,EXECUTE,TRIGGER
  ON dbark_sandbox.* TO 'dbark_sandbox'@'%';
CREATE DATABASE dbark_business CHARACTER SET utf8mb4 COLLATE utf8mb4_bin;
CREATE USER 'dbark_business'@'%' IDENTIFIED BY '随机密码';
GRANT SELECT,INSERT,UPDATE,DELETE,CREATE,DROP,ALTER ON dbark_business.* TO 'dbark_business'@'%';
CREATE TABLE dbark_business.dbark_witness (id INT PRIMARY KEY, v INT);
INSERT INTO dbark_business.dbark_witness VALUES (1,1);
```

命令参数见[运行示例](../../README.md#可编程能力与沙箱探测)。沙箱必须为空，否则不做任何改动。探测结束时若观察记录提示需要人工检查，请由 DBA 核对随机 `dbk_` 前缀的对象，或销毁整个一次性实例。

## 函数清单的来源

- DM8 读取 `V$IFUN` 的不同名称和沙箱可见的 `SYS` 包例程。`V$IFUN` 不含 `COALESCE`、`SUM` 等语法级函数，这些逐条执行后记入 `forms`。
- KingbaseES 读取 `pg_proc` 中沙箱可以不带 schema 调用且有执行权限的函数，语法级函数同样逐条执行。
- OceanBase 的用户租户没有函数目录，`mysql.help_topic` 也为空。[候选名称](../../internal/target/programs/oceanbase_names.txt)来自对 4.3.5.6 服务端程序中全部标识符的一次实测筛选。每次探测都向当前实例逐个查询，未知函数报 1305，只保留能解析的名称。换版本后新增的函数不会出现在清单中，后续检查会把它当作未知函数。

## 复现

从随档案提交的源码导出干净归档，构建和测试步骤与 [DM8](../dm8/README.md#构建和复现)、[KingbaseES 与 OceanBase](../targets/README.md#复现)相同。`executable_sha256` 应与 `builds.json` 中的 Linux amd64 项一致。

```sh
out=$(mktemp -d)
rev=$(git log -1 --format=%H -- evidence/programmability/dm8/profile.json)
git archive "$rev" | tar -x -C "$out"
cd "$out"
mkdir results
make cross TAGS=dm8
DBARK_DM8_EVIDENCE="$out/results" make integration-dm8
# 结果在 results/gateway，构建记录在 bin/probe-builds.json
```

金仓和 OceanBase 改用 `DBARK_TARGET_EVIDENCE`，分别运行 `make cross TAGS=kingbasees` 加 `make integration-kingbasees`，以及 `make cross TAGS=oceanbase` 加 `make integration-oceanbase`。

SQL Server 到 DM8 的过程调用、约束分类、实库变异、逐项确认、部署恢复和独立切换清单见[存储过程验证记录](procedures.md)。
