package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/harness/sandbox"
	"niuma/internal/knowledge/builtin"
	"niuma/internal/store"
)

func TestTicketWorker_DeadlineSavesHandoffAndEscalates(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	project := &domain.Project{ID: "project", Key: "TJ"}
	if err := st.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	tk := &domain.Ticket{ID: "ticket", ProjectID: project.ID, Number: "TJ-1", Title: "旧界面出现条件", Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI}
	created := newTicketEvent(tk.ID, "status_changed", "system", nil)
	created.AgentTrigger = "ticket.created"
	if err := st.CreateTicket(ctx, tk, created); err != nil {
		t.Fatal(err)
	}
	prior := &domain.AgentRun{ID: "earlier-run", ProjectID: project.ID, TicketID: tk.ID, Role: domain.AgentRoleTicket, Status: "completed", TokensIn: 20_000_000}
	if err := st.CreateAgentRun(ctx, prior); err != nil {
		t.Fatal(err)
	}
	for seq := 1; seq <= 30; seq++ {
		content := "后续检查"
		if seq == 1 {
			content = "最初通过缩略图定位页面"
		}
		payload, _ := json.Marshal(map[string]string{"name": "read", "output": content})
		if err := st.AppendAgentEvent(ctx, &domain.AgentEvent{RunID: prior.ID, Seq: seq, Type: "tool_result", Payload: payload}); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	kb := builtin.NewService(cfg.Storage.DataDir)
	const excerpt = "工作台入口有两种布局。"
	if _, err := kb.Write(project.Key, "faq/layout.md", excerpt, "test", "fixture"); err != nil {
		t.Fatal(err)
	}
	var investigationCalls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []llm.Message
			Tools    []llm.ToolDefinition
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		reason := "tool_calls"
		message := llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{
			{ID: "read", Type: "function", Function: llm.ToolCallFunction{Name: "kb_read", Arguments: `{"path":"faq/layout.md"}`}},
		}}
		if req.Messages[0].Content == ticketHandoffPrompt {
			material := req.Messages[1].Content
			if len(req.Tools) != 0 || !strings.Contains(material, excerpt) ||
				!strings.Contains(material, "最初通过缩略图定位页面") || strings.Count(material, "后续检查") != 29 {
				t.Errorf("handoff request did not contain the completed check without tools: %+v", req)
			}
			reason = "stop"
			message = llm.Message{Role: "assistant", Content: "整理结果\n" + `{"phenomenon":"确认旧界面出现条件","checks":["查阅布局说明"],"result":"已确认工作台有两种布局","gaps":"待确认现场入口","next_step":["请提问人补充现场版本和操作入口"],"evidence":[{"type":"kb","path":"faq/layout.md","excerpt":"工作台入口有两种布局。"},{"type":"kb","path":"faq/layout.md","excerpt":"虚构的依据"}]}`}
		} else if !strings.Contains(req.Messages[0].Content, "## 先确认要排查的问题") {
			t.Error("investigation prompt is missing early clarification")
		} else if investigationCalls.Add(1) > 65 {
			<-r.Context().Done()
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"finish_reason": reason, "message": message}},
			"usage":   map[string]int{"prompt_tokens": 50000, "completion_tokens": 2},
		})
	}))
	defer model.Close()
	cfg.LLM.DefaultModelProfile = "test"
	cfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: model.URL, APIKey: "test"}
	s := NewServer(cfg, st, nil, nil, kb, nil, slog.Default())
	if err := s.processTicketAgentEvent(ctx, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	current, err := st.GetTicket(ctx, tk.ID)
	if err != nil || current.Status != domain.TicketStatusEscalated || current.HandlingMode != domain.HandlingModeHuman || current.AIConclusion != nil {
		t.Fatalf("ticket after budget = %+v, %v", current, err)
	}
	events, err := st.ListTicketEvents(ctx, tk.ID)
	if err != nil || len(events) != 2 || events[1].Type != "agent_budget_exhausted" {
		t.Fatalf("handoff event missing: %+v, %v", events, err)
	}
	var handoff struct {
		StopReason string            `json:"stop_reason"`
		Phenomenon string            `json:"phenomenon"`
		Checks     string            `json:"checks"`
		Result     string            `json:"result"`
		NextStep   string            `json:"next_step"`
		Evidence   []domain.Evidence `json:"evidence"`
	}
	if err := json.Unmarshal(events[1].Payload, &handoff); err != nil || handoff.StopReason != "budget_time" || handoff.Phenomenon != "确认旧界面出现条件" || handoff.Checks != "查阅布局说明" || handoff.Result != "已确认工作台有两种布局" ||
		handoff.NextStep != "请提问人补充现场版本和操作入口" || len(handoff.Evidence) != 1 || handoff.Evidence[0].Excerpt != excerpt {
		t.Fatalf("handoff payload = %s, %v", events[1].Payload, err)
	}
	runs, err := st.ListAgentRuns(ctx, tk.ID)
	if err != nil || len(runs) != 2 || investigationCalls.Load() != 66 || runs[0].TokensIn != 66*50000 || runs[0].TokensOut != 66*2 {
		t.Fatalf("handoff usage missing from run: %+v, %v", runs, err)
	}
}

func TestTicketWorker_TimeoutWithoutTranscriptStillEscalates(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	project := &domain.Project{ID: "project", Key: "TJ"}
	tk := &domain.Ticket{ID: "ticket", ProjectID: project.ID, Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI}
	if err := st.CreateTicket(ctx, tk); err != nil {
		t.Fatal(err)
	}
	s := NewServer(config.Default(), st, nil, nil, nil, nil, slog.Default())
	report := map[string]any{"stop_reason": "budget_time"}
	if err := s.finishTicketBudget(ctx, project, tk, tk.Revision, nil, report, nil, llm.ResolvedModel{}, sandbox.MountSpec{}); err != nil {
		t.Fatal(err)
	}
	events, err := st.ListTicketEvents(ctx, tk.ID)
	if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Payload), `"stop_reason":"budget_time"`) ||
		!strings.Contains(string(events[0].Payload), "请人工查阅") {
		t.Fatalf("timeout handoff missing: %+v, %v", events, err)
	}
	if err := s.finishTicketBudget(ctx, project, tk, tk.Revision, nil, report, nil, llm.ResolvedModel{}, sandbox.MountSpec{}); err != store.ErrConflict {
		t.Fatalf("second timeout was not rejected: %v", err)
	}
}

func TestTicketWorker_ModelErrorAndMissingOutcomeSaveHandoffAndEscalate(t *testing.T) {
	for _, mode := range []string{"model_error", "missing_outcome"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			st := store.NewMemoryStore()
			project := &domain.Project{ID: "p_" + mode, Key: "ESC"}
			if err := st.CreateProject(ctx, project); err != nil {
				t.Fatal(err)
			}
			tk := &domain.Ticket{
				ID: "t_" + mode, ProjectID: project.ID, Number: "ESC-1", Title: "异常交接测试",
				Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI,
			}
			created := newTicketEvent(tk.ID, "status_changed", "system", nil)
			created.AgentTrigger = "ticket.created"
			if err := st.CreateTicket(ctx, tk, created); err != nil {
				t.Fatal(err)
			}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Messages []llm.Message
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				if len(req.Messages) > 0 && req.Messages[0].Content == ticketHandoffPrompt {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"choices": []any{map[string]any{
							"finish_reason": "stop",
							"message": map[string]string{
								"role":    "assistant",
								"content": `{"phenomenon":"异常测试","checks":"已读取工单","result":"尚未定位根因","gaps":"缺少现场日志","next_step":"请人工补充日志"}`,
							},
						}},
					})
					return
				}
				if mode == "model_error" {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":{"code":"400","message":"bad param"}}`))
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []any{map[string]any{
						"finish_reason": "stop",
						"message":       map[string]string{"role": "assistant", "content": "只回复纯文本"},
					}},
				})
			}))
			defer srv.Close()

			cfg := config.Default()
			cfg.Storage.DataDir = t.TempDir()
			cfg.LLM.DefaultModelProfile = "test"
			cfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
			cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: srv.URL, APIKey: "k"}

			s := NewServer(cfg, st, nil, nil, nil, nil, slog.Default())
			if err := s.ProcessTicketAgentEvent(ctx); err != nil {
				t.Fatalf("ProcessTicketAgentEvent failed: %v", err)
			}
			updated, err := st.GetTicket(ctx, tk.ID)
			if err != nil || updated.Status != domain.TicketStatusEscalated || updated.HandlingMode != domain.HandlingModeHuman {
				t.Fatalf("expected ticket to escalate on %s, got %+v err=%v", mode, updated, err)
			}
			events, err := st.ListTicketEvents(ctx, tk.ID)
			if err != nil || len(events) < 2 || events[len(events)-1].Type != "agent_budget_exhausted" {
				t.Fatalf("expected agent_budget_exhausted handoff event, got %+v err=%v", events, err)
			}
		})
	}
}
