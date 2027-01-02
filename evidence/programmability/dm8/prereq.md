# SQL Server → DM8 前置函数实测

对应 [#43](https://github.com/whynpc9/dbark/issues/43)。2027-01-02 在 Linux amd64、Go 1.27.4 上运行。目标为 DM8 `1-4-6-2024.10.09-244896-20119-ENT`，NORMAL，`COMPATIBLE_MODE=0`，采用带[程序能力证据](profile.json)的档案 `db980a09b988714c4f20f97074bd02372462c6338d935d82e06f424900a1d735`。源端与孪生库为 SQL Server 2022 `16.0.4295.3`。驱动和沙箱隔离方法与[全量校验后部署](deploy.md)相同。使用说明和版本裁决见[前置依赖包](../../../docs/prog-prereq.md)。

```sh
make integration-prog-prereq
```

[端到端测试](../../../cmd/dbark/prog_prereq_dm8_test.go)以独立进程调用实际 CLI。故障点使用 `dbarkfaults` 构建。`internal/testkit` 在本机启动一次性实例，分别生成测试所需的账号凭据。程序批准用夹具内的临时签名密钥。这里只披露状态、对象类别和诊断码。

## 从受阻计划到独立全量复核

`TestPrereqSQLServerDM8` 从同一函数被列 DEFAULT、CHECK、非持久化生成列和视图调用开始。无包时调用方均为 `blocked`，其 `missing_prerequisite` 各自指向同一函数编号。非绑定视图的系统依赖行带歧义标记。只有 `sys.dm_sql_referenced_entities` 独立确认同一编号、schema 和名称且解析完整无歧义后才接受。

| 操作 | 观察 |
| --- | --- |
| 所需函数已获逐项确认和签名的 `compiled_only` 批准 | 拒绝打包。只有编译回读和豁免不能解除调用阻断 |
| 先批准无关函数，所需函数只完成双侧测试 | 拒绝打包。补齐并信任所需批准后只打包一个函数，两次生成的文件逐字节相同 |
| 所需函数的获批原文只有 `DETERMINISTIC` | DEFAULT 仍为 `missing_prerequisite`，规划退出 3。将 `FOR CALCULATE` 写入译文并重做编译、差分测试、审阅和批准后方可解除此阻断 |
| 更换可信指纹、预期摘要、目标能力档案、命名空间或排除审批，缺少或改动批准文件，或者仅给清单追加空白 | 规划拒绝。使用另一个程序运行编号重新认证清单并传入匹配摘要，仍与原批准不符。恢复原始输入后可生成计划 |
| 改动已批准译文 | 旧包无法使用。重新编译、测试、审阅和签名后，旧清单仍被拒绝。重新打包使前置摘要和数据计划摘要都改变。新计划拒绝旧的批准摘要 |
| 移走程序工作区后封存，撤去创建函数所需权限 | 封存成功，无权限的装载在建表前退出 3 |
| `before_prereq_create_<id>` 强杀，插入外来同名函数 | 续跑退出 7。测试方移除自己放入的冲突对象后才能继续 |
| `after_prereq_create_<id>` 强杀 | 目标已有函数，控制表和业务表均未创建。测试方单独保存此时的实体编号。新增对外执行授权后，续跑退出 3，控制表仍未创建。撤销授权并续跑后联查 `MIGRATION_JOBS` 与 `DDL_STEPS`，原编号在同一数据运行下为 `EXPECTED` |
| `verify --level full` 及清理预检 | 约束已验证，生成列参与全量比较，视图完整结果通过。目标范围准确，前置清单只有一个 `migrated_verified`，验证方式为 `tested`，目录版本为 2，`compiled_only` 为显式空列表。含校验详情的清理预检通过 |
| 分别改写步骤摘要、用相同值的常量替换 DEFAULT、改写非键数据 | 三次复核均拒绝就绪。账本和表达式复原后都重新验证通过。常量替换被标为默认约束未验证。改写数据没有改变行数，也未违反 CHECK |
| 对迁移后的表省略列、显式使用 DEFAULT、显式写 NULL | 前两次得到计算结果，第三次保留 NULL。此项在外部写入负例之后单独执行 |

## 离线和回包丢失

`TestPrereqOfflineSQLServerDM8` 让列 DEFAULT、CHECK、生成列和视图只引用上层计算函数，上层函数再调用另一个函数。只批准下层函数时不能打包。上层译文即使在用例中结果相同且已单独获批，若沙箱目录中没有它对下层函数的调用，也不能把下层函数带进包。恢复调用并重新走完审批后，目标目录能读回对应的函数依赖。翻转计划中的一位密文使导出失败。成功导出后移走程序工作区、数据计划、源清单和冻结文件，导入环境不再提供源、孪生库、沙箱和见证凭据。

在首项 `before_prereq_send_<id>` 启用故障代理，丢弃服务端返回的创建结果。CLI 退出 5，原生目录已有一个有效函数，尚无控制表。第一次续跑在第二项 `after_prereq_publish_<id>` 强杀，确认两个有效函数且仍无表。再次续跑登记首个函数原有的实体编号。全量校验得到 `sealed_independent_scan`、两个前置函数和通过的视图结果，清理预检通过。替换一个已登记函数后，复核退出 7 并撤销就绪。

## DEFAULT 与生成列的独立要求

据[达梦建表使用说明第 11 条](https://eco.dameng.com/document/dm/zh-cn/pm/definition-statement.html)，列默认值可以调用声明为计算函数的存储函数。[存储函数语法与例 2](https://eco.dameng.com/document/dm/zh-cn/pm/dm8_sql-definition-deletion.html)区分了 `FOR CALCULATE` 和 `DETERMINISTIC` 的位置及约束。

[能力回归](../../../internal/target/dm8/prereq_test.go)采用同一会话创建普通确定性函数和计算函数。内置函数对照成功。无 `FOR CALCULATE` 时，限定无参函数、限定单参函数、本模式单参函数均返回 DM8 `-2670`。加入该声明后，无参省略括号、无参空括号、单参、单参且确定、嵌套计算函数五种形式均成功。省略列与显式使用 DEFAULT 得到计算结果，显式 NULL 仍为空。`USER_SOURCE` 保留函数名后的修饰符和正文。

本构建没有为列默认值在 `USER_DEPENDENCIES` 中提供表到函数的直接边。复核通过 `USER_TAB_COLS.DATA_DEFAULT` 做带模式名的完整表达式比对，并单独验证函数的目录身份、运行标记、物理编号和原文。函数间的调用在 `USER_DEPENDENCIES` 中有记录，须精确匹配。其他版本或兼容模式需要独立证据。

这些用例没有覆盖其他数据库线路、生产负载或应用切换。函数通过差分测试仅说明符合已批准用例和声明的覆盖要求。
