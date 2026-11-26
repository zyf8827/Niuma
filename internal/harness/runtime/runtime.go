package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"mendora/internal/domain"
	"mendora/internal/harness/llm"
	"mendora/internal/harness/tool"
)

type Limits struct {
	MaxSteps   int
	MaxTokens  int
	MaxElapsed time.Duration
}

// InboxMode follows pi's dual-queue semantics:
// - InboxSteer: delivered immediately after the current tool batch (mid-run steering, e.g. tech assist guidance).
// - InboxFollowUp: delivered only when the agent would otherwise stop, starting another outer turn.
type InboxMode string

const (
	InboxSteer    InboxMode = "steer"
	InboxFollowUp InboxMode = "follow_up"
)

type InboxMessage struct {
	Mode    InboxMode
	Content string
}

// BeforeToolCallHook can inspect or block a tool call before execution (returning non-empty blockReason rejects it).
type BeforeToolCallHook func(ctx context.Context, call llm.ToolCall, env *tool.Env) (blockReason string)

type EventSink func(ev *domain.AgentEvent)

type RunRequest struct {
	RunID          string
	ProfileName    string
	System         string
	InitialUser    string
	Limits         Limits
	Compaction     CompactionConfig
	Tools          *tool.Registry
	Env            *tool.Env
	Inbox          <-chan InboxMessage // Optional dual-mode inbox (steer / follow_up)
	BeforeToolCall BeforeToolCallHook  // Optional pre-execution hook
	OnEvent        EventSink
}

type RunResult struct {
	StopReason  string // yield | end_turn | budget_steps | budget_tokens | budget_time | cancelled | error
	FinalText   string
	Steps       int
	Compactions int
	TokensIn    int
	TokensOut   int
}

type Runner struct {
	provider llm.Provider
}

func NewRunner(provider llm.Provider) *Runner {
	return &Runner{provider: provider}
}

// Run executes the event-sourced agent reasoning loop with pi-inspired safeguards:
// 1. Truncated-response protection (finish_reason == "length" fails tool calls instead of executing partial JSON).
// 2. Dual-mode inbox (steer interrupts between turns; follow_up triggers continuation when agent would stop).
// 3. Automatic parallel execution for pure read-only tool batches, sequential for write/mutating batches.
// 4. Structured context compaction when estimated tokens exceed budget threshold.
func (r *Runner) Run(ctx context.Context, req RunRequest) (*RunResult, error) {
	if req.Limits.MaxSteps <= 0 {
		req.Limits.MaxSteps = 60
	}
	if req.Limits.MaxTokens <= 0 {
		req.Limits.MaxTokens = 1500000
	}
	if req.Limits.MaxElapsed <= 0 {
		req.Limits.MaxElapsed = 20 * time.Minute
	}

	started := time.Now()
	seq := 0
	var emitMu sync.Mutex
	emit := func(typ string, payload any) {
		if req.OnEvent == nil {
			return
		}
		emitMu.Lock()
		seq++
		curSeq := seq
		emitMu.Unlock()
		raw, _ := json.Marshal(payload)
		req.OnEvent(&domain.AgentEvent{
			ID:        domain.NewID("aevt"),
			RunID:     req.RunID,
			Seq:       curSeq,
			Type:      typ,
			Payload:   raw,
			CreatedAt: time.Now().UTC(),
		})
	}

	messages := []llm.Message{
		{Role: "system", Content: req.System},
		{Role: "user", Content: req.InitialUser},
	}

	res := &RunResult{}
	var toolDefs []llm.ToolDefinition
	if req.Tools != nil {
		toolDefs = req.Tools.Definitions()
	}

	var queuedFollowUps []string
	lastUsageTokens := 0
	lastUsageMsgIdx := -1
	drainInbox := func(acceptFollowUp bool) int {
		if req.Inbox == nil {
			return 0
		}
		added := 0
		for {
			select {
			case item := <-req.Inbox:
				if item.Mode == InboxFollowUp && !acceptFollowUp {
					queuedFollowUps = append(queuedFollowUps, item.Content)
					continue
				}
				messages = append(messages, llm.Message{Role: "user", Content: item.Content})
				emit("inbox_message", map[string]string{"mode": string(item.Mode), "content": item.Content})
				added++
			default:
				if acceptFollowUp && len(queuedFollowUps) > 0 {
					for _, fu := range queuedFollowUps {
						messages = append(messages, llm.Message{Role: "user", Content: fu})
						emit("inbox_message", map[string]string{"mode": string(InboxFollowUp), "content": fu})
						added++
					}
					queuedFollowUps = nil
				}
				return added
			}
		}
	}

	for step := 1; ; step++ {
		if ctx.Err() != nil {
			res.StopReason = "cancelled"
			return res, ctx.Err()
		}
		if step > req.Limits.MaxSteps {
			res.StopReason = "budget_steps"
			return res, nil
		}
		if res.TokensIn+res.TokensOut >= req.Limits.MaxTokens {
			res.StopReason = "budget_tokens"
			return res, nil
		}
		if time.Since(started) >= req.Limits.MaxElapsed {
			res.StopReason = "budget_time"
			return res, nil
		}

		drainInbox(false)

		if compacted, didCompact, cerr := CompactIfNeeded(ctx, r.provider, req.ProfileName, messages, lastUsageTokens, lastUsageMsgIdx, req.Compaction); cerr == nil && didCompact {
			oldCount := len(messages)
			messages = compacted
			lastUsageTokens = 0
			lastUsageMsgIdx = -1
			res.Compactions++
			emit("compaction", map[string]any{"before_messages": oldCount, "after_messages": len(messages)})
		}

		res.Steps = step
		emit("llm_request", map[string]any{"step": step, "profile": req.ProfileName, "message_count": len(messages)})

		resp, err := r.provider.Chat(ctx, llm.ChatRequest{
			ProfileName: req.ProfileName,
			Messages:    messages,
			Tools:       toolDefs,
		})
		if err != nil {
			emit("error", map[string]string{"step": fmt.Sprintf("%d", step), "error": err.Error()})
			res.StopReason = "error"
			return res, err
		}

		res.TokensIn += resp.TokensIn
		res.TokensOut += resp.TokensOut
		emit("llm_response", map[string]any{
			"step":          step,
			"model":         resp.Model,
			"finish_reason": resp.FinishReason,
			"tokens_in":     resp.TokensIn,
			"tokens_out":    resp.TokensOut,
			"content":       resp.Message.Content,
			"tool_calls":    len(resp.Message.ToolCalls),
		})

		messages = append(messages, resp.Message)
		if resp.TokensIn+resp.TokensOut > 0 {
			lastUsageTokens = resp.TokensIn + resp.TokensOut
			lastUsageMsgIdx = len(messages) - 1
		}
		if len(resp.Message.ToolCalls) == 0 {
			if drainInbox(true) > 0 {
				continue
			}
			res.FinalText = resp.Message.Content
			res.StopReason = "end_turn"
			return res, nil
		}

		if resp.FinishReason == "length" {
			for _, tc := range resp.Message.ToolCalls {
				errMsg := fmt.Sprintf("Tool call %q was not executed: response hit output token limit (finish_reason=length), so arguments may be truncated. Re-issue with complete arguments.", tc.Function.Name)
				emit("tool_result", map[string]any{"id": tc.ID, "name": tc.Function.Name, "is_error": true, "output": errMsg})
				messages = append(messages, llm.Message{Role: "tool", ToolCallID: tc.ID, Content: errMsg})
			}
			continue
		}

		results := r.executeToolBatch(ctx, resp.Message.ToolCalls, req, emit)
		shouldYield := false
		for i, tc := range resp.Message.ToolCalls {
			tr := results[i]
			messages = append(messages, llm.Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Content:    tr.Output,
			})
			if tr.Yields {
				shouldYield = true
			}
		}
		if shouldYield {
			res.StopReason = "yield"
			return res, nil
		}
	}
}

func (r *Runner) executeToolBatch(ctx context.Context, calls []llm.ToolCall, req RunRequest, emit func(string, any)) []tool.Result {
	canParallel := len(calls) > 1 && req.Tools != nil
	if canParallel {
		for _, tc := range calls {
			t, ok := req.Tools.Get(tc.Function.Name)
			if !ok || t.Permission() != tool.PermReadOnly || t.Yields() {
				canParallel = false
				break
			}
		}
	}

	execOne := func(tc llm.ToolCall) tool.Result {
		emit("tool_call", map[string]any{"id": tc.ID, "name": tc.Function.Name, "arguments": tc.Function.Arguments})
		var tr tool.Result
		if req.BeforeToolCall != nil {
			if reason := req.BeforeToolCall(ctx, tc, req.Env); reason != "" {
				tr = tool.Result{Output: "blocked by hook: " + reason, IsError: true}
				emit("tool_result", map[string]any{"id": tc.ID, "name": tc.Function.Name, "is_error": true, "output": tr.Output})
				return tr
			}
		}
		if req.Tools == nil {
			tr = tool.Result{Output: "no tools registered", IsError: true}
		} else {
			tr, _ = req.Tools.Execute(ctx, tc.Function.Name, json.RawMessage(tc.Function.Arguments), req.Env)
		}
		emit("tool_result", map[string]any{"id": tc.ID, "name": tc.Function.Name, "is_error": tr.IsError, "output": tr.Output})
		return tr
	}

	results := make([]tool.Result, len(calls))
	if !canParallel {
		for i, tc := range calls {
			results[i] = execOne(tc)
		}
		return results
	}

	var wg sync.WaitGroup
	for i, tc := range calls {
		wg.Add(1)
		go func(idx int, call llm.ToolCall) {
			defer wg.Done()
			results[idx] = execOne(call)
		}(i, tc)
	}
	wg.Wait()
	return results
}
