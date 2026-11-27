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
		ID:             domain.NewID("lcall"),
		ProjectID:      usage.ProjectID,
		TicketID:       usage.TicketID,
		RunID:          usage.RunID,
		Role:           domain.AgentRole(usage.Role),
		Profile:        usage.Profile,
		Model:          usage.Model,
		TokensIn:       usage.TokensIn,
		CachedTokensIn: usage.CachedTokensIn,
		TokensOut:      usage.TokensOut,
		CreatedAt:      time.Now().UTC(),
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := s.store.AppendLLMCall(saveCtx, rec); err != nil && s.logger != nil {
		s.logger.Warn("record llm call failed", "model", usage.Model, "error", err)
	}
}

// ModelUsageTotals is input, output and call count for one slice of usage.
type ModelUsageTotals struct {
	Calls          int `json:"calls"`
	TokensIn       int `json:"tokens_in"`
	CachedTokensIn int `json:"cached_tokens_in,omitempty"`
	TokensOut      int `json:"tokens_out"`
}

// ModelUsageRow is usage grouped by model id or agent role.
type ModelUsageRow struct {
	Key            string `json:"key"`
	Calls          int    `json:"calls"`
	TokensIn       int    `json:"tokens_in"`
	CachedTokensIn int    `json:"cached_tokens_in,omitempty"`
	TokensOut      int    `json:"tokens_out"`
}

// ModelUsageBucket is usage for one Beijing calendar day, week, or month.
// Week start is Monday. Start is YYYY-MM-DD for a day or week, and YYYY-MM for a month.
// Models is set on days only.
type ModelUsageBucket struct {
	Start          string          `json:"start"`
	Calls          int             `json:"calls"`
	TokensIn       int             `json:"tokens_in"`
	CachedTokensIn int             `json:"cached_tokens_in,omitempty"`
	TokensOut      int             `json:"tokens_out"`
	Models         []ModelUsageRow `json:"models,omitempty"`
}

type datedUsage struct {
	totals ModelUsageTotals
	models map[string]ModelUsageTotals
}

// ModelUsageReport is the operator view of chat usage.
// A ticket report counts only the ticket agent. The system report counts every agent.
// Days, weeks, and months follow Beijing time and omit periods with no calls.
type ModelUsageReport struct {
	Totals ModelUsageTotals   `json:"totals"`
	Models []ModelUsageRow    `json:"models"`
	Roles  []ModelUsageRow    `json:"roles,omitempty"`
	Days   []ModelUsageBucket `json:"days,omitempty"`
	Weeks  []ModelUsageBucket `json:"weeks,omitempty"`
	Months []ModelUsageBucket `json:"months,omitempty"`
}

// shanghai is fixed at UTC+8. Beijing has no daylight saving.
var shanghai = time.FixedZone("Asia/Shanghai", 8*60*60)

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
	models, roles, days := accumulateUsage(calls, runs, ticketID)
	report := ModelUsageReport{Models: usageRows(models)}
	report.Days, report.Weeks, report.Months = periodBuckets(days)
	if ticketID == "" {
		report.Roles = usageRows(roles)
	}
	for _, row := range report.Models {
		report.Totals.Calls += row.Calls
		report.Totals.TokensIn += row.TokensIn
		report.Totals.CachedTokensIn += row.CachedTokensIn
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
func accumulateUsage(calls []*domain.LLMCall, runs []*domain.AgentRun, ticketID string) (map[string]ModelUsageTotals, map[string]ModelUsageTotals, map[string]datedUsage) {
	models := map[string]ModelUsageTotals{}
	roles := map[string]ModelUsageTotals{}
	days := map[string]datedUsage{}
	covered := map[string]struct{}{}
	add := func(model, role string, at time.Time, n, in, cachedIn, out int) {
		if model == "" {
			model = "未命名模型"
		}
		if role == "" {
			role = "unknown"
		}
		m := models[model]
		m.Calls += n
		m.TokensIn += in
		m.CachedTokensIn += cachedIn
		m.TokensOut += out
		models[model] = m
		r := roles[role]
		r.Calls += n
		r.TokensIn += in
		r.CachedTokensIn += cachedIn
		r.TokensOut += out
		roles[role] = r
		if at.IsZero() {
			return
		}
		key := at.In(shanghai).Format("2006-01-02")
		day := days[key]
		day.totals.Calls += n
		day.totals.TokensIn += in
		day.totals.CachedTokensIn += cachedIn
		day.totals.TokensOut += out
		if day.models == nil {
			day.models = map[string]ModelUsageTotals{}
		}
		dm := day.models[model]
		dm.Calls += n
		dm.TokensIn += in
		dm.CachedTokensIn += cachedIn
		dm.TokensOut += out
		day.models[model] = dm
		days[key] = day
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
		add(c.Model, string(c.Role), c.CreatedAt, 1, c.TokensIn, c.CachedTokensIn, c.TokensOut)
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
		add(run.Model, string(run.Role), run.StartedAt, 0, run.TokensIn, 0, run.TokensOut)
	}
	return models, roles, days
}

func periodBuckets(days map[string]datedUsage) (dayRows, weekRows, monthRows []ModelUsageBucket) {
	if len(days) == 0 {
		return nil, nil, nil
	}
	totals := map[string]ModelUsageTotals{}
	weeks := map[string]ModelUsageTotals{}
	months := map[string]ModelUsageTotals{}
	for day, v := range days {
		totals[day] = v.totals
		addBucket(weeks, weekStart(day), v.totals)
		addBucket(months, day[:7], v.totals)
	}
	dayRows = usageBuckets(totals)
	for i := range dayRows {
		models := usageRows(days[dayRows[i].Start].models)
		if len(models) > 0 {
			dayRows[i].Models = models
		}
	}
	return dayRows, usageBuckets(weeks), usageBuckets(months)
}

func addBucket(dst map[string]ModelUsageTotals, key string, v ModelUsageTotals) {
	cur := dst[key]
	cur.Calls += v.Calls
	cur.TokensIn += v.TokensIn
	cur.CachedTokensIn += v.CachedTokensIn
	cur.TokensOut += v.TokensOut
	dst[key] = cur
}

func weekStart(day string) string {
	t, err := time.ParseInLocation("2006-01-02", day, shanghai)
	if err != nil {
		return day
	}
	delta := (int(t.Weekday()) + 6) % 7
	return t.AddDate(0, 0, -delta).Format("2006-01-02")
}

func usageBuckets(grouped map[string]ModelUsageTotals) []ModelUsageBucket {
	rows := make([]ModelUsageBucket, 0, len(grouped))
	for key, v := range grouped {
		rows = append(rows, ModelUsageBucket{Start: key, Calls: v.Calls, TokensIn: v.TokensIn, CachedTokensIn: v.CachedTokensIn, TokensOut: v.TokensOut})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Start < rows[j].Start })
	return rows
}

func usageRows(grouped map[string]ModelUsageTotals) []ModelUsageRow {
	rows := make([]ModelUsageRow, 0, len(grouped))
	for key, v := range grouped {
		rows = append(rows, ModelUsageRow{Key: key, Calls: v.Calls, TokensIn: v.TokensIn, CachedTokensIn: v.CachedTokensIn, TokensOut: v.TokensOut})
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
