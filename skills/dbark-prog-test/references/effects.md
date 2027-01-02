# 有副作用的对象

先看现场 CLI 是否支持对象和格式，缺少能力即交人。以下片段说明测试设计，不能据此宣称线路已验证。

## 过程

第 2 版按源端名称给参数，包括 OUTPUT 的初始值。分别观察全部 OUT、结果集、依赖表、影响行数与错误。结果集逐个核对列、顺序、空集和重复行。有排序契约时坚持 `ordered`，只有契约本就无序才选 `multiset`。紧接 DML 捕获的行数可用 `out_param`，需验证未被后续语句覆盖。

```yaml
format_version: 2
object: dbo.p_adjust
cases:
  - name: changed
    fixture:
      dbo.Stock: [{id: 1, qty: 2}]
    call: {arguments: {delta: 1, affected: null}}
    observe:
      out_params: [affected]
      result_sets: []
      tables: [dbo.Stock]
      rowcount: {out_param: affected}
      error: true
```

`result_sets` 必填，没有结果集也要写 `[]`。写表时必须观察行数，只有最后一条语句可证为直接 DML 才用 `rowcount: true`。补上零行、多行和报错用例。用户错误须给出稳定的 `error: {message: 片段}`。核对调用前、调用后和调用方回滚后的表状态，注意部分写入和过程内提交。过程不可屏蔽非确定性观察。

## 触发器

第 3 版用结构化 DML 驱动，禁止裸 SQL。只对所属表和监听事件操作。至少一次真实成功的单条语句影响两行或更多，多次单行不能替代。另测单行、空操作、冲突和回滚。观察全部受影响底表，包括日志表。

```yaml
format_version: 3
object: dbo.tr_log
cases:
  - name: one-statement
    call:
      dml:
        - op: insert
          table: dbo.Stock
          rows: [{id: 1, qty: 2}, {id: 2, qty: 4}]
          affected: 2
    observe: {tables: [dbo.Stock, dbo.StockLog], error: true}
```

每条都写 `affected`。更新给 `set`，更新或删除明确选 `where` 等值条件或 `all: true`。有触发器函数时，按目录核对父表、独立函数身份、触发时机、粒度、事件和依赖证据。
