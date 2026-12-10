package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/harness/tool"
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
	good.Summary = "库存超时未重试"
	good.UserAdvice = " 口径核对中。 "
	if err := ValidateConclusion(good, env); !errors.Is(err, ErrPlaceholderAnswer) {
		t.Fatalf("expected a placeholder answer to be rejected, got %v", err)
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

type stallScriptedProvider struct {
	calls        int
	sawStallHint []string
}

func (p *stallScriptedProvider) Chat(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	p.calls++
	for _, m := range req.Messages {
		if m.Role == "user" && len(m.Content) > 0 && (m.Content[0] == '\xe5') { // starts with "停滞"
			p.sawStallHint = append(p.sawStallHint, m.Content)
		}
	}
	if p.calls <= 3 {
		return &llm.ChatResponse{
			Model: "fake",
			Message: llm.Message{
				Role: "assistant",
				ToolCalls: []llm.ToolCall{{
					ID:   "tc_search",
					Type: "function",
					Function: llm.ToolCallFunction{
						Name:      "kb_search",
						Arguments: `{"query":"missing_key"}`,
					},
				}},
			},
		}, nil
	}
	if p.calls <= 5 {
		return &llm.ChatResponse{
			Model: "fake",
			Message: llm.Message{
				Role: "assistant",
				ToolCalls: []llm.ToolCall{{
					ID:   "tc_bash",
					Type: "function",
					Function: llm.ToolCallFunction{
						Name:      "bash",
						Arguments: `{"command":"sleep 5 && cat out.txt"}`,
					},
				}},
			},
		}, nil
	}
	return &llm.ChatResponse{
		Model:   "fake",
		Message: llm.Message{Role: "assistant", Content: "done"},
	}, nil
}

type emptyKBSearchTool struct{}

func (emptyKBSearchTool) Name() string            { return "kb_search" }
func (emptyKBSearchTool) Description() string     { return "search kb" }
func (emptyKBSearchTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (emptyKBSearchTool) Permission() tool.Permission {
	return tool.PermReadOnly
}
func (emptyKBSearchTool) Yields() bool { return false }
func (emptyKBSearchTool) Run(_ context.Context, _ json.RawMessage, _ *tool.Env) (tool.Result, error) {
	return tool.Result{Output: "[]"}, nil
}

type dummyBashTool struct{}

func (dummyBashTool) Name() string            { return "bash" }
func (dummyBashTool) Description() string     { return "run bash" }
func (dummyBashTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (dummyBashTool) Permission() tool.Permission {
	return tool.PermWriteWorkspace
}
func (dummyBashTool) Yields() bool { return false }
func (dummyBashTool) Run(_ context.Context, _ json.RawMessage, _ *tool.Env) (tool.Result, error) {
	return tool.Result{Output: "ok"}, nil
}

func TestRunner_StallGuardDetectsRepeatSearchAndSleepPolling(t *testing.T) {
	prov := &stallScriptedProvider{}
	var inboxEvents []string
	res, err := NewRunner(prov).Run(t.Context(), RunRequest{
		RunID:            "run_stall",
		ProfileName:      "strong",
		System:           "sys",
		InitialUser:      "investigate",
		EnableStallGuard: true,
		Tools:            tool.NewRegistry(emptyKBSearchTool{}, dummyBashTool{}),
		OnEvent: func(ev *domain.AgentEvent) {
			if ev.Type == "inbox_message" {
				inboxEvents = append(inboxEvents, string(ev.Payload))
			}
		},
	})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if res.StopReason != "end_turn" || len(inboxEvents) != 2 {
		t.Fatalf("expected 2 deduplicated stall steer events, got stop=%s events=%v", res.StopReason, inboxEvents)
	}
}

type emergencyCompactProvider struct {
	chatCalls    int
	compactCalls int
}

func (p *emergencyCompactProvider) Chat(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	if len(req.Messages) > 0 && req.Messages[0].Role == "system" && strings.Contains(req.Messages[0].Content, "summarization assistant") {
		p.compactCalls++
		return &llm.ChatResponse{
			Model:   "fake",
			Message: llm.Message{Role: "assistant", Content: "## Goal\ncompacted"},
		}, nil
	}
	p.chatCalls++
	if p.chatCalls == 1 {
		return nil, fmt.Errorf("llm provider test returned HTTP 400 (%w)", llm.ErrContextLengthExceeded)
	}
	return &llm.ChatResponse{
		Model:        "fake",
		FinishReason: "stop",
		Message:      llm.Message{Role: "assistant", Content: "recovered after emergency compaction"},
	}, nil
}

func TestRunner_EmergencyCompactRetriesOnContextLengthExceeded(t *testing.T) {
	prov := &emergencyCompactProvider{}
	var compactedEvents []string
	res, err := NewRunner(prov).Run(t.Context(), RunRequest{
		RunID:       "run_ctx_400",
		ProfileName: "strong",
		System:      "sys",
		InitialUser: "latest question",
		History: []llm.Message{
			{Role: "user", Content: "turn 1"},
			{Role: "assistant", Content: "answer 1"},
			{Role: "user", Content: "turn 2"},
			{Role: "assistant", Content: "answer 2"},
		},
		OnEvent: func(ev *domain.AgentEvent) {
			if ev.Type == "compaction" {
				compactedEvents = append(compactedEvents, string(ev.Payload))
			}
		},
	})
	if err != nil {
		t.Fatalf("expected emergency compaction recovery, got err=%v", err)
	}
	if res.Compactions != 1 || prov.compactCalls != 1 || prov.chatCalls != 2 || len(compactedEvents) != 1 || !strings.Contains(compactedEvents[0], `"emergency":true`) {
		t.Fatalf("unexpected recovery stats: res=%+v compact=%d chat=%d events=%v", res, prov.compactCalls, prov.chatCalls, compactedEvents)
	}
}
