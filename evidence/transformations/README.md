# SQL Server → DM8 逐列转换和损失报告

对应 [#12](https://github.com/whynpc9/dbark/issues/12) 和 [PRD 第 6.4 节](../../PRD.md)。默认要求所有现存值精确迁移。只有下列两条规则可逐列申请。其他列继续执行[精确值检查](../types/README.md)，主键、未知规则和不兼容的声明不能批准。

| 规则 | 源列 | 批准的变化 | 计入 `affected_rows` 的条件 |
| --- | --- | --- | --- |
| `time_truncate_microseconds_v1` | `time(7)` | 丢弃第七位小数秒，不舍入、不进位。损失类型为 `fractional_second_precision` | 第七位非零 |
| `datetimeoffset_to_utc_v1` | `datetimeoffset(s)` | 保留瞬间和小数秒，统一到 `+00:00`。损失类型为 `original_utc_offset` | 原偏移非零 |

NULL 保留为 NULL。已精确的值不计入损失。转换后的值仍须满足目标日历、长度、精度和行宽等限制。没有通配、任意 SQL 或规则串联。

## 从申请到批准

1. 按[运行说明](../../README.md)生成清单和初始计划。在 `objects[]` 中找到表的 `stable_id` 和 `columns[].ordinal`。列序号来自源目录，删列后可能不连续。确认目标档案有 [`checked_projection` 实测证据](../dm8/README.md)。
2. 在配置中加入申请。以下示例仅申请第二列，先省略 `approval_hash`。将占位符替换为实际值。`approval_ref` 是外部审批记录编号，只用 1–128 个 ASCII 字符，首字符为字母或数字，其余还可用 `._/-`。请勿写入凭据或业务值。

   ```yaml
   policy:
     allow_lossy: false
     transformations:
       - table_id: "<stable_id>"
         column_ordinal: 2
         rule: time_truncate_microseconds_v1
         approval_ref: CHG-12-1
   ```

3. 在新目录生成待审计划。此时 `plan` 退出 3，保留 `plan.json`。检查 `objects[].type_mappings[].transformation` 的 `rule`、`impact`、`loss_type`、`approval_ref` 和 `approval_hash`，此时 `approved=false`。另行核对未来行为变化的 `type_approval_hash`。请使用本轮草案中的摘要，旧档案或旧映射下的审批不能替代本轮审核。
4. 只填入已获批准的摘要。下例假定只有一张表需要行为审批。表 ID 和两类摘要都使用 64 位小写十六进制。

   ```yaml
   policy:
     allow_lossy: false
     type_approvals:
       - "<type_approval_hash>"
     transformations:
       - table_id: "<stable_id>"
         column_ordinal: 2
         rule: time_truncate_microseconds_v1
         approval_ref: CHG-12-1
         approval_hash: "<transformation.approval_hash>"
   ```

5. 再次使用相同清单和新目录生成计划。确认 `executable=true`、对应列 `approved=true` 和 `loss_policy=approved_transform`，独立保存最终 `plan_hash`。审批哈希绑定表 ID、源结构、列声明、目标限定名与声明、档案及环境、规则版本、影响和审批记录引用。摘要用于核对内容，审批人身份和权限由外部审批系统及工件访问控制保证。

重复申请同一列、错误格式或 `allow_lossy: true` 属于配置错误，退出 2。缺少批准、审批过期、对象或列不匹配、目标证据不足都会使计划不可执行，退出 3。没有对应转换的精度损失会在 `capture` 时阻断并退出 3，不发布封存文件。执行时不能用参数增加转换、放宽约束或降低校验等级。

## 装载和验收

- 带转换的[新计划](../scope/README.md)使用 `plan=4`，保留 v3 的 `sqlserver_dm8_transform_v3` 和 `sqlserver_transform_v3`。冻结后逐行检查原始声明，只有源读取路径执行转换。加密封存清单保存原值的块摘要、每列预检结果、审批摘要和受影响行数。即使变化只涉及会被舍去的一位，装载和全量校验仍能发现源数据漂移。
- 使用转换规则时，装载为每张表增加一次逐块、按主键排序的目标回读。在同一事务内比较拟写入行和实际存储行的规范摘要及行数，通过后才可写完成回执。此步骤增加目标读取和事务耗时，须计入停写窗口。回读不应用任何转换。
- [独立全量校验](../verification/README.md)重新读取两端、核对原值封存摘要和受影响行数，再比较转换后的源值与目标原值。从 v2 报告开始，`verify.json` 中的 `loss_report` 逐项记录 `table_id`、`column_ordinal`、`rule`、`affected_rows`、`loss_type`、`approval_hash`。用表 ID 和列序号回查计划。多列可能涉及同一行，各列计数不能相加当作去重行数。报告保留零变化的批准项。
- 只有全量校验通过才可进入 `READY_FOR_CUTOVER`。有转换时结论为 `passed_with_approved_changes`，没有转换时为 `passed`。失败或中断时不能把预检计数当作验收证据。请同时检查命令退出码、`conclusion`、`ready_for_cutover` 和冻结记录。应用切换仍需人工决定。

## 告警和证据边界

[SQL Server 读取测试](../../internal/source/messages_test.go)用真实的低严重级消息与聚合消除 NULL 的告警验证，成功返回的查询也会被拦截。只记录语句是否收到 INFO，不保留消息正文。DM8 固定使用 `gitee.com/chunanyong/dm v1.8.23`。在解密后的连接上检查响应头，除未命中行和结果集结束的正常状态 100、111 外，正状态码及驱动可能忽略的 -7036 都使连接失败。唯一例外是结果恰好在首个 100 行响应处结束时，驱动会再取一次，DM8 以无数据的 -7036 应答。仅当上一请求是取数、响应体为空且响应中的总行数等于请求的起始行时，才视为正常结束。提交结果不明时按[原有恢复流程](../recovery/README.md)协调。

[响应帧测试](../../internal/target/dm8/transport_test.go)使用合成数据覆盖告警、分片、正常状态和错误透传。DM8 实库验证了成功写入时发生的隐式精度变化及回滚，未在实库构造仅发告警的全部状态。更换驱动、协议、目标版本或连接路径后须重新验证。

## 复现

2026-12-31 UTC 在 Linux amd64、Go 1.27.4、CGO 关闭、SQL Server 2022 CU27 和 DM8 244896 单机网关上执行。准备获授权的[隔离测试实例](../dm8/README.md)，运行 `make integration-transform`。[双库测试](../../cmd/dbark/transform_dm8_test.go)的四行样本覆盖跨闰日换算、日尾截断、NULL 和已精确值。三列受影响行数为 2、2、0。未批准的相邻列被阻断。改变已封存原值的末位会阻止提交。按 [#19 的源证据规则](../continuity/README.md)复测，恢复原值也不能消除已观察到的停写中断。另一个未发生漂移的独立运行在激活前中断，恢复后正常装载。全量校验通过后，仅改源端被舍弃的末位，或仅将目标偏移改成相同瞬间的另一表示，两种情况均返回 6。

下列命令另用 #58 合并后的独立程序生成旧运行。当前 CLI 应能读取旧状态和 v1 校验报告，复核后保留运行身份、列契约及两端摘要。更早的版本见 [v1 兼容实验](../types/README.md)。

```sh
v2=$(mktemp -d)
git archive 42edc0c3bcd41f126e6f91c94faa7a243cf26e6b | tar -x -C "$v2"
make -C "$v2" build TAGS=dm8
DBARK_V2_ROOT="$v2" make integration-transform
```
