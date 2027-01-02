package review

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
)

// Keep identifiers, SQL, diagnostics, and even agent Markdown inside literal
// blocks. No input gets to close a fence or inject a link or terminal code.
func block(b *strings.Builder, title, text string) {
	var run, longest int
	for _, r := range text {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", max(3, longest+1))
	fmt.Fprintf(b, "\n## %s\n\n%s\n", title, fence)
	for _, r := range text {
		if r != '\n' && r != '\t' && !unicode.IsPrint(r) {
			fmt.Fprintf(b, "<U+%04X>", r)
		} else {
			b.WriteRune(r)
		}
	}
	fmt.Fprintf(b, "\n%s\n", fence)
}

func (d Document) markdown() []byte {
	var b strings.Builder
	b.WriteString("# 程序迁移审阅包\n\n此文件含受限源码、用例和诊断。请在受控环境中审阅。\n")
	fmt.Fprintf(&b, "\n审阅摘要 `%s`\n", d.ReviewHash)
	block(&b, "对象及目标命名空间", d.Name+" → "+d.Namespace+"."+d.Context.Target.Quoted)
	jsonBlock := func(title string, v any) {
		raw, _ := json.MarshalIndent(v, "", "  ")
		block(&b, title, string(raw))
	}
	jsonBlock("处置策略与行为差异", d.Disposition)
	block(&b, "源端代码", d.Source)
	block(&b, "目标代码", d.Target)
	block(&b, "代理说明（自报，不参与判定）", d.Audit.Notes)
	jsonBlock("代理来源（self_reported）", d.Audit)
	jsonBlock("敏感工作区、疑似凭据位置与扫描局限", d.Safety)
	block(&b, "测试数据模式与样本批准情况", d.Safety.FixtureMode+" / "+d.Safety.SampleApproval)
	jsonBlock("风险与未决项", d.Risks)
	b.WriteString("\n覆盖为用例声明值（declared）。通过只证明已批准用例的结果相符。接受缺口的分支仍列为未覆盖。\n")
	jsonBlock("未覆盖分支", d.Uncovered)
	jsonBlock("逐项豁免", d.Waivers)
	jsonBlock("静态检查", d.Lint)
	jsonBlock("沙箱编译与目录回读", d.Compile)
	jsonBlock("差分结果和声明覆盖", d.Test)
	for _, name := range slices.Sorted(maps.Keys(d.Tests)) {
		block(&b, "测试用例", name+"\n"+d.Tests[name])
	}
	jsonBlock("批准所绑定的输入", d.Binding)
	return []byte(b.String())
}
