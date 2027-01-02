---
name: dbark-prog-test
description: 依据 dbark prog 大纲、签名和依赖编写合成 YAML 用例，检查声明覆盖并在孪生库和沙箱做双侧差分测试。
metadata:
  version: "v1.0.0-rc.1"
---

遵守[入口权限](../dbark-prog/SKILL.md)。只写 `tests/*.yaml`，不删减既有用例或观察项，不接触生产源。

- 从 `outline.json` 将每个分支 id 对应到真实可达的路径，含隐式 ELSE、零轮循环和异常处理。逐案填写 `covers`，同一调用不可声称走过互斥分支。`outline_partial` 表示未知，不能按完整覆盖处理。
- 为 NULL、空串、零、负值、阈值两侧与恰好等于、精度和错误路径各选有区分力的输入。每个默认参数都至少省略一次，再测显式 NULL。尽可能固定时钟等输入。确实无法固定时写清具体观察项、原因与影响，交人决定，不自行屏蔽。
- 用源端表名、列名和去掉 `@` 的参数名。夹具只放必要的合成行，写全可写列。覆盖空集、重复值和不应受影响的行。用例名跨文件唯一，取小写字母、数字、短横线或下划线。

标量函数用以下结构。将对象、参数换成当前源定义，并按真实路径补 `covers`。

```yaml
format_version: 1
object: dbo.fn_abs
cases:
  - name: negative
    call: {arguments: {n: -1}}
    observe: {return: true, error: true}
```

只有现场协议支持时才用[过程与触发器用例](references/effects.md)。缺少类型支持、孪生库或人工裁决时交人。

编译后运行 `dbark prog test "$id" --side both --config migration.yaml --json`，有领取时追加 `--claim "$claim"`。逐案核对结论、错误类别、默认值和覆盖缺口。仅 `source_twin` 双侧测试达到 `tested` 才能报告这组测试通过，覆盖为 `declared`。`differ` 或 `not_comparable` 见[诊断](../dbark-prog-diagnose/SKILL.md)。
