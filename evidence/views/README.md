# SQL Server → DM8 普通视图

对应 [#23](https://github.com/whynpc9/dbark/issues/23)、[PRD §5.3、§5.4、F09、F12、T303](../../PRD.md) 和[语法裁决](../../docs/adr/0001-view-subset-v1.md)。本次实测使用 SQL Server 2022 CU27 与 [DM8 244896 单机原生模式](../dm8/README.md)。其他数据库组合仍需各自的目录绑定、目标规则与实库验收。

## 如何审阅计划

1. 用 [inspect 和 plan](../../README.md#sql-server--dm8-检查与规划) 生成清单及审阅计划。源库需要能读取视图、定义和 `sys.sql_expression_dependencies`。创建视图时须启用 `ANSI_NULLS` 和 `QUOTED_IDENTIFIER`。检查 `inventory_complete` 和权限缺口。
2. 逐个核对 `objects[].view_plan`。`source_parsed` 指源语法通过，`references_bound` 和 `semantics_supported` 对应实际采用的转换。`dependencies` 为直接依赖的源对象 ID，`columns` 为有序目标列。查看 `view_order` 及 `ddl.sql` 的最终建视图顺序。目标尚未执行任何 SQL。
3. 对阻断项，按 `view_id` 在清单中定位原对象。`failure` 记录构造、原因、从 1 开始的行列和原 UTF-8 定义中左闭右开的字节范围。目录级失败可能只有对象级位置。`source_failure` 保留改写前的解析问题。请在源库受控环境中查看对应原文。按 `actions` 修正定义、提交允许的人工覆盖，或按[逐对象排除流程](../scope/README.md)批准排除。排除依赖对象不会自动排除其消费者。
4. 使用含 `view_subset_v1` 实测能力的目标档案。迁移账号要有 `CREATE VIEW`，可读本用户的 `USER_OBJECTS`、`USER_TAB_COLS`、`USER_VIEWS` 和 `USER_DEPENDENCIES`。批准最终计划后，按[封存与装载流程](../../README.md#sql-server--dm8-封存与装载)操作。

清单保留原定义的 SQL Server SHA-256 和通过筛选的词法单元。注释、任意字符串常量和被拒绝的语句原文不写入清单。对象名、数值、表达式、审批说明、计划和 DDL 仍是受限工件。禁止在审批说明中放入业务数据、密钥或连接串。

### 定位有歧义的函数引用

[试点 F09](https://github.com/whynpc9/dbark/issues/71) 中，SQL Server 2022 CU27 对普通视图中的标量函数调用同时给出本库 `referenced_id` 和 `is_ambiguous=1`。此时查阅清单 `dependencies` 中的 `ambiguous_function`，可按 `object_id` 逐个定位候选函数。计划 `bindings` 仍为 `unresolved`，不分配目标名。自动转换、人工覆盖和单独排除函数均不能放行该视图。带服务器名、数据库名、由调用方决定或没有目录 ID 的引用不按名称推断。

[实库回归](../../internal/plan/views_sqlserver_test.go)验证单函数、同一视图内两个不同函数、CTE 调用及带数据库名的引用。[结构回归](../../internal/catalog/structure_test.go)核对 DEFAULT、CHECK 和计算列中目录已确定的函数依赖。函数本身仍不支持迁移。

## 自动转换边界

[绑定器](../../internal/plan/view_bind.go)只在目录已经确认的依赖中解析表和列。引用的对象集合必须与目录一致。星号按来源顺序和列序号展开，核对视图的列名、列数及类型后使用带引号的目标物理名。连接条件只能看到此处已引入的来源。未解析、越过审批范围、跨库、动态数据源、UDF、索引视图及循环依赖都不能自动执行。视图依赖已批准的有损列转换时也会阻断。

| 构造 | 当前规则 |
| --- | --- |
| 单层 SELECT | 支持别名、单表、无 FROM 的常量、INNER JOIN、LEFT JOIN、WHERE 及按依赖排序的普通视图。子查询、CTE、集合、窗口、分页、APPLY 等需要处置 |
| 基础列 | 支持整数、BIT、精确十进制、DATE、有限长字符和二进制、UUID 投影，底表的类型及审批要求继续生效 |
| 谓词和 CASE | 整数、同精度同标度十进制和日期的受控比较，三值逻辑、IS NULL、IS NOT NULL、简单及搜索式 CASE。结果分支须类型兼容，文本比较和文本分组缺少排序规则等价证据 |
| 算术和 CAST | 整数加减乘除及余数须有 INT 或 BIGINT 操作数。保留运算树和整数除法。允许受控整数转换、DATE 同型转换和可证明不丢精度的十进制扩宽 |
| 拼接 | 同族变长文本且排序规则一致，声明总宽度不超过源非 MAX 上限。只允许空串、空格和单个 `- / : . , _` 分隔符常量。用 CASE 显式传播 NULL，避免目标把 NULL 当作空串 |
| 分组及聚合 | 精确数值分组。COUNT 转回 INT。整数 SUM 和 AVG 按源返回宽度检查，AVG 用整数和除以非空计数并用 NULLIF 处理全空组。十进制 SUM 保留标度。MIN 和 MAX 限精确数值和日期 |

[类型规则](../../internal/plan/view_expr.go)按表达式节点检查。SQL Server 聚合消除 NULL 时允许结构化消息编号 8153，其他消息、第二结果集和 SQL 错误均阻断。目标按原生模式验证负数除法、余数以及平均值向零截断。无法判定隐式转换、输出契约或目标能力时不能放行。

## DBA 覆盖示例

如果源视图使用非递归 CTE 从表中投影一列，可将其改写成直接查询。先在审批环境验证两种定义，记录测试结果。下列 JSON 的 ID 和定义摘要请从审阅计划复制。`target` 必须等于 `target_name`，`dependencies` 和 `columns` 复制自 `view_plan`。依赖采用稳定 ID，SQL 使用已映射的目标名。

```json
{
  "view_id": "<视图稳定 ID>",
  "source_definition_sha256": "<definition_digest>",
  "grammar": "view_subset_v1",
  "target": "\"DBARK_PROBE\".\"manual23\"",
  "sql": "SELECT \"qty\" FROM \"DBARK_PROBE\".\"items\"",
  "dependencies": ["<items 的稳定 ID>"],
  "columns": [{"name": "qty", "type": "INT"}],
  "approval_ref": "DBA-23",
  "reason": "内联单次引用的非递归 CTE，保留原投影和重复行",
  "test_record": "QA-23"
}
```

用 `sha256sum view.json` 读取文件原始字节摘要，在现有配置中合并以下字段。文件相对 YAML 所在目录解析。单个文件上限 1 MiB，总计 8 MiB。每个视图只允许一份覆盖。`approval_ref`、`test_record` 是外部记录编号，工具不会访问审批系统。

```yaml
policy:
  views: view_subset_v1
  view_overrides:
    - file: view.json
      sha256: "<文件的 64 位小写十六进制 SHA-256>"
verification:
  views: result_validated
```

覆盖只接收单条受控 SELECT。使用双引号标识符及 `||` 拼接。工具重新解析、绑定、检查类型并从树渲染，拒绝 CREATE、DML、多语句、非白名单函数、未知目标以及依赖或输出不符。覆盖不能解除对危险依赖的阻断。重新生成计划，在新目录复核 DDL、`override_sha256`、目标名称及审批摘要。变更文件字节后原配置失效，修改摘要、语法版本、源定义、映射或验收等级需重新审批。完整离线包导入、恢复与复验同样核对配置和覆盖文件。

## 发布、恢复与验收

- 基础表就绪后，装载首行前以零行 CTE 在目标编译每个 SELECT 和它的依赖链，核对列顺序。无键直传表使用当前私有暂存表。缺权限、预检失败或超出实测语句预算会阻断。预检只验证查询和输出列，最终建视图仍需成功。
- 表、约束和取号状态完成后，按批准顺序执行 CREATE VIEW。回读有效状态、物理 ID、列、直接依赖及服务端规范化定义，并将指纹和 ID 写入 `DDL_STEPS`。恢复只接受已验证的发布前缀。复验前后重新核对，重复创建、同名替换及定义漂移不得沿用旧结果。
- 实测 DM8 不支持本工具的视图改名发布方式。若已提交 CREATE，但物理 ID 尚未记入账本，重启时遇到同名对象将停止。保留运行目录和目标现场，核对 `INTENT` 及数据库审计记录。使用新的独占空目标重新审批和迁移，勿手改账本、覆盖或删除未知对象。
- 默认 `verification.views: result_validated`。封存时独立精确计数并读取视图完整结果，按规范行摘要排序，保留重复数。摘要只在加密工件内。在线复验再读源视图。离线包在封包前另读一次，导入后以封存证明核对目标。预留额外源查询、目标回读、排序时间与临时盘空间。封包时先扣除已有数据块和索引文件的占用，再判断临时盘是否够做视图排序。
- 显式审批 `verification.views: compiled` 时只核对目标视图及其列、定义和依赖。`verify.json` 的 `views.result_validated` 为 `not_requested`，并在 `application_cutover_pending` 留下结果待确认项。汇总见 `views.compiled` 和 `views.result_validated`，逐对象见 `views.objects[].requested`、`grade`、行数和 `problem`。未达到约定等级不能通过验收。一次完整结果一致只证明冻结数据上的一致性，应用查询回归和业务切换仍需人工确认。

## 复核与兼容

2027-01-01 在 Linux amd64 的隔离实例上得到以下结果。实库只验证本页列出的受控语句和数据。

| 场景 | 观察 |
| --- | --- |
| 依赖视图、负数和 NULL | 4 个视图均通过完整校验。左连接保留 5 行，`-7 / 3` 得到 `-2`，余数为 `-1`。对整数 -7 和 4 求平均值返回 `-1`，全空组返回 NULL |
| 目标权限 | 撤销建视图权限后首次执行返回 3，没有创建目标对象。在激活前撤销权限并恢复时，返回 3，目标业务表和表回执均为空 |
| 发布时中断 | 创建前或写入发布回执后中断都能恢复。提交创建但尚无物理 ID 时恢复返回 7，同名视图保留 |
| 人工覆盖和完整包 | 原视图使用 CTE，审批后导出 5 行结果的证明。修改覆盖文件一个字节时离线导入返回 2。还原后通过结果校验。再改动目标值，复验返回 6，编译仍通过，结果失败 |
| 临时盘 | 5 个来源各 5 行，单页排序 3,125 个行摘要需 100,028 字节。扣除包内已写文件后，剩 100,027 字节时退出 3，未写封存清单。增加 1 字节后可在同一目录完成封存 |
| 只验编译 | 结果为 `not_requested`，逐视图等级为 `compiled`，不输出已比较的行数 |

```sh
make integration-views
DBARK_V9_ROOT=/path/to/previous-build make integration-views

# 用修复前的 v10 二进制生成排除审批，再用当前版本采集
prior=$(mktemp -d)
git archive d467ed6 | tar -x -C "$prior"
make -C "$prior" build TAGS=dm8
DBARK_EARLY_V10_ROOT="$prior" DBARK_INTEGRATION=1 CGO_ENABLED=0 \
  go test -tags=dm8 -count=1 -run '^TestViewsSQLServerDM8PriorExclusions$' ./cmd/dbark
```

- [源目录拒绝测试](../../internal/plan/views_sqlserver_test.go)覆盖 UDF、CTE 内引用 UDF、跨库名、索引视图、失效星号、常量及会话模式。另有[解析、绑定与审批单测](../../internal/plan/views_test.go)和[结构化消息及首包断线测试](../../internal/source/messages_test.go)。
- [端到端测试](../../cmd/dbark/views_dm8_test.go)检查依赖投影、左连接、分组、负数、精确小数、日期、UUID、二进制、空串、NULL、重复行、纯视图范围、审批覆盖、离线改值、权限撤销、进程中断、同名替换及验收分级。数据均为独立测试库中的合成值。生产视图语料和业务验收查询仍须由部署方提供。
- 新建工件使用 inventory v5、plan v10、capture v6、verify v8。配置、规范值、包、运行和恢复协议版本不变。旧计划按原规则重建，旧审批不会自动得到视图能力。已用合并前的 v9 作业复测状态、恢复与复验。需要新增视图时重新检查、规划和封存。
- 早期 v10 计划将同一视图的两个有歧义调用合并为一条匿名依赖。实测旧版已批准排除该视图和两个函数后，新版复用原计划及其目标档案采集成功。修改视图表达式后采集返回 7。[兼容路径](../../internal/capture/epoch.go)仅为这类已批准排除的视图还原匿名依赖，仍须匹配完整清单和计划摘要。新检查会记录候选 ID，需按新清单重新审批。清单 v1 至 v4 的发现规则不变。
