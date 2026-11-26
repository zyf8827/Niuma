package runtime

import (
	"context"
	"encoding/json"
	"fmt"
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

type EventSink func(ev *domain.AgentEvent)

type RunRequest struct {
	RunID       string
	ProfileName string
	System      string
	InitialUser string
	Limits      Limits
	Tools       *tool.Registry
	Env         *tool.Env
	Inbox       <-chan string // Optional live inbox messages drained between steps
	OnEvent     EventSink
}

type RunResult struct {
	StopReason string // yield | end_turn | budget_steps | budget_tokens | budget_time | cancelled | error
	FinalText  string
	Steps      int
	TokensIn   int
	TokensOut  int
}

type Runner struct {
	provider llm.Provider
}

func NewRunner(provider llm.Provider) *Runner {
	return &Runner{provider: provider}
}

// Run executes the event-sourced agent reasoning loop with budget enforcement, inbox draining, and tool yield semantics.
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
	emit := func(typ string, payload any) {
		if req.OnEvent == nil {
			return
		}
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

	messages := []llm.Message{
		{Role: "system", Content: req.System},
		{Role: "user", Content: req.InitialUser},
	}

	res := &RunResult{}
	var toolDefs []llm.ToolDefinition
	if req.Tools != nil {
		toolDefs = req.Tools.Definitions()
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

		// Drain any live inbox messages (e.g. new reporter info or tech assist reply) before next LLM call.
		if req.Inbox != nil {
		drainLoop:
			for {
				select {
				case msg := <-req.Inbox:
					messages = append(messages, llm.Message{Role: "user", Content: msg})
					emit("inbox_message", map[string]string{"content": msg})
				default:
					break drainLoop
				}
			}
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
			"step":       step,
			"model":      resp.Model,
			"tokens_in":  resp.TokensIn,
			"tokens_out": resp.TokensOut,
			"content":    resp.Message.Content,
			"tool_calls": len(resp.Message.ToolCalls),
		})

		messages = append(messages, resp.Message)
		if len(resp.Message.ToolCalls) == 0 {
			res.FinalText = resp.Message.Content
			res.StopReason = "end_turn"
			return res, nil
		}

		shouldYield := false
		for _, tc := range resp.Message.ToolCalls {
			emit("tool_call", map[string]any{"id": tc.ID, "name": tc.Function.Name, "arguments": tc.Function.Arguments})
			var tr tool.Result
			if req.Tools == nil {
				tr = tool.Result{Output: "no tools registered", IsError: true}
			} else {
				tr, _ = req.Tools.Execute(ctx, tc.Function.Name, json.RawMessage(tc.Function.Arguments), req.Env)
			}
			emit("tool_result", map[string]any{"id": tc.ID, "name": tc.Function.Name, "is_error": tr.IsError, "output": tr.Output})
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
