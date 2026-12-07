package kbspec

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPrompt_CoversEveryDirectoryAndType(t *testing.T) {
	for _, want := range []string{
		"faq/", "runbooks/", "known-issues/", "environment/", "modules/",
		"known_issue", "glossary", "fix_state", "confidence", "symptoms", "- 处置：", "**摘要**：",
	} {
		if !strings.Contains(Prompt, want) {
			t.Fatalf("Prompt must mention %q", want)
		}
	}
}

func TestPrompt_StaysASummary(t *testing.T) {
	if n := utf8.RuneCountInString(Prompt); n > PromptMaxRunes {
		t.Fatalf("Prompt has %d runes, more than the %d budget", n, PromptMaxRunes)
	}
}
