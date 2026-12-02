package api

import (
	"context"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/harness/runtime"
	"niuma/internal/store"
)

func (s *Server) llmGateway(cfg config.LLMConfig) *llm.OpenAICompatGateway {
	gw := llm.NewGateway(cfg, nil)
	gw.SetHTTPTimeout(s.llmHTTPTimeout())
	s.cfgMu.RLock()
	harness := s.cfg.Harness
	s.cfgMu.RUnlock()
	gw.SetRetryAttempts(harness.LLMRetryMax)
	gw.SetSimulatePi(harness.SimulatePi)
	gw.SetUsageRecorder(s)
	gw.SetChatDiagnostics(s.llmDetailRecorder)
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
	if err := s.store.AppendLLMCall(saveCtx, rec); err != nil {
		if s.logger != nil {
			s.logger.Warn("record llm call failed", "model", usage.Model, "error", err)
		}
		return
	}
	if s.usageReloads.allow(usage.RunID, time.Now()) {
		s.live.Publish(store.Change{Kind: "usage", ProjectID: usage.ProjectID, TicketID: usage.TicketID, RunID: usage.RunID})
	}
}

// usageReloadInterval is how often one run may tell the usage views to reload.
const usageReloadInterval = 5 * time.Second

// usageReloadLifespan is how long a run keeps its reload slot after its last notice.
const usageReloadLifespan = time.Minute

// usageReloadLimiter rate-limits "usage" notices. Every model call updates the
// usage totals, but a notice per call would make each open page refetch several
// times a second. A run's final total also arrives with its own "run" notice.
type usageReloadLimiter struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func (l *usageReloadLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if last, ok := l.last[key]; ok && now.Sub(last) < usageReloadInterval {
		return false
	}
	for run, last := range l.last {
		if now.Sub(last) >= usageReloadLifespan {
			delete(l.last, run)
		}
	}
	if l.last == nil {
		l.last = make(map[string]time.Time)
	}
	l.last[key] = now
	return true
}

// ModelUsageTotals is calls, input, cached input and output tokens for one slice of usage.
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
	usage, err := s.store.SumLLMUsage(ctx, store.LLMUsageFilter{TicketID: ticketID})
	if err != nil {
		return ModelUsageReport{}, err
	}
	return summarizeModelUsage(usage, ticketID), nil
}

// summarizeModelUsage groups summed usage by model, role and period.
// Usage without a day counts toward the totals only.
func summarizeModelUsage(usage []store.LLMUsage, ticketID string) ModelUsageReport {
	models := map[string]ModelUsageTotals{}
	roles := map[string]ModelUsageTotals{}
	days := map[string]datedUsage{}
	for _, u := range usage {
		model, role := u.Model, u.Role
		if model == "" {
			model = "未命名模型"
		}
		if role == "" {
			role = "unknown"
		}
		part := ModelUsageTotals{Calls: int(u.Calls), TokensIn: int(u.TokensIn), CachedTokensIn: int(u.CachedTokensIn), TokensOut: int(u.TokensOut)}
		addUsage(models, model, part)
		addUsage(roles, role, part)
		if u.Day == "" {
			continue
		}
		day := days[u.Day]
		day.totals = addTotals(day.totals, part)
		if day.models == nil {
			day.models = map[string]ModelUsageTotals{}
		}
		addUsage(day.models, model, part)
		days[u.Day] = day
	}
	report := ModelUsageReport{Models: usageRows(models)}
	report.Days, report.Weeks, report.Months = periodBuckets(days)
	if ticketID == "" {
		report.Roles = usageRows(roles)
	}
	for _, row := range report.Models {
		report.Totals = addTotals(report.Totals, ModelUsageTotals{Calls: row.Calls, TokensIn: row.TokensIn, CachedTokensIn: row.CachedTokensIn, TokensOut: row.TokensOut})
	}
	return report
}

func addUsage(dst map[string]ModelUsageTotals, key string, part ModelUsageTotals) {
	dst[key] = addTotals(dst[key], part)
}

func addTotals(cur, part ModelUsageTotals) ModelUsageTotals {
	cur.Calls += part.Calls
	cur.TokensIn += part.TokensIn
	cur.CachedTokensIn += part.CachedTokensIn
	cur.TokensOut += part.TokensOut
	return cur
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
	dst[key] = addTotals(dst[key], v)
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
