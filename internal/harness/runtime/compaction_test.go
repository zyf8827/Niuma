package runtime

import (
	"context"
	"strings"
	"testing"

	"mendora/internal/harness/llm"
)

type compactStubProvider struct{}

func (compactStubProvider) Chat(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
	return &llm.ChatResponse{
		Model:   "stub",
		Message: llm.Message{Role: "assistant", Content: "## Goal\nInvestigate export OOM\n\n## Verified Facts & Evidence\n- Checked excel.go"},
	}, nil
}

func TestCompactIfNeeded_TracksFileOpsAndPreservesToolBoundary(t *testing.T) {
	msgs := []llm.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "investigate export issue"},
		{
			Role: "assistant",
			ToolCalls: []llm.ToolCall{
				{ID: "c1", Type: "function", Function: llm.ToolCallFunction{Name: "read", Arguments: `{"path":"/readonly/repos/backend/excel.go"}`}},
				{ID: "c2", Type: "function", Function: llm.ToolCallFunction{Name: "write", Arguments: `{"path":"/workspace/parse.py"}`}},
			},
		},
		{Role: "tool", ToolCallID: "c1", Content: strings.Repeat("code line\n", 100)},
		{Role: "tool", ToolCallID: "c2", Content: "wrote parse.py"},
		{Role: "assistant", Content: "I checked excel.go and wrote a parser script."},
		{Role: "user", Content: strings.Repeat("recent follow-up context ", 10)},
	}

	compacted, didCompact, err := CompactIfNeeded(context.Background(), compactStubProvider{}, "strong", msgs, 1500, 5, CompactionConfig{
		MaxContextTokens: 2000,
		KeepRecentTokens: 100,
	})
	if err != nil || !didCompact {
		t.Fatalf("expected compaction to trigger, didCompact=%v err=%v", didCompact, err)
	}
	if len(compacted) < 3 {
		t.Fatalf("expected system + summary + kept tail, got %d", len(compacted))
	}
	summary := compacted[1].Content
	if !strings.Contains(summary, "<read-files>\n/readonly/repos/backend/excel.go\n</read-files>") {
		t.Fatalf("expected <read-files> tag in summary, got:\n%s", summary)
	}
	if !strings.Contains(summary, "<modified-files>\n/workspace/parse.py\n</modified-files>") {
		t.Fatalf("expected <modified-files> tag in summary, got:\n%s", summary)
	}
}
