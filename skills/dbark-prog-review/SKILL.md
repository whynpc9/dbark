---
name: dbark-prog-review
description: 为 dbark prog 单个对象编写 notes.md 和可核查的来源说明，交给人审阅未决风险、测试范围和覆盖缺口。
metadata:
  version: "v1.0.0-rc.1"
---

按[入口权限](../dbark-prog/SKILL.md)交接。只写 `notes.md` 和可选的 `provenance.json`。不要修改 CLI 审阅包，不做批准、排除或部署。

- 说明对象、处置策略、映射与重写理由，列出默认值、NULL、精度、会话选项、依赖、事务或触发粒度对调用者的影响。
- 区分已运行、失败和未运行。按最新可信输出列 `lint`、目录回读、测试执行侧、用例数、判定及摘要。写明 `declared` 覆盖、未覆盖分支、不可比较项、豁免与未解决差异。没有结果就写待验证，不猜测哈希或通过状态。
- 有 `release_conditions` 时列明 `verification_mode`、差异目录版本和逐项确认。`equal_under_approved_diff` 单列，不能称为完全等价。`pending_testing_strategies` 交人。`compiled_only` 必须单列为“未经差分测试”，不算 `tested`。
- 只说“在这些用例上通过”。列出仍需要谁决定什么、风险和建议补测路径。省略 SQL 正文、令牌、原始值和数据库原错。离线写作完成后交操作员代跑并复核。
- 来源自报使用第 1 版 JSON，字段为 `format_version`、`agent`、`model`、`skill_version` 和正整数 `iterations`。只填实际标识、技能版本和尝试轮数，不清楚就省略整个文件。自报不影响门禁。

已领取时交还本人持有的对象。由审批人在隔离环境运行 `dbark prog review` 并检查结果。
