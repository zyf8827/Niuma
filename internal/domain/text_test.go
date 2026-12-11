package domain

import "testing"

func TestNormalizeModelText_ConvertsEscapedNewlinesAndTabs(t *testing.T) {
	raw := "结论：会进入。\\n\\n真正会影响它进不进的，是下面四种情况：\\n1) 该案件没有开启；\\r\\n2) 已调取过\\t备注"
	want := "结论：会进入。\n\n真正会影响它进不进的，是下面四种情况：\n1) 该案件没有开启；\n2) 已调取过\t备注"
	if got := NormalizeModelText(raw); got != want {
		t.Fatalf("NormalizeModelText() = %q, want %q", got, want)
	}
}

func TestNormalizeModelText_PreservesWindowsAndUNCPaths(t *testing.T) {
	cases := []string{
		`请检查日志 C:\new\test.log 和 D:\temp\node_modules`,
		`路径："C:\next\run.txt"`,
		`共享目录 \\fileserver\network\temp`,
		`位置：E:\new\trace.txt`,
	}
	for _, tc := range cases {
		if got := NormalizeModelText(tc); got != tc {
			t.Fatalf("NormalizeModelText(%q) = %q, want unchanged", tc, got)
		}
	}
}

func TestCloneNormalizedTicket_DoesNotMutateOriginal(t *testing.T) {
	orig := &Ticket{
		ID:                "t1",
		Title:             "标题\\n副标题",
		Summary:           "摘要\\n第二行",
		HumanConclusionMD: "人工结论\\n详情",
		TechAssistPrompt:  "协助说明\\t内容",
		AIConclusion: &Conclusion{
			ProblemPhenomenon: "现象\\n详情",
			Summary:           "总结\\n第二行",
			RootCause:         "根因\\n细节",
			SolutionTech:      "方案\\n步骤",
			UserAdvice:        "建议\\n1. 重试",
			AffectedScope:     "v1.0\\nv1.1",
			VerifiedFacts:     []string{"事实\\nA"},
			UnverifiedGaps:    []string{"缺口\\nB"},
			Evidence:          []Evidence{{Type: "log", Excerpt: "line1\\nline2"}},
		},
	}

	cloned := CloneNormalizedTicket(orig)
	if cloned.AIConclusion.UserAdvice != "建议\n1. 重试" ||
		cloned.AIConclusion.RootCause != "根因\n细节" ||
		cloned.AIConclusion.Evidence[0].Excerpt != "line1\nline2" ||
		cloned.Summary != "摘要\n第二行" {
		t.Fatalf("unexpected cloned ticket: %+v, conclusion=%+v", cloned, cloned.AIConclusion)
	}

	if orig.Summary != "摘要\\n第二行" ||
		orig.AIConclusion.UserAdvice != "建议\\n1. 重试" ||
		orig.AIConclusion.Evidence[0].Excerpt != "line1\\nline2" {
		t.Fatalf("original ticket mutated: %+v, conclusion=%+v", orig, orig.AIConclusion)
	}
}
