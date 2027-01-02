---
name: dbark-prog-diagnose
description: 排查 dbark prog 的 differ、not_comparable、非确定性或覆盖缺口，区分译文错误和须经人裁决的行为差异。
metadata:
  version: "v1.0.0-rc.1"
---

先看[入口权限](../dbark-prog/SKILL.md)。核对对象、当前输入和 `test_result_hash`。只在受控环境查看 `results/test.json`，普通输出只引用用例名、分支 id、阶段和原因码。缺证据时注明未知。

1. `not_comparable`、`not_run` 或测试库身份异常不能算通过。核对参数及夹具回读、源定义、依赖和超时。权限不足、结果不完整或执行状态不明时交人。
2. `differ` 先定位首个不同的观察项。核对 NULL 传播、默认值、类型舍入、边界、错误类别、结果集顺序和条数、表状态与回滚。若源行为明确且目标可表达，保留失败用例，补最小反例，回到[翻译](../dbark-prog-translate/SKILL.md)修 SQL 后重跑完整套件。
3. 遇到 `transaction_differs`，先确认调用方事务在两端的实际状态，再检查异常处理边界、是否保留原始错误及已写入的行。不要一概添加提交或回滚。若确需单侧定位，只在已登记的孪生库或沙箱运行 `dbark prog test "$id" --side source --config migration.yaml --json` 或将 `source` 换成 `target`。有领取时追加 `--claim "$claim"`。`diagnostic_only` 不能证明等价。
4. 若涉及契约取舍、引擎限制或必须接受行为变化，写明复现用例、观察项、原因、影响和候选差异编号，交人决定。不要修改判定、降低比较精度、换成无序、删除失败用例或用 `nondeterministic` 绕过。覆盖缺口只能靠真实可达的新用例补足，无法覆盖的交人。
