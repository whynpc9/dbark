package review

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"

	"github.com/whynpc9/dbark/internal/prog/disposition"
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
	b.WriteString("# 程序迁移审阅包\n\n此文件含受限源码和诊断。请在受控环境中审阅。\n")
	fmt.Fprintf(&b, "\n审阅摘要 `%s`\n", d.ReviewHash)
	block(&b, "对象及目标命名空间", d.Name+" → "+d.Namespace+"."+d.Context.Target.Quoted)
	jsonBlock := func(title string, v any) {
		raw, _ := json.MarshalIndent(v, "", "  ")
		block(&b, title, string(raw))
	}
	if d.Binding.Warning != "" {
		b.WriteString("\n**未经差分测试**。只允许按 compiled_only 单独批准和列示，不得计入 migrated_verified。\n")
	}
	for _, difference := range d.Disposition.Differences {
		if difference.ID == disposition.Novel {
			b.WriteString("\n**目录外的新差异（novel）**。请逐项核对描述、影响范围、关联用例和观察摘要。\n")
			break
		}
	}
	if d.Test != nil && len(d.Test.PendingStrategies) != 0 {
		jsonBlock("尚未逐项确认的测试策略", d.Test.PendingStrategies)
	}
	jsonBlock("处置策略与行为差异", d.Disposition)
	jsonBlock("验证方式、目录版本和批准摘要", d.Binding.Conditions())
	jsonBlock("逐项决定（各项仍需发布审批人确认）", d.Items)
	block(&b, "源端代码", d.Source)
	block(&b, "目标代码", d.Target)
	block(&b, "代理说明（自报，不参与判定）", d.Audit.Notes)
	jsonBlock("代理来源（self_reported）", d.Audit)
	jsonBlock("敏感工作区、疑似凭据位置与扫描局限", d.Safety)
	b.WriteString("\n凭据扫描仅能提示部分风险。没有命中也需要人工检查。\n")
	if d.Safety.Sensitive {
		b.WriteString("\n**敏感工作区**。请按已批准的样本使用范围限制查阅和转发。\n")
	}
	block(&b, "测试数据模式与样本批准情况", d.Safety.FixtureMode+" / "+d.Safety.SampleApproval)
	jsonBlock("风险与未决项", d.Risks)
	b.WriteString("\n覆盖为用例声明值（declared）。通过只证明已批准用例的结果相符。接受缺口的分支仍列为未覆盖。\n")
	jsonBlock("未覆盖分支", d.Uncovered)
	jsonBlock("逐项豁免", d.Waivers)
	jsonBlock("静态检查", d.Lint)
	jsonBlock("沙箱编译与目录回读", d.Compile)
	if d.Test != nil {
		block(&b, "源端测试执行侧", d.Test.SourceSide)
		if d.Test.ReadonlyApproval != "" {
			block(&b, "生产源只读测试授权摘要", d.Test.ReadonlyApproval)
			b.WriteString("\n**生产源只读测试**。回放须显式指定原执行侧并核对原授权。此授权只允许测试。\n")
		}
	}
	jsonBlock("差分结果和声明覆盖", d.Test)
	jsonBlock("用例文件摘要（不含夹具和观测值）", d.TestFiles)
	jsonBlock("批准所绑定的输入", d.Binding)
	return []byte(b.String())
}
