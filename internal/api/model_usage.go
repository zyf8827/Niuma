package api

import (
	"context"
	"net/http"
	"sort"
	"time"

	"github.com/go-chi/chi/v5"

	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/harness/llm"
	"mendora/internal/harness/runtime"
)

func (s *Server) llmGateway(cfg config.LLMConfig) *llm.OpenAICompatGateway {
	gw := llm.NewGateway(cfg, nil)
	gw.SetHTTPTimeout(s.llmHTTPTimeout())
	gw.SetUsageRecorder(s)
	return gw
}

func (s *Server) llmHTTPTimeout() time.Duration {
	s.cfgMu.RLock()
	sec := s.cfg.Harness.LLMTimeoutSec
	s.cfgMu.RUnlock()
	if sec <= 0 {
		sec = 120
	}
	if sec > 600 {
		sec = 600
	}
	return time.Duration(sec) * time.Second
}

func (s *Server) harnessCompaction(maxContext int) runtime.CompactionConfig {
	s.cfgMu.RLock()
	h := s.cfg.Harness
	s.cfgMu.RUnlock()
	return runtime.CompactionConfig{
		MaxContextTokens: maxContext,
		KeepRecentTokens: h.CompactionKeepRecentTokens,
		TriggerRatio:     h.CompactionTriggerRatio,
	}
}

// RecordLLMCall stores one successful chat. A write failure does not fail the model call.
func (s *Server) RecordLLMCall(ctx context.Context, usage llm.CallUsage) {
	if usage.Role == "" && usage.ProjectID == "" {
		return
	}
	rec := &domain.LLMCall{
		ID:        domain.NewID("lcall"),
		ProjectID: usage.ProjectID,
		TicketID:  usage.TicketID,
		RunID:     usage.RunID,
		Role:      domain.AgentRole(usage.Role),
		Profile:   usage.Profile,
		Model:     usage.Model,
		TokensIn:  usage.TokensIn,
		TokensOut: usage.TokensOut,
		CreatedAt: time.Now().UTC(),
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := s.store.AppendLLMCall(saveCtx, rec); err != nil && s.logger != nil {
		s.logger.Warn("record llm call failed", "model", usage.Model, "error", err)
	}
}

// ModelUsageTotals is input, output and call count for one slice of usage.
type ModelUsageTotals struct {
	Calls     int `json:"calls"`
	TokensIn  int `json:"tokens_in"`
	TokensOut int `json:"tokens_out"`
}

// ModelUsageRow is usage grouped by model id or agent role.
type ModelUsageRow struct {
	Key       string `json:"key"`
	Calls     int    `json:"calls"`
	TokensIn  int    `json:"tokens_in"`
	TokensOut int    `json:"tokens_out"`
}

// ModelUsageReport is the operator view of chat usage.
// A ticket report counts only the ticket agent. The system report counts every agent.
type ModelUsageReport struct {
	Totals ModelUsageTotals `json:"totals"`
	Models []ModelUsageRow  `json:"models"`
	Roles  []ModelUsageRow  `json:"roles,omitempty"`
}

func (s *Server) handleSystemModelUsage(w http.ResponseWriter, r *http.Request) {
	report, err := s.modelUsageReport(r.Context(), "")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取模型用量")
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) handleTicketModelUsage(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if _, err := s.store.GetTicket(r.Context(), id); err != nil {
		writeErr(w, http.StatusNotFound, "工单不存在")
		return
	}
	report, err := s.modelUsageReport(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取模型用量")
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) modelUsageReport(ctx context.Context, ticketID string) (ModelUsageReport, error) {
	calls, err := s.store.ListLLMCalls(ctx)
	if err != nil {
		return ModelUsageReport{}, err
	}
	runs, err := s.store.ListAgentRuns(ctx, ticketID)
	if err != nil {
		return ModelUsageReport{}, err
	}
	return summarizeModelUsage(calls, runs, ticketID), nil
}

func summarizeModelUsage(calls []*domain.LLMCall, runs []*domain.AgentRun, ticketID string) ModelUsageReport {
	models, roles := accumulateUsage(calls, runs, ticketID)
	report := ModelUsageReport{Models: usageRows(models)}
	if ticketID == "" {
		report.Roles = usageRows(roles)
	}
	for _, row := range report.Models {
		report.Totals.Calls += row.Calls
		report.Totals.TokensIn += row.TokensIn
		report.Totals.TokensOut += row.TokensOut
	}
	return report
}

func ticketAgentUsageByTicket(calls []*domain.LLMCall, runs []*domain.AgentRun) map[string]ModelUsageTotals {
	ids := map[string]struct{}{}
	for _, c := range calls {
		if c != nil && c.Role == domain.AgentRoleTicket && c.TicketID != "" {
			ids[c.TicketID] = struct{}{}
		}
	}
	for _, run := range runs {
		if run != nil && run.Role == domain.AgentRoleTicket && run.TicketID != "" && (run.TokensIn != 0 || run.TokensOut != 0) {
			ids[run.TicketID] = struct{}{}
		}
	}
	out := map[string]ModelUsageTotals{}
	for id := range ids {
		report := summarizeModelUsage(calls, runs, id)
		out[id] = report.Totals
	}
	return out
}

// shortcut: runs recorded before llm_calls contribute tokens only, with zero calls.
func accumulateUsage(calls []*domain.LLMCall, runs []*domain.AgentRun, ticketID string) (map[string]ModelUsageTotals, map[string]ModelUsageTotals) {
	models := map[string]ModelUsageTotals{}
	roles := map[string]ModelUsageTotals{}
	covered := map[string]struct{}{}
	add := func(model, role string, n, in, out int) {
		if model == "" {
			model = "未命名模型"
		}
		if role == "" {
			role = "unknown"
		}
		m := models[model]
		m.Calls += n
		m.TokensIn += in
		m.TokensOut += out
		models[model] = m
		r := roles[role]
		r.Calls += n
		r.TokensIn += in
		r.TokensOut += out
		roles[role] = r
	}
	match := func(id string, role domain.AgentRole) bool {
		if ticketID == "" {
			return true
		}
		return id == ticketID && role == domain.AgentRoleTicket
	}
	for _, c := range calls {
		if c == nil || !match(c.TicketID, c.Role) {
			continue
		}
		if c.RunID != "" {
			covered[c.RunID] = struct{}{}
		}
		add(c.Model, string(c.Role), 1, c.TokensIn, c.TokensOut)
	}
	for _, run := range runs {
		if run == nil || !match(run.TicketID, run.Role) {
			continue
		}
		if _, ok := covered[run.ID]; ok {
			continue
		}
		if run.TokensIn == 0 && run.TokensOut == 0 {
			continue
		}
		add(run.Model, string(run.Role), 0, run.TokensIn, run.TokensOut)
	}
	return models, roles
}

func usageRows(grouped map[string]ModelUsageTotals) []ModelUsageRow {
	rows := make([]ModelUsageRow, 0, len(grouped))
	for key, v := range grouped {
		rows = append(rows, ModelUsageRow{Key: key, Calls: v.Calls, TokensIn: v.TokensIn, TokensOut: v.TokensOut})
	}
	sort.Slice(rows, func(i, j int) bool {
		left := rows[i].TokensIn + rows[i].TokensOut
		right := rows[j].TokensIn + rows[j].TokensOut
		if left != right {
			return left > right
		}
		return rows[i].Key < rows[j].Key
	})
	return rows
}
