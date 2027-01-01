# 校验报告 v7 与差异定位

[#21](https://github.com/whynpc9/dbark/issues/21) 沿用[独立源证明和多重集合比较](README.md)，新增差异行、抽样覆盖和受限诊断。已有运行可以复验，v6 加密详情仍可读取。首次封存整数键表也会独立执行 `COUNT_BIG(*)`，只有正常读完且分区总数相符才能封存。

## 如何解释一次差异

1. 先区分 `problems` 中的结构、回执、源连续性、行数及内容问题。只有两侧内容桶不同才启动行定位。两端同时改成同一个值仍会因源证明失效而阻断，此时两侧之间没有差异行。
2. 在 `verify.json` 中按 `table_id` 查表，按 `difference_buckets[].bucket_fingerprint` 查内容分区。桶的 `source_rows` 和 `target_rows` 是该桶的总行数。桶内 `rows` 给出保护后的 `key_fingerprint`、差异类型 `kind` 和该键或规范行在两端的次数。
3. `missing_target` 表示目标缺失，`extra_target` 表示目标多出。`multiplicity` 表示相同的完整规范行在两侧均存在但次数不同。`changed` 还给出变更的源目录列号 `column_ordinals`，可对照审批计划定位，列号可以不连续。
4. 改值可能使同一个整数键移入别的差异桶。两桶会出现相同键指纹，统计受影响键时请在表内按指纹去重。不同运行的指纹不能关联。
5. `diagnosis_incomplete` 表示复读失败，保留初次发现的差异，不发布该表的部分配对。每次命令最多保留 128 组详情和 512 KiB 规范值，超出时相应表带有 `diagnosis_truncated: true`。详情上限不改变初次比较结果。

## 二次扫描与数据保护

- `integer_primary_key` 仅用于单列、非空、原生精确映射的整数主键。先核验封存范围从负无穷到正无穷连续覆盖、独立源计数与封存一致、目标主键和约束有效。[二次归并](../../internal/verify/ordered.go)在两端显式升序，不加范围谓词，逐行检查严格递增，读完双方尾部。源再次复核原始传输摘要，目标重新计数、排序并复现初次内容证据。空源表、键间缺口和尾部额外行都在范围内。
- `canonical_row` 用于无键表和缺少键序证明的映射。[有界窗口](../../internal/verify/window.go)只在内存保存差异桶中的完整规范行，逐字节分组，保留重复次数。窗口按 2 MiB 计费，放不下时从最小的未完成行开始重读，直至定位完成或达到展示上限。每轮都复核两侧计数和内容证据。大桶可能需要多轮整表扫描，请给失败诊断预留停写时间。原值不写临时排序文件。
- 两种方法都使用批准后的源投影和目标实存值。公开键指纹使用运行专属 HMAC-SHA256，区分表和定位方法，公开列表按指纹排序。默认情况下，即使解开详情文件也没有差异行的业务值。
- 只有获准查看业务数据的操作员才应在本次命令加 `--diagnostic-values`，例如 `bin/dbark verify --run-dir work/run --level full --diagnostic-values`。该选项只授权本轮。`verify-details.enc` 保存在私有运行目录，Unix 文件权限为 0600，使用运行专属的 AES-256-GCM 密钥和运行身份认证。公开报告、标准输出、错误日志均不含这些值。重跑会替换同一运行的详情。
- 在受控环境中可用 [ReadDiagnostics](../../internal/verify/private.go) 和对应运行身份、密钥环境变量名认证读取。`diagnostic_values` 通过 `table_id` 与 `key_fingerprint` 关联差异。`source` 和 `target` 在内层 JSON 中是 Base64 编码的完整规范行，缺失的一侧省略。按报告的 `encoding_version`、计划列顺序和[帧格式](README.md#比较协议-v1)解读。这些数据可能含个人信息和商业数据，须按敏感工件管理，密钥分开保管。

## 仅用于预演的 sampled 等级

`verification.level` 计入计划哈希，默认为 `full`。使用 `sampled` 需要在规划前选定。`verify --level` 只能确认原等级。修改配置和参数也不能绕过已批准的计划。抽样不降低封存、无键发布、独立源证明、整表计数和正常 EOF 要求。

当双方精确计数一致时，[抽样规则](../../internal/verify/sample.go)选取与首个非空源桶同余的桶，模数为 16。空表从 0 号桶起算。每个非空源表至少有一个样本。两端按同一规则选取，目标只排序入样摘要，摘要使用专用域。`sample.source_rows` 和 `sample.target_rows` 是实际比较数，`scanned_rows` 是全表读到的行数。精确计数不一致已经证明失败，此时用全部桶定位，标记 `all_buckets_count_mismatch`。

抽样可能漏掉未选桶里的等行数变更。即使所有行恰好入样，成功结果也只为 `SAMPLED`，`conclusion=sampled`，`unverified` 列出 `full_content_not_compared`。命令成功不授予切换资格。仅 `full` 可以使 `scope_complete` 和 `ready_for_cutover` 为真。

## 复现

| 检查 | 复现命令与观察 |
| --- | --- |
| V01 | `make integration-verify` 的[读取故障测试](../../cmd/dbark/verify_eof_dm8_test.go)将 5 行游标截为 4 行，首次封存被拒绝。最后一块无行和最后一行之后的异常 EOF 都不会生成该块和表的完成回执。独立扫描绕过删掉尾块的分区清单，仍读到 5 行。 |
| V06 | `go test ./internal/value` 的[人工向量](../../internal/value/core_test.go)能区分错误的小数、UUID 字节序、偏移和空二进制。`make integration-types` 使用[两端原生查询](../../cmd/dbark/types_dm8_test.go)独立核对，等瞬间改偏移和替换历史字节分别定位到第 13、20 列。 |
| V14 | `make integration-verify` 的[实库预演](../../cmd/dbark/verify_dm8_test.go)核对命令结果、加密报告、目标控制表和运行缓存，先替换抽样外的键，复验仍只返回 `SAMPLED`。再保持总行数不变，替换选中键会触发差异。全量计划不能由命令或配置改成抽样。 |
| 差异和授权 | `make integration-verify` 核对范围外增行、缺行、大小写与尾空格变化、显式授权和下一次复验清除旧值。`make integration-keyless` 核对重复行增减和等行数替换。`go test ./internal/verify` 覆盖跨窗口计数、异常读、报告上限、不同运行密钥和 v6 详情兼容。 |
