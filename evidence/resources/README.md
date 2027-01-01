# SQL Server → DM8 大字段和资源预算

[#20](https://github.com/whynpc9/dbark/issues/20) 覆盖 SQL Server 2022 的冻结读取、单表 spool、完整离线包以及 DM8 的预处理写入和独立校验。开始前请核对[配置样例](../../examples/migration.yaml)和[目标能力档案](../dm8/gateway/profile.json)。

## 设置上限

所有 `limits` 数值须为正数。字节按二进制单位换算，1 MiB 为 1,048,576 字节。

| 参数 | 默认值 | 作用 |
| --- | ---: | --- |
| `max_value_bytes` | 8 MiB | 单个非空值的逻辑载荷 |
| `max_row_bytes` | 16 MiB | 一行全部逻辑载荷之和 |
| `batch_rows` | 500 | 每次交给写入器的行数上限 |
| `batch_bytes` | 4 MiB | 一个 worker 拥有的批次上限，包含行和列的计费开销 |
| `chunk_target_rows` | 20,000 | 键范围和 spool 数据块的目标行数 |
| `chunk_max_bytes` | 256 MiB | 同一事务内的累计计费字节，刷新批次不清零 |
| `workers` | 2 | 并发工作线程上限。DM8 的 8 个连接中为控制器保留 1 个 |
| `memory_budget_bytes` | 512 MiB | 单次命令的全局内存预算 |
| `sort_memory_bytes` | 32 MiB | 校验排序可占用的全局预算份额 |
| `temp_disk_budget_bytes` | 50 GiB | 包或单表 spool 与临时排序文件的合计上限 |

文本按严格解码后的 UTF-8 字节计，二进制按原始字节计，十进制按精确文本计，整数和浮点计 8 字节，布尔计 1 字节，时间值计 32 字节，NULL 的载荷为零。每行再加 `32 + 32 × 列数` 字节用于批次和事务计费。DM8 还按物理声明检查固定列、行头和列头。已测内联上限为 7,900 字节，LOB 探针的较大上限不能放宽内联限制。

实际批次行数还受两项实测上限约束。将 1,024 除以可写列数，将 65,536 除以实际单行 INSERT 的字节数，分别向下取整后与配置值取最小值。计算包含转义标识符、映射名、私有暂存表名和显式类型转换。生成列不占绑定参数。写入器在同一事务中重复执行预处理语句，单独一行放不下时停止。

## 能力和失败处置

| 情况 | 行为 |
| --- | --- |
| 驱动整值读取，声明有限且在预取预算内 | 先按声明上界预留内存，再逐值、逐行和逐块检查。目标档案须有相应实测证据 |
| 具备端到端流式单值能力 | 启用前需要验证读取、绑定或受控落盘、取消、重读和回滚。当前线路没有通过这项验证。规范摘要可以增量读取已知字节长度的二进制值 |
| 驱动整值分配且没有可用上界 | 规划时阻断 `varchar(max)`、`nvarchar(max)`、`varbinary(max)`、旧式 text/ntext/image 和 XML，报告 `column_<序号>_lob_whole_value_unbounded`。调小批次或改用包无法消除读取前的分配风险 |

- v9 计划绑定 `chunk_target_rows` 和 `chunk_max_bytes`。遇到 `chunk_max_bytes` 错误，恢复原审批参数，或减小目标行数、评估目标日志容量后重新审批和封存。工具不自动拆分已封存的范围，不改用其他编码或装载策略。
- 键范围或 spool 块只提交一次，批次可以变小。显式 `table_generation` 按批次提交，每次均遵守事务上限，发生中断仍按[整表换代规则](../keyless/README.md)恢复。
- v5 capture 将每张表实测的最大单值和行长度加密封存。运行时可以调整并发和批次。若一行已经放不下，装载前返回 3，stderr 给出 `class=resource` 和检查项。v8 计划及 v4 capture 继续按原摘要读取，旧工件没有这两项统计，按实际读取逐行和逐块复查。
- 运行缓存 `run.json` 的 `resources` 记录本次预算和预留量。操作员仍须核对目标可用日志、磁盘和冻结时长，尤其是多任务共享磁盘或内存时。资源不足不会截断值，也不会授权跳过一次未完成的校验。

## 内存和临时文件

[入场检查](../../internal/capture/budget.go)使用最宽的列声明，覆盖源端 UTF-16、目标端多字节文本和每列元数据。按锁定的 go-mssqldb v1.12.0 的 5 个排队令牌及生产端、消费端各 1 行，DM8 v1.8.23 的 `rowPrefetch=8` 和至少 64 KiB 的取数缓冲预留。为驱动扩容和传输副本计两份。每个 worker 另留 4 MiB 和 16 倍最宽行用于连接、解码、转换、哈希、压缩与加密缓冲。每个 worker 同时只保留一个待写批次，等待写入器返回后才继续读取。

全局另留 32 MiB 给运行时和控制器，四分之一预算给元数据，最多 256 MiB。[排序器](../../internal/multiset/digest.go)按桶数、合并页和 `sort_memory_bytes` 取实际预留。源、目标依次排序。预算相加超过上限会在业务 SELECT 前拒绝。打开包或单表 spool 时会先扣除已用磁盘字节，剩余部分供加密排序使用。

封存和重读时，`start.dbk`、每张表的索引和 `manifest.dbk` 各自的明文 JSON 上限是进程预算的四分之一，最多 64 MiB。默认 512 MiB 预算下，单份文档上限为 64 MiB。文件清单和随机数去重检查另按元数据预留量的一半计算。解码后的对象和其他运行开销仍受进程预算约束。

文件清单按每项 256 字节计，默认上限为 262,144 个文件。导出前先预留起始文件和最终清单，再为每张需要写入包的表预留一个索引和全部数据块。空表也有一个数据块。恢复导出时，已写入的块只计一次。超额时在写入前停止，可增大内存预算后重试。若调整 `chunk_target_rows`，则须重新规划和封存。

CLI 将 Go 软内存上限收紧至预算的 75%，保留更小的 `GOMEMLIMIT`。Linux 从 `/proc/self/status` 的 `VmHWM` 读取本次执行的 RSS 高水位，防止把启动器在 `exec` 前的开销计入预算。系统不提供该计数时检查 Go 堆，输出 `peak_rss_bytes=0`。stderr 中的 `sampled_heap_peak_bytes` 为 10 毫秒采样的堆对象字节峰值。预留、采样和 GC 调节都不能保证操作系统级硬上限，也不能外推到别的驱动版本或环境。

## 复核

```sh
make test
CGO_ENABLED=0 go test -bench BenchmarkSegmentedBinaryHash -benchtime=20x -benchmem ./internal/value
make integration-resources
# 加入由 #19 合并版本 d7388fc 构建的旧任务和离线包测试
DBARK_PRE_BUDGET_ROOT=/path/to/pre-budget-build make integration-resources
```

旧构建目录保留 `bin/dbark` 和匹配的 `evidence/dm8/gateway`。镜像和授权要求同[开发与测试](../../README.md#开发与测试)。

- [V07](../../internal/source/stream_test.go) 使用同一块内存连续返回 512 对 `[]byte` 和 `sql.RawBytes`，关闭后清空。队列内所有值逐一检查，每份都能独立修改。
- [V08 源端](../../cmd/dbark/resources_test.go) 包含 32 MiB 的 MAX 值、80 个可空宽列、单值和整行超限。两行各计 4,104 字节，分两个批次时 8,207 字节的事务上限会失败，8,208 字节通过。用无效连接串验证过量预取在连接前就被拒绝。
- [V08 背压](../../cmd/dbark/resources_linux_test.go) 在 Linux amd64、Go 1.27.4、SQL Server 2022 CU27 和 DM8 244896 的隔离环境运行。两个 worker 传输 16,384 个 7,168 字节的二进制值，共 112 MiB。暂停一个真实事务的首次 Append，等另一个工作线程提交完整块后再放行。每块 4,096 行，32 KiB 批次实际每次写 4 行。检查 1,024 次 Append 仅产生一条对应的已提交回执，原生 `LENGTHB` 和全量摘要均须通过。
- [分段摘要](../../internal/value/stream_test.go) 用超过 8 MiB 的二进制值验证不同分段产生相同的规范摘要，并拒绝短读、额外尾字节和带数据返回的终止错误。已有 v1、v2 黄金向量保持不变。排除输入缓冲本身，64 KiB 和 8 MiB 两组各测 20 次，均为每次 4 次分配、32,976 字节。
- [包元数据边界](../../internal/capture/package_budget_test.go) 验证 128、512 和 2,048 MiB 进程预算对应的文档上限，并缩小预算测试恰好等于上限和超过 1 字节的读写。另用 `d7388fc` 的写入器合成 v8 包，含 1,600 张空表，每张 20 个整数列。清单明文为 20,041,483 字节，默认预算下 `OpenPackage` 完成全部表的预检。
- [文件总数预检](../../cmd/dbark/resources_test.go) 使用 96 MiB 预算。两张无主键表共需 49,153 个暂存文件，比上限多一个。单表暂存和完整离线包均在写入起始文件前拒绝导出。另在 128 MiB 预算下写入一个块后中断，调低到 96 MiB 重试，核对已有文件的哈希均未改变。
- 另用 `d7388fc` 和当前写入器各合成一个单表包，均为 131,070 行整数主键，每行一个块，共 131,073 个文件。在 Linux amd64、512 MiB 预算和 384 MiB Go 软内存上限下，`OpenPackage` 完成两份包的全量校验，v8、v9 重读的 RSS 高水位分别为 412,930,048 和 418,430,976 字节。
- 用真实 SQL Server 运行 `capture --package-out`，设置 `chunk_target_rows: 1`。三张表分别有 131,070 行、5 行和 0 行，共封存 131,081 个文件。再次运行同一命令，核对 `capture_hash` 和 `package_hash` 均与首次导出一致。

### 本次 Linux 背压测试

2027-01-01 使用 [DM8 网关档案](../dm8/gateway/profile.json) `8eea1c585300` 复核。可在 `make integration-resources` 的 `TestResourcesSQLServerDM8Backpressure` 输出中核对同名字段。不同运行的进程峰值会有差异。

| 指标 | 字节 |
| --- | ---: |
| 配置的进程预算 | 100,663,296 |
| 读取前的静态预留 | 76,430,592 |
| 采样的 Go 堆对象峰值 | 13,152,536 |
| CLI 返回前读到的 RSS 高水位 | 39,383,040 |
| 父进程在写入暂停时独立读取的 RSS 高水位 | 38,117,376 |

测试用带 `dbarkfaults` 标签的构建暂停真实写入。生产构建不含暂停入口。测试同时要求原生回读值长度正确、整块回执数量正确、全量校验通过，并在将 `batch_bytes` 降至 7,271 字节后验证同一份 capture 会在创建运行目录前被拒绝。
