package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"mendora/internal/domain"
	"mendora/internal/harness/llm"
	"mendora/internal/harness/tool"
)

func TestValidateConclusion_EvidenceGuard(t *testing.T) {
	env := &tool.Env{
		CodeSnapshotExists: func(repo, path string) bool {
			return repo == "backend" && path == "src/order/service.go"
		},
		AttachmentExists: func(fileID string) bool {
			return fileID == "f_01"
		},
	}

	// Empty evidence rejected
	if err := ValidateConclusion(&domain.Conclusion{UserAdvice: "请重试", Confidence: "high"}, env); !errors.Is(err, ErrNoEvidence) {
		t.Fatalf("expected ErrNoEvidence, got %v", err)
	}

	// Non-existent code path rejected
	badPath := &domain.Conclusion{
		UserAdvice: "请重试",
		Confidence: "high",
		Evidence:   []domain.Evidence{{Type: "code", Repo: "backend", Path: "src/fake.go"}},
	}
	if err := ValidateConclusion(badPath, env); err == nil {
		t.Fatalf("expected fabricated code path to be rejected")
	}

	// Low confidence cannot be sent directly
	lowConf := &domain.Conclusion{
		UserAdvice: "可能是网络问题",
		Confidence: "low",
		Evidence:   []domain.Evidence{{Type: "log", FileID: "f_01"}},
	}
	if err := ValidateConclusion(lowConf, env); !errors.Is(err, ErrLowConfDirectAnswer) {
		t.Fatalf("expected ErrLowConfDirectAnswer, got %v", err)
	}

	// Valid evidence-backed conclusion passes
	good := &domain.Conclusion{
		Summary:    "库存超时未重试",
		IssueKind:  domain.IssueKindBug,
		Confidence: "high",
		UserAdvice: "已确认是系统问题并通知研发修复，您当前可稍等 1 分钟后重新提交订单。",
		Evidence: []domain.Evidence{
			{Type: "code", Repo: "backend", Path: "src/order/service.go", Lines: "120-145", Commit: "a1b2c3d"},
			{Type: "log", FileID: "f_01", Lines: "88-92", Excerpt: "inventory timeout"},
		},
	}
	if err := ValidateConclusion(good, env); err != nil {
		t.Fatalf("expected valid conclusion to pass, got %v", err)
	}
	good.Summary = " "
	if err := ValidateConclusion(good, env); !errors.Is(err, ErrMissingSummary) {
		t.Fatalf("expected a missing outcome to be rejected, got %v", err)
	}
}

type fakeProvider struct {
	calls int
}

func (f *fakeProvider) Chat(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
	f.calls++
	if f.calls == 1 {
		return &llm.ChatResponse{
			Model:     "fake-strong",
			TokensIn:  100,
			TokensOut: 50,
			Message: llm.Message{
				Role: "assistant",
				ToolCalls: []llm.ToolCall{{
					ID:   "tc_1",
					Type: "function",
					Function: llm.ToolCallFunction{
						Name:      "yield_done",
						Arguments: `{"ok":true}`,
					},
				}},
			},
		}, nil
	}
	return &llm.ChatResponse{
		Model:   "fake-strong",
		Message: llm.Message{Role: "assistant", Content: "done"},
	}, nil
}

type yieldTool struct{}

func (yieldTool) Name() string            { return "yield_done" }
func (yieldTool) Description() string     { return "yields the run" }
func (yieldTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (yieldTool) Permission() tool.Permission {
	return tool.PermTicketMutate
}
func (yieldTool) Yields() bool { return true }
func (yieldTool) Run(_ context.Context, _ json.RawMessage, _ *tool.Env) (tool.Result, error) {
	return tool.Result{Output: "recorded", Yields: true}, nil
}

func TestRunner_YieldsAndEmitsEvents(t *testing.T) {
	runner := NewRunner(&fakeProvider{})
	var events []*domain.AgentEvent
	res, err := runner.Run(context.Background(), RunRequest{
		RunID:       "run_1",
		ProfileName: "strong",
		System:      "sys",
		InitialUser: "investigate",
		Tools:       tool.NewRegistry(yieldTool{}),
		OnEvent:     func(ev *domain.AgentEvent) { events = append(events, ev) },
	})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if res.StopReason != "yield" || res.Steps != 1 {
		t.Fatalf("expected yield at step 1, got %+v", res)
	}
	if len(events) != 4 { // llm_request, llm_response, tool_call, tool_result
		t.Fatalf("expected 4 emitted events, got %d", len(events))
	}
}

type lengthThenDoneProvider struct{ calls int }

func (p *lengthThenDoneProvider) Chat(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	p.calls++
	if p.calls == 1 {
		return &llm.ChatResponse{
			Model:        "fake",
			FinishReason: "length",
			Message: llm.Message{
				Role: "assistant",
				ToolCalls: []llm.ToolCall{{
					ID:       "tc_trunc",
					Type:     "function",
					Function: llm.ToolCallFunction{Name: "yield_done", Arguments: `{"ok":true`},
				}},
			},
		}, nil
	}
	return &llm.ChatResponse{
		Model:        "fake",
		FinishReason: "stop",
		Message:      llm.Message{Role: "assistant", Content: "recovered"},
	}, nil
}

func TestRunner_TruncatedLengthAndFollowUpInbox(t *testing.T) {
	runner := NewRunner(&lengthThenDoneProvider{})
	inbox := make(chan InboxMessage, 2)
	inbox <- InboxMessage{Mode: InboxFollowUp, Content: "follow-up question"}

	res, err := runner.Run(context.Background(), RunRequest{
		RunID:       "run_trunc",
		ProfileName: "strong",
		System:      "sys",
		InitialUser: "start",
		Tools:       tool.NewRegistry(yieldTool{}),
		Inbox:       inbox,
	})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	// Step 1: length-truncated tool call rejected (did NOT yield!)
	// Step 2: natural stop triggers follow_up inbox -> Step 3 completes
	if res.Steps != 3 || res.StopReason != "end_turn" {
		t.Fatalf("expected 3 steps (trunc reject -> end -> follow_up -> end), got %+v", res)
	}
}

func TestRunnerRequiresWorkflowOutcome(t *testing.T) {
	result, err := NewRunner(compactStubProvider{}).Run(t.Context(), RunRequest{
		InitialUser:        "investigate",
		RequireYieldPrompt: "use a workflow tool",
	})
	if err != nil || result.StopReason != "missing_outcome" || result.Steps != 2 {
		t.Fatalf("plain text after a reminder must not complete the workflow: %+v %v", result, err)
	}
}
