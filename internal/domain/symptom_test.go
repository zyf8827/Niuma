package domain

import (
	"strings"
	"testing"
)

func TestSymptom_RejectsGuessesAndWorkarounds(t *testing.T) {
	const current = "整月报表导出一直显示生成中"
	next, changed, valid := DecideSymptomRevision(current, current+"，可能是数据库问题", "revise", false)
	if changed || !valid || next != current {
		t.Fatalf("speculation rewrote symptom: %q", next)
	}
	next, changed, valid = DecideSymptomRevision(current, current+"，单日报表可成功导出", "revise", false)
	if !changed || !valid || !strings.Contains(next, "单日报表") {
		t.Fatalf("observable contrast was not retained: %q", next)
	}
}

func TestFirstSymptom_LeavesOutCredentials(t *testing.T) {
	got := FirstSymptom("", []string{"无法导出月报，user@example.com token=example"})
	if strings.Contains(got, "example") || !strings.Contains(got, "无法导出月报") {
		t.Fatalf("unsafe or missing symptom: %q", got)
	}
}
