// Package disposition validates agent proposals and the separate operator
// decisions about concrete behavior differences and testing strategies.
package disposition

import "slices"

// CatalogVersion is part of context, test evidence and every human decision.
// A change to the entries or to their meaning requires a new version.
const CatalogVersion = 3
const Route = "sqlserver_dm8"
const Novel = "novel"

type Entry struct {
	ID    string `json:"id"`
	Topic string `json:"topic"`
	Check string `json:"check"`
}

var catalog = []Entry{
	{"empty_string_null", "空串与 NULL", "分别覆盖空串、NULL 与非空文本，检查返回值和持久化结果。"},
	{"null_concat", "NULL 拼接", "固定源会话设置，覆盖任一操作数为 NULL 的情况。"},
	{"integer_division", "整数除法", "检查正负商、截断位置和除零路径。"},
	{"rowcount", "@@ROWCOUNT 与 SQL%ROWCOUNT", "在对应语句后立即取值，验证零行与多行。"},
	{"scope_identity", "SCOPE_IDENTITY", "核对作用域、触发器以及失败插入后的取值。"},
	{"multiple_results_refcursor", "多结果集与 refcursor", "核对结果集个数、返回顺序、列和重复行。"},
	{"procedure_transaction", "过程内事务", "检查调用方已有写入、内部提交与回滚的边界。"},
	{"try_catch_transaction", "TRY/CATCH 后的事务状态", "区分可提交、不可提交、已回滚和部分写入。"},
	{"raiserror_severity", "RAISERROR 严重级别", "区分提示、错误和会话终止，核对声明的消息片段。"},
	{"trigger_granularity", "触发器粒度", "用同一条实际影响多行的 DML 核对语句级和行级副作用，避免把多条单行操作当作多行测试。"},
	{"trigger_timing", "触发时机和宿主", "核对 AFTER 和 INSTEAD OF、表和视图、启用状态及每个事件。检查替代写入是否落到正确的底表。"},
	{"trigger_transition_rows", "新旧行映射", "覆盖 inserted、deleted 与 NEW、OLD 的对应关系，检查空值和多行更新前后的配对。"},
	{"trigger_nesting", "嵌套触发", "核对服务器 nested triggers 设置、触发链和所有下游表的实际写入。"},
	{"trigger_recursion", "递归触发", "核对数据库 RECURSIVE_TRIGGERS、递归终止条件及每层留下的行。"},
	{"collation", "排序规则", "检查大小写、重音、尾部空格、比较与排序。"},
	{"implicit_conversion", "隐式转换", "检查类型优先级、精度、溢出与非法输入。"},
}

func Catalog() []Entry { return slices.Clone(catalog) }

func Known(id string) bool {
	return slices.ContainsFunc(catalog, func(e Entry) bool { return e.ID == id })
}
