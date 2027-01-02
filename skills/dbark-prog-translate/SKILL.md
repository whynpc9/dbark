---
name: dbark-prog-translate
description: 根据 dbark prog 的单对象上下文起草目标 SQL、选择处置策略，修复 lint 与沙箱编译问题。
metadata:
  version: "v1.0.0-rc.1"
---

先遵守[入口的权限和交接规则](../dbark-prog/SKILL.md)。只处理分配给你的 `agent_eligible` 对象。有 `blockers`、密钥告警、敏感样本或权限疑问就停止，交操作员核对。

1. 用 `dbark prog context "$id" --json` 定位工作区。对读 `source.sql`、`outline.json` 和 `context.json`。核对源会话选项、执行身份、参数、默认值、返回类型与依赖。按 `source.dialect` 和 `platform.kind` 只读匹配的卡。SQL Server → DM8 见 [tsql-to-dm8](references/tsql-to-dm8.md)。核对 `profile_id` 与模式，卡片不能替代现场档案、lint 和编译。
2. 按 `target.header` 起草 `target.sql`，从源定义补齐 `DEFAULT <value>` 中的值。保留引号和大小写，按 `relations` 与 `routines` 引用映射后的名字，只调 `platform.allowed_functions` 内的内置函数。只建当前对象，禁加批分隔符、动态执行、越界引用或授权语句。
3. 直接翻译用 `translate`，重排控制流或集合算法用 `reimplement`，在说明里解释不变量。当前基础格式可写 `{"format_version":1,"strategy":"translate","differences":[]}`。替换成内置函数、移入应用、排除或容忍差异的提议先交人，不自行决定。
4. 逐条运行下列命令，领取过就追加 `--claim "$claim"`。根据首个错误位置修复并重跑。`compile` 需要已登记的低权限沙箱，检查回读状态、签名和依赖。缺能力、映射矛盾或修复需要越权就记录并交人。

```sh
dbark prog lint "$id" --json
dbark prog compile "$id" --config migration.yaml --json
```

只有 `compiled` 才进入[差分测试](../dbark-prog-test/SKILL.md)。离线交回草稿时写明未执行的环节。
