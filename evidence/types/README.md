# SQL Server → DM8 核心类型与精度

对应 [#11](https://github.com/whynpc9/dbark/issues/11)、[PRD 第 6 章和 F01–F03](../../PRD.md)。2026-12-31 在 Linux amd64、Go 1.27.4、CGO 关闭、SQL Server 2022 CU27、DM8 单机 244896 上验证。DM8 为 NORMAL、原生模式、UTF-8、16 KiB 页、会话时区 UTC、`IFUN_DATETIME_MODE=0` 和 `TIME_MODE=1`。复现需要获授权的隔离实例，参见[目标探针和驱动锁](../dm8/README.md)及[源端探针](../source/README.md)。

## 审核和预检

下文为默认的精确值路径。需要改变现存值时，另见[逐列转换与损失报告](../transformations/README.md)。两类审批分别核对。

1. 按[运行说明](../../README.md)生成清单和首次计划。`objects[].type_mappings` 按列序号列出源类型、目标声明、规范类型、读取和绑定方式、所需实测能力、前置扫描、行为变化、损失策略、规则版本及裁决。原始字节长度、尺度、排序规则和可空性在同一对象的 `columns` 中。
2. 表的未来行为不同时，`behavior_changed=true`。缩小可接受的未来值域时，该列另有 `structural_narrowing=true`。对象返回 `override_required`，计划退出 3。审核具体变化后，把同意的各表 `type_approval_hash` 逐项加入配置的 `policy.type_approvals`。例如，以下片段中的占位符需替换为实际的 64 位小写十六进制摘要。

   ```yaml
   policy:
     allow_lossy: false
     type_approvals:
       - "<reviewed type_approval_hash>"
   ```

3. 用相同清单和新目录再次运行 `plan`。审批摘要绑定稳定表 ID、结构指纹、目标限定名、档案 ID 和批准前的有序列映射。摘要顺序不影响计划，重复、过期或多余的审批不能放行。已同意的行为差异保留在计划和校验报告中。审批方另行保存最终 `plan_hash`。这里的审批只接受结构行为差异，不能批准改变任何现存值。
4. `capture` 在冻结源上逐行检查全部列。加密清单的 `value_preflight` 按列记录检查行数、非空数、精确裁决和收窄标记。源值不能精确表示时退出 3，不发布封存文件。列错误用表 ID、列序号和规则定位，排查时对照审批计划。装载和独立校验重新读取源值、检查同一规则。目标全读不带来源分块条件。

## 映射边界

| SQL Server 声明 | DM8 声明和传输方式 | 必须满足的条件或披露 |
| --- | --- | --- |
| `tinyint`、`smallint`、`int`、`bigint` | `tinyint` 用 `SMALLINT` 和 0–255 检查，其余同宽 | 读取有符号 64 位载体，按声明校验范围。仍要求一个非空整数主键 |
| `bit` | `BIT`，显式绑定 0 或 1 | 回读只允许 0、1 或声明允许的 NULL，规范布尔单独标记 |
| `decimal`、`numeric` | `DECIMAL(p,s)`，精确文本和显式 CAST | 要求 `1 ≤ p ≤ 38`、`0 ≤ s ≤ p` 且档案实测精度足够。负尺度、超限和舍入均阻断 |
| `money`、`smallmoney` | `DECIMAL(19,4)`、`DECIMAL(10,4)`，源端 [CONVERT 样式 2](https://learn.microsoft.com/en-us/sql/t-sql/functions/cast-and-convert-transact-sql) | 校验源端缩放整数的正负极值。目标允许更宽的未来值域 |
| `real`、`float` | `DOUBLE PRECISION`，二进制浮点参数 | 此 DM8 版本的 REAL 拒绝最大单精度值。单精度精确扩展，回读要求能无误差还原 binary32。两种宽度都拒绝装载非有限数 |
| 有限长 `char`、`varchar`、`nchar`、`nvarchar` | `CHAR(n CHAR)`、`VARCHAR(n CHAR)`，原代码页往返检查和严格 UTF-16 解码 | 披露字节或 UTF-16 单元转字符计长。保留空串、尾空格、大小写和组合形式。额外补空格、无效编码或超预算阻断 |
| 有限长 `binary`、`varbinary` | 同长度 BINARY、VARBINARY，原始字节参数 | 固定宽度必须相等，变长允许非 NULL 的零字节值。固定列超出实测行内预算时拒绝规划 |
| `uniqueidentifier` | `BINARY(16)` | SQL Server 输出带连字符的规范文本，按网络顺序解码，独立用 RAWTOHEX 核对。披露排序变化 |
| [rowversion](https://learn.microsoft.com/en-us/sql/t-sql/data-types/rowversion-transact-sql) 和同义的 `timestamp` | `BINARY(8)` | 只保留历史字节，后续写入不会自动生成新版本 |
| `date`、`time(s)` | DATE、`TIME(min(s,6))`，显式 CAST | 日期范围 0001–9999。TIME 第七位必须为零，否则拒绝 |
| `datetime`、`smalldatetime`、`datetime2(s)` | `TIMESTAMP(3)`、`TIMESTAMP(0)`、`TIMESTAMP(s)` | 保留本地日历字段。旧类型按源可见毫秒或整分钟迁移，披露后续舍入规则变化 |
| [datetimeoffset(s)](https://learn.microsoft.com/en-us/sql/t-sql/data-types/datetimeoffset-transact-sql) | `TIMESTAMP(s) WITH TIME ZONE` | 保留 UTC 瞬间及原始分钟偏移。实测接受 −12:59 至 +14:00。检查本地和 UTC 年份，缺失的时区名称不推断 |

[DM8 日历与数据类型](https://eco.dameng.com/document/dm/zh-cn/pm/dm_sql-introduction.html)和 [SQL Server 日期类型](https://learn.microsoft.com/en-us/sql/t-sql/functions/date-and-time-data-types-and-functions-transact-sql)有差异。实测 DM8 会移动 1582-10-05 至 1582-10-14 的日历日期，故对涉及该区间的日期和时间戳预先拒绝。直接 CAST 时间戳可能丢失第七位小数秒。写入用 [TO_TIMESTAMP 和 TO_TIMESTAMP_TZ](https://eco.dameng.com/document/dm/zh-cn/pm/function.html) 的 `FF7` 格式，回读用固定宽度 TO_CHAR，带偏移值另加 `TZH:TZM`。

[网关档案](../dm8/gateway/profile.json)及其[观察记录](../dm8/gateway/evidence.json)分别给出 `max_decimal_precision`、`core_types_v2` 和 `max_inline_row_bytes`。实测单独的 BINARY 和 VARBINARY 各能往返 7,900 字节，8,000 字节的固定声明或变长值在该页配置下失败。以 7,900 为保守行内预算，计入 64 字节行头余量、每列 3 字节、固定槽及实际编码后的变长载荷。另检查配置和档案的单值与行上限。MAX 和 LOB 仍在范围外。

规划时先计算行头、每列开销、主键以及全部定长槽的最低占用，可空定长列也计入。以两列的表为例，扣除 64 字节行头、两列各 3 字节及 4 字节 INT 主键，余下 7,826 字节。`BINARY(7826)` 刚好满足预算，`BINARY(7827)` 或 `CHAR(7900)` 会被直接阻断，不能通过行为审批放行。若只有最大可能宽度超限，例如 `VARBINARY(8000)`，则披露结构收窄，获批后在封存时检查实际行宽。

## 编码及恢复兼容

没有逐列转换的[新计划](../scope/README.md)使用 `plan=4`，保留 v2 的 `sqlserver_dm8_core_v2` 和 `sqlserver_core_v2` 传输编码。规范编码为 `dbark-canonical-v2`，行摘要域为 `dbark-row-v2`。沿用[字段框架和多重集合算法](../verification/README.md)，列契约新增文本长度单位。标签 1–4 仍为无符号整数、有符号整数、定标十进制和原样 UTF-8 文本。十进制只可去除额外的零或补零，`1.0` 和 `1.00` 在同一尺度下等价。SQL NULL 与任意非空标记的零长度载荷分开。

| 标签 | 规范载荷 |
| --- | --- |
| 5 | 布尔单字节 00 或 01 |
| 6、7 | 大端 IEEE binary32、binary64。负零和两种无穷各自独立。同一宽度的所有 NaN 归为正 quiet NaN，十六进制分别为 `7fc00000`、`7ff8000000000000` |
| 8、9、10 | 原始二进制、16 字节 UUID、8 字节历史版本 |
| 11、12、13 | 日历日期、独立时钟、本地日期时间。使用四位年份和七位小数秒，日期时间用 T 分隔 |
| 14、15 | UTC 日期时间加 Z，或再附加原始 `±HH:MM`。标签 14 为通用瞬间语义，当前 SQL Server 的带偏移类型使用 15 |

`capture` 外层、`run`、`recovery`、块边界和桶沿用 v1 格式。v1 和 v2 计划的旧运行可读取 v1 校验报告，重新全量校验后写出带范围、结论和损失清单的 v3 报告。v1 计划只能使用 `sqlserver_dm8_basic_v1`、`sqlserver_basic_v1` 和 `dbark-canonical-v1` 组合，需保留原配置和原 profile。旧版不会获得新增类型能力。升级计划需重新规划、批准并封存，不可混用摘要。v1 和 v2 的手写向量分别见[基础列](../../internal/value/canonical_test.go)与[核心类型](../../internal/value/core_test.go)。

## 复现实验

- `make test` 和 `make test TAGS=dm8,oceanbase` 覆盖列声明、手写字节帧、哈希、能力缺口、过期批准、时间和十进制边界。20 列向量的列契约摘要为 `6c968f03ca6b4142747d2f017eb07900ad97ea0bf6e80727757981785f178643`，行摘要为 `a351ca887e3f7fd3cc31f0cac7f2009f916da1eaac1762f57ae9bde71bd7a4b4`。
- `make integration-types` 运行[真实双库 CLI 测试](../../cmd/dbark/types_dm8_test.go)。固定合成数据覆盖金额极值、38 位数、浮点极值、首末年份、闰日、负半小时偏移、空值及原始字节。五种时间越界和一条过宽记录在封存前阻断。三张表通过 full。独立客户端核对原生值，随后只改变偏移或历史版本，均返回 6。
- 下面的兼容实验另用 #57 合并后的程序生成 v1 运行。新程序读取原运行状态并重新验证，核对运行身份、列契约和源目标摘要。

```sh
v1=$(mktemp -d)
git archive f38eda0c85ad5e7e3be0ac4b3bbd91b0a67135e7 | tar -x -C "$v1"
make -C "$v1" build TAGS=dm8
DBARK_V1_ROOT="$v1" make integration-types
```
