package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/harness/tool"
)

type Limits struct {
	MaxSteps   int // Zero uses the default, negative disables this limit.
	MaxTokens  int // Zero uses the default, negative disables this limit.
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
	RequireYieldPrompt string // Optional one-time retry after a model response without a workflow outcome.
	RunID              string
	ProfileName        string
	System             string
	InitialUser        string
	History            []llm.Message             // Completed transcript, excluding the system message.
	SaveHistory        func([]llm.Message) error // Receives a complete prefix without outstanding tool calls.
	Limits             Limits
	Compaction         CompactionConfig
	Tools              *tool.Registry
	Env                *tool.Env
	Inbox              <-chan InboxMessage                   // Optional dual-mode inbox (steer / follow_up)
	LoadSteering       func(context.Context) (string, error) // Optional source of a batch of steering input.
	BeforeToolCall     BeforeToolCallHook                    // Optional pre-execution hook
	OnEvent            EventSink
	EnableStallGuard   bool
}

type RunResult struct {
	StopReason     string // yield | end_turn | missing_outcome | budget_steps | budget_tokens | budget_time | cancelled | error
	FinalText      string
	Steps          int
	Compactions    int
	TokensIn       int
	CachedTokensIn int
	TokensOut      int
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
	ctx = llm.WithModelRun(ctx)
	if req.Limits.MaxSteps == 0 {
		req.Limits.MaxSteps = 60
	}
	if req.Limits.MaxTokens == 0 {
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
		defer emitMu.Unlock()
		seq++
		raw, _ := json.Marshal(payload)
		req.OnEvent(&domain.AgentEvent{
			ID:        domain.NewID("aevt"),
			RunID:     req.RunID,
			Seq:       seq,
			Type:      typ,
			Payload:   raw,
			CreatedAt: time.Now().UTC(),
		})
	}

	messages := make([]llm.Message, 1, len(req.History)+2)
	messages[0] = llm.Message{Role: "system", Content: req.System}
	messages = append(messages, req.History...)
	if req.InitialUser != "" || len(req.History) == 0 {
		messages = append(messages, llm.Message{Role: "user", Content: req.InitialUser})
	}

	res := &RunResult{}
	saveHistory := func() error {
		if req.SaveHistory == nil {
			return nil
		}
		if err := req.SaveHistory(messages[1:]); err != nil {
			res.StopReason = "error"
			emit("error", map[string]string{"error": "could not save the session checkpoint"})
			return fmt.Errorf("save session checkpoint: %w", err)
		}
		return nil
	}
	dirty := req.InitialUser != "" || len(req.History) == 0

	var toolDefs []llm.ToolDefinition
	if req.Tools != nil {
		toolDefs = req.Tools.Definitions()
	}

	var queuedFollowUps []string
	remindedToYield := false
	lastUsageTokens := 0
	lastUsageMsgIdx := -1
	stall := newStallDetector(req.EnableStallGuard, started, req.Limits.MaxElapsed)
	appendInbox := func(item InboxMessage) {
		messages = append(messages, llm.Message{Role: "user", Content: item.Content})
		emit("inbox_message", map[string]string{"mode": string(item.Mode), "content": item.Content})
	}
	loadSteering := func() (string, error) {
		if req.LoadSteering == nil {
			return "", nil
		}
		content, err := req.LoadSteering(ctx)
		if err != nil {
			res.StopReason = "error"
			if ctx.Err() != nil {
				res.StopReason = "cancelled"
			}
		}
		return content, err
	}
	drainInbox := func(acceptFollowUp bool) int {
		if req.Inbox == nil && len(queuedFollowUps) == 0 {
			return 0
		}
		added := 0
		for {
			select {
			case item, ok := <-req.Inbox:
				if !ok {
					req.Inbox = nil
					continue
				}
				if item.Mode == InboxFollowUp && !acceptFollowUp {
					queuedFollowUps = append(queuedFollowUps, item.Content)
					continue
				}
				appendInbox(item)
				added++
			default:
				if acceptFollowUp && len(queuedFollowUps) > 0 {
					for _, fu := range queuedFollowUps {
						appendInbox(InboxMessage{Mode: InboxFollowUp, Content: fu})
						added++
					}
					queuedFollowUps = nil
				}
				return added
			}
		}
	}

	var steering string
	for step := 1; ; step++ {
		if ctx.Err() != nil {
			res.StopReason = "cancelled"
			return res, ctx.Err()
		}
		if req.Limits.MaxSteps > 0 && step > req.Limits.MaxSteps {
			res.StopReason = "budget_steps"
			return res, nil
		}
		if req.Limits.MaxTokens > 0 && res.TokensIn+res.TokensOut >= req.Limits.MaxTokens {
			res.StopReason = "budget_tokens"
			return res, nil
		}
		if time.Since(started) >= req.Limits.MaxElapsed {
			res.StopReason = "budget_time"
			return res, nil
		}

		if drainInbox(false) > 0 {
			dirty = true
		}
		if steering == "" {
			var err error
			steering, err = loadSteering()
			if err != nil {
				return res, err
			}
		}
		if steering != "" {
			appendInbox(InboxMessage{Mode: InboxSteer, Content: steering})
			steering = ""
			remindedToYield = false
			dirty = true
		}

		if compacted, didCompact, cerr := CompactIfNeeded(ctx, r.provider, req.ProfileName, messages, lastUsageTokens, lastUsageMsgIdx, req.Compaction); cerr == nil && didCompact {
			oldCount := len(messages)
			messages = compacted
			lastUsageTokens = 0
			lastUsageMsgIdx = -1
			res.Compactions++
			dirty = true
			emit("compaction", map[string]any{"before_messages": oldCount, "after_messages": len(messages)})
		}

		if dirty {
			if err := saveHistory(); err != nil {
				return res, err
			}
			dirty = false
		}

		res.Steps = step
		var resp *llm.ChatResponse
		var err error
		for attempt := 0; attempt < 2; attempt++ {
			emit("llm_request", map[string]any{"step": step, "profile": req.ProfileName, "message_count": len(messages)})
			resp, err = r.provider.Chat(ctx, llm.ChatRequest{
				ProfileName: req.ProfileName,
				Messages:    messages,
				Tools:       toolDefs,
			})
			if err == nil || attempt > 0 || !errors.Is(err, llm.ErrContextLengthExceeded) {
				break
			}
			compacted, didCompact, cerr := ForceCompact(ctx, r.provider, req.ProfileName, messages, req.Compaction)
			if cerr != nil || !didCompact {
				break
			}
			oldCount := len(messages)
			messages = compacted
			lastUsageTokens = 0
			lastUsageMsgIdx = -1
			res.Compactions++
			emit("compaction", map[string]any{"before_messages": oldCount, "after_messages": len(messages), "emergency": true})
			if saveErr := saveHistory(); saveErr != nil {
				return res, saveErr
			}
		}
		if err != nil {
			emit("error", map[string]string{"step": fmt.Sprintf("%d", step), "error": err.Error()})
			res.StopReason = "error"
			return res, err
		}

		res.TokensIn += resp.TokensIn
		res.CachedTokensIn += resp.CachedTokensIn
		res.TokensOut += resp.TokensOut
		emit("llm_response", map[string]any{
			"step":             step,
			"model":            resp.Model,
			"finish_reason":    resp.FinishReason,
			"tokens_in":        resp.TokensIn,
			"cached_tokens_in": resp.CachedTokensIn,
			"tokens_out":       resp.TokensOut,
			"content":          resp.Message.Content,
			"tool_calls":       len(resp.Message.ToolCalls),
		})

		messages = append(messages, resp.Message)
		if resp.TokensIn+resp.TokensOut > 0 {
			lastUsageTokens = resp.TokensIn + resp.TokensOut
			lastUsageMsgIdx = len(messages) - 1
		}
		steering, err = loadSteering()
		if err != nil {
			return res, err
		}
		if steering != "" {
			for _, tc := range resp.Message.ToolCalls {
				const result = "New steering input arrived. This tool call was skipped. Reconsider it using the new input."
				emit("tool_result", map[string]any{"id": tc.ID, "name": tc.Function.Name, "is_error": true, "output": result})
				messages = append(messages, llm.Message{Role: "tool", ToolCallID: tc.ID, Content: result})
			}
			continue
		}
		if len(resp.Message.ToolCalls) == 0 {
			followUps := drainInbox(true)
			if followUps == 0 && req.RequireYieldPrompt != "" && !remindedToYield {
				remindedToYield = true
				messages = append(messages, llm.Message{Role: "user", Content: req.RequireYieldPrompt})
				followUps++
			}
			if err := saveHistory(); err != nil {
				return res, err
			}
			if followUps > 0 {
				continue
			}
			res.FinalText = resp.Message.Content
			res.StopReason = "end_turn"
			if req.RequireYieldPrompt != "" {
				res.StopReason = "missing_outcome"
			}
			return res, nil
		}

		if resp.FinishReason == "length" {
			for _, tc := range resp.Message.ToolCalls {
				errMsg := fmt.Sprintf("Tool call %q was not executed: response hit output token limit (finish_reason=length), so arguments may be truncated. Re-issue with complete arguments.", tc.Function.Name)
				emit("tool_result", map[string]any{"id": tc.ID, "name": tc.Function.Name, "is_error": true, "output": errMsg})
				messages = append(messages, llm.Message{Role: "tool", ToolCallID: tc.ID, Content: errMsg})
			}
			if err := saveHistory(); err != nil {
				return res, err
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
		if err := saveHistory(); err != nil {
			return res, err
		}
		if shouldYield {
			res.StopReason = "yield"
			return res, nil
		}
		if hint := stall.observeBatch(resp.Message.ToolCalls, results); hint != "" {
			appendInbox(InboxMessage{Mode: InboxSteer, Content: hint})
			dirty = true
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
