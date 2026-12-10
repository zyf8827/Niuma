package ticketagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"niuma/internal/domain"
	"niuma/internal/harness/tool"
	"niuma/internal/store"
)

type historyHit struct {
	Number       string `json:"number"`
	Title        string `json:"title"`
	Summary      string `json:"summary"`
	Conclusion   string `json:"conclusion"`
	FixedVersion string `json:"fixed_version"`
}

type recordingStore struct {
	store.Store
	filter store.TicketFilter
	calls  int
}

func (r *recordingStore) ListTickets(ctx context.Context, f store.TicketFilter) ([]*domain.Ticket, error) {
	r.calls++
	r.filter = f
	return r.Store.ListTickets(ctx, f)
}

type failListStore struct{ store.Store }

func (failListStore) ListTickets(context.Context, store.TicketFilter) ([]*domain.Ticket, error) {
	return nil, errors.New("list should not run")
}

type errListStore struct{ store.Store }

func (errListStore) ListTickets(context.Context, store.TicketFilter) ([]*domain.Ticket, error) {
	return nil, errors.New("dial postgres://user:SECRET_DSN@db/niuma")
}

func TestTicketSearch_RejectsEmptyQuery(t *testing.T) {
	search := &ticketSearchTool{store: failListStore{}, projectID: "p1", ticketID: "current"}
	for _, args := range []string{`{"query":""}`, `{"query":" \n\t "}`, `{}`} {
		_, err := search.Run(context.Background(), json.RawMessage(args), nil)
		if err == nil || err.Error() != "检索关键词须为 1 至 200 个字符" {
			t.Fatalf("args %s err=%v", args, err)
		}
	}
	_, err := search.Run(context.Background(), json.RawMessage(`not-json`), nil)
	if err == nil || err.Error() != "历史工单检索参数无效" {
		t.Fatalf("invalid json err=%v", err)
	}
}

func TestTicketSearch_RejectsLongQuery(t *testing.T) {
	search := &ticketSearchTool{store: store.NewMemoryStore(), projectID: "p1", ticketID: "current"}
	hits := searchHits(t, search, mustArgs(t, strings.Repeat("界", 200), nil))
	if len(hits) != 0 {
		t.Fatalf("200-rune query hits=%+v", hits)
	}
	_, err := search.Run(context.Background(), json.RawMessage(mustArgs(t, strings.Repeat("界", 201), nil)), nil)
	if err == nil || err.Error() != "检索关键词须为 1 至 200 个字符" {
		t.Fatalf("201-rune query err=%v", err)
	}
}

func TestTicketSearch_RejectsMissingProject(t *testing.T) {
	search := &ticketSearchTool{store: failListStore{}, projectID: "", ticketID: "current"}
	_, err := search.Run(context.Background(), json.RawMessage(`{"query":"锁"}`), nil)
	if err == nil || err.Error() != "缺少当前项目" {
		t.Fatalf("missing project err=%v", err)
	}
}

func TestTicketSearch_SkipsOtherProjects(t *testing.T) {
	st := store.NewMemoryStore()
	rec := &recordingStore{Store: st}
	search := &ticketSearchTool{store: rec, projectID: "p1", ticketID: "current"}
	putTicket(t, st, &domain.Ticket{ID: "mine", ProjectID: "p1", Number: "ERP-2", Title: "库存锁定超时", Status: domain.TicketStatusClosed})
	putTicket(t, st, &domain.Ticket{ID: "other", ProjectID: "p2", Number: "OTHER-2", Title: "库存锁定超时", Status: domain.TicketStatusClosed, HumanConclusionMD: "其他项目的结论"})

	hits := searchHits(t, search, `{"query":"库存锁定"}`)
	if !sameStrings(hitNumbers(hits), []string{"ERP-2"}) {
		t.Fatalf("hits=%+v", hits)
	}
	if rec.calls != 1 || rec.filter.ProjectID != "p1" || rec.filter.Status != domain.TicketStatusClosed || rec.filter.Query != "" || rec.filter.HandlingMode != "" || rec.filter.IssueKind != "" {
		t.Fatalf("list filter=%+v calls=%d", rec.filter, rec.calls)
	}
}

func TestTicketSearch_SkipsTicketsThatAreNotClosed(t *testing.T) {
	st := store.NewMemoryStore()
	search := &ticketSearchTool{store: st, projectID: "p1", ticketID: "current"}
	open := []domain.TicketStatus{
		domain.TicketStatusInvestigating,
		domain.TicketStatusWaitingInfo,
		domain.TicketStatusWaitingTechAssist,
		domain.TicketStatusConfirmedIssue,
		domain.TicketStatusAnswered,
		domain.TicketStatusEscalated,
		domain.TicketStatusHumanHandling,
	}
	for i, status := range open {
		putTicket(t, st, &domain.Ticket{
			ID: fmt.Sprintf("open-%d", i), ProjectID: "p1", Number: fmt.Sprintf("OPEN-%d", i),
			Title: "库存锁定超时", Status: status, HumanConclusionMD: "未关闭结论 " + string(status),
		})
	}
	putTicket(t, st, &domain.Ticket{
		ID: "closed", ProjectID: "p1", Number: "ERP-9", Title: "库存锁定超时",
		Status: domain.TicketStatusClosed, HumanConclusionMD: "已关闭结论",
	})

	hits := searchHits(t, search, `{"query":"库存锁定"}`)
	if len(hits) != 1 || hits[0].Number != "ERP-9" || hits[0].Conclusion != "已关闭结论" {
		t.Fatalf("hits=%+v", hits)
	}
}

func TestTicketSearch_SkipsCurrentTicket(t *testing.T) {
	st := store.NewMemoryStore()
	search := &ticketSearchTool{store: st, projectID: "p1", ticketID: "current"}
	putTicket(t, st, &domain.Ticket{
		ID: "current", ProjectID: "p1", Number: "ERP-1", Title: "库存锁定超时",
		Status: domain.TicketStatusClosed, HumanConclusionMD: "当前工单结论",
	})
	putTicket(t, st, &domain.Ticket{
		ID: "older", ProjectID: "p1", Number: "ERP-8", Title: "库存锁定超时",
		Status: domain.TicketStatusClosed, HumanConclusionMD: "历史结论",
	})

	raw := searchRaw(t, search, `{"query":"库存锁定"}`)
	hits := decodeHits(t, raw)
	if len(hits) != 1 || hits[0].Number != "ERP-8" || hits[0].Conclusion != "历史结论" || strings.Contains(raw, "当前工单结论") {
		t.Fatalf("raw=%s", raw)
	}
}

func TestTicketSearch_MatchesLiteralKeyword(t *testing.T) {
	st := store.NewMemoryStore()
	search := &ticketSearchTool{store: st, projectID: "p1", ticketID: "current"}
	putTicket(t, st, &domain.Ticket{
		ID: "dot", ProjectID: "p1", Number: "ERP-1", Title: "lock.timeout", FixedVersion: "v2.5.0",
		Status: domain.TicketStatusClosed, UpdatedAt: time.Date(2024, 1, 3, 0, 0, 0, 0, time.UTC),
	})
	putTicket(t, st, &domain.Ticket{
		ID: "pct", ProjectID: "p1", Number: "ERP-2", Title: "100% 完成", Summary: "oom spike",
		Status: domain.TicketStatusClosed, UpdatedAt: time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC),
	})
	putTicket(t, st, &domain.Ticket{
		ID: "wild", ProjectID: "p1", Number: "ERP-3", Title: "lockX",
		Status: domain.TicketStatusClosed, UpdatedAt: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	putTicket(t, st, &domain.Ticket{
		ID: "split", ProjectID: "p1", Number: "ERP-4", Title: "跨字段甲", Summary: "跨字段乙",
		Status: domain.TicketStatusClosed,
	})

	if got := hitNumbers(searchHits(t, search, mustArgs(t, "lock.", nil))); !sameStrings(got, []string{"ERP-1"}) {
		t.Fatalf("dot query hits=%v", got)
	}
	if got := hitNumbers(searchHits(t, search, mustArgs(t, "100%", nil))); !sameStrings(got, []string{"ERP-2"}) {
		t.Fatalf("percent query hits=%v", got)
	}
	if got := hitNumbers(searchHits(t, search, mustArgs(t, "lock%", nil))); len(got) != 0 {
		t.Fatalf("wildcard query hits=%v", got)
	}
	if got := hitNumbers(searchHits(t, search, mustArgs(t, "OOM", nil))); !sameStrings(got, []string{"ERP-2"}) {
		t.Fatalf("case query hits=%v", got)
	}
	if got := hitNumbers(searchHits(t, search, mustArgs(t, "v2.5.0", nil))); !sameStrings(got, []string{"ERP-1"}) {
		t.Fatalf("version query hits=%v", got)
	}
	if got := hitNumbers(searchHits(t, search, mustArgs(t, "甲\n跨字段乙", nil))); len(got) != 0 {
		t.Fatalf("cross-field query hits=%v", got)
	}
	if got := hitNumbers(searchHits(t, search, mustArgs(t, "跨字段乙", nil))); !sameStrings(got, []string{"ERP-4"}) {
		t.Fatalf("summary query hits=%v", got)
	}
}

func TestTicketSearch_PrefersHumanConclusion(t *testing.T) {
	st := store.NewMemoryStore()
	search := &ticketSearchTool{store: st, projectID: "p1", ticketID: "current"}
	putTicket(t, st, &domain.Ticket{
		ID: "both", ProjectID: "p1", Number: "ERP-1", Title: "导出缓慢", Status: domain.TicketStatusClosed,
		HumanConclusionMD: "请把客户端升到 2.3.1",
		AIConclusion: &domain.Conclusion{
			Summary: "连接池耗尽", RootCause: "SECRET_ROOT", SolutionTech: "SECRET_SOLUTION",
		},
		UpdatedAt: time.Date(2024, 2, 2, 0, 0, 0, 0, time.UTC),
	})
	putTicket(t, st, &domain.Ticket{
		ID: "ai-only", ProjectID: "p1", Number: "ERP-2", Title: "导出缓慢", Status: domain.TicketStatusClosed,
		HumanConclusionMD: "  \n",
		AIConclusion:      &domain.Conclusion{Summary: "  磁盘打满  ", RootCause: "SECRET_ROOT_AI"},
		UpdatedAt:         time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC),
	})

	raw := searchRaw(t, search, mustArgs(t, "连接池", nil))
	hits := decodeHits(t, raw)
	if len(hits) != 1 || hits[0].Number != "ERP-1" || hits[0].Conclusion != "请把客户端升到 2.3.1" {
		t.Fatalf("human preference raw=%s", raw)
	}
	if strings.Contains(raw, "连接池耗尽") || strings.Contains(raw, "SECRET_ROOT") || strings.Contains(raw, "SECRET_SOLUTION") {
		t.Fatalf("ai detail leaked: %s", raw)
	}

	fallback := searchRaw(t, search, mustArgs(t, "磁盘打满", nil))
	got := decodeHits(t, fallback)
	if len(got) != 1 || got[0].Number != "ERP-2" || got[0].Conclusion != "磁盘打满" || strings.Contains(fallback, "SECRET_ROOT_AI") {
		t.Fatalf("ai fallback raw=%s", fallback)
	}
}

func TestTicketSearch_HidesPrivateMaterial(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	search := &ticketSearchTool{store: st, projectID: "p1", ticketID: "current"}
	putTicket(t, st, &domain.Ticket{
		ID: "old", ProjectID: "p1", Number: "ERP-8", Title: "库存锁定超时", Summary: "夜间批处理变慢",
		Status: domain.TicketStatusClosed, ReporterName: "SECRET_REPORTER 13800138000",
		HumanConclusionMD: "已调大锁等待", FixedVersion: "v2.5.0", Resolution: "SECRET_RESOLUTION",
		TechAssistPrompt: "SECRET_TECH_ASSIST",
		AIConclusion: &domain.Conclusion{
			Summary: "SECRET_AI_SUMMARY", RootCause: "SECRET_ROOT_CAUSE", SolutionTech: "SECRET_SOLUTION",
			UserAdvice: "SECRET_USER_ADVICE", Evidence: []domain.Evidence{{Type: "log", Excerpt: "SECRET_EVIDENCE"}},
		},
		RepoSnapshots: []domain.RepoSnapshot{{RepoName: "order", CommitSHA: "SECRET_COMMIT"}},
	})
	if err := st.CreateAgentRun(ctx, &domain.AgentRun{
		ID: "arun_secret", ProjectID: "p1", TicketID: "old", Role: domain.AgentRoleTicket,
		Trigger: "SECRET_RUN_TRIGGER", Status: "completed", StartedAt: time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("create run: %v", err)
	}
	if err := st.AppendAgentEvent(ctx, &domain.AgentEvent{
		ID: "aevt_secret", RunID: "arun_secret", Seq: 1, Type: "tool_result",
		Payload: json.RawMessage(`{"output":"SECRET_RUN_BODY"}`), CreatedAt: time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("append event: %v", err)
	}

	raw := searchRaw(t, search, `{"query":"库存锁定"}`)
	hits := decodeHits(t, raw)
	if len(hits) != 1 || hits[0].Number != "ERP-8" || hits[0].Title != "库存锁定超时" || hits[0].Summary != "夜间批处理变慢" || hits[0].Conclusion != "已调大锁等待" || hits[0].FixedVersion != "v2.5.0" {
		t.Fatalf("hit=%+v", hits)
	}
	for _, secret := range []string{
		"SECRET_REPORTER", "13800138000", "SECRET_RESOLUTION", "SECRET_TECH_ASSIST", "SECRET_AI_SUMMARY",
		"SECRET_ROOT_CAUSE", "SECRET_SOLUTION", "SECRET_USER_ADVICE", "SECRET_EVIDENCE", "SECRET_COMMIT",
		"SECRET_RUN_TRIGGER", "SECRET_RUN_BODY",
	} {
		if strings.Contains(raw, secret) {
			t.Fatalf("leaked %s in %s", secret, raw)
		}
	}
	aiRaw := searchRaw(t, search, mustArgs(t, "SECRET_AI_SUMMARY", nil))
	aiHits := decodeHits(t, aiRaw)
	if len(aiHits) != 1 || aiHits[0].Conclusion != "已调大锁等待" || strings.Contains(aiRaw, "SECRET_AI_SUMMARY") {
		t.Fatalf("ai summary search raw=%s", aiRaw)
	}
	for _, query := range []string{"13800138000", "SECRET_ROOT_CAUSE", "SECRET_RUN_BODY", "SECRET_TECH_ASSIST", "SECRET_USER_ADVICE", "SECRET_COMMIT"} {
		if got := searchHits(t, search, mustArgs(t, query, nil)); len(got) != 0 {
			t.Fatalf("query %s returned %+v", query, got)
		}
	}
	events, err := st.ListTicketEvents(ctx, "old")
	if err != nil || len(events) != 0 {
		t.Fatalf("search wrote events: %v len=%d", err, len(events))
	}
}

func TestTicketSearch_HidesStoreFailure(t *testing.T) {
	search := &ticketSearchTool{store: errListStore{}, projectID: "p1", ticketID: "current"}
	_, err := search.Run(context.Background(), json.RawMessage(`{"query":"锁"}`), nil)
	if err == nil || err.Error() != "无法读取历史工单" {
		t.Fatalf("store error leaked: %v", err)
	}
}

func TestTicketSearch_CapsHitsAndFields(t *testing.T) {
	st := store.NewMemoryStore()
	search := &ticketSearchTool{store: st, projectID: "p1", ticketID: "current"}
	base := time.Date(2024, 4, 1, 0, 0, 0, 0, time.UTC)
	newestFirst := make([]string, 0, 12)
	for i := 11; i >= 0; i-- {
		newestFirst = append(newestFirst, fmt.Sprintf("ERP-%02d", i))
	}
	for i := 0; i < 12; i++ {
		putTicket(t, st, &domain.Ticket{
			ID: fmt.Sprintf("t%02d", i), ProjectID: "p1", Number: fmt.Sprintf("ERP-%02d", i),
			Title: "边界样例", Status: domain.TicketStatusClosed,
			CreatedAt: base, UpdatedAt: base.Add(time.Duration(i) * time.Minute),
		})
	}
	putTicket(t, st, &domain.Ticket{
		ID: "long", ProjectID: "p1", Number: strings.Repeat("N", 100), Title: strings.Repeat("题", 200),
		Summary: strings.Repeat("摘", 400), HumanConclusionMD: strings.Repeat("结", 500), FixedVersion: strings.Repeat("v", 120),
		Status: domain.TicketStatusClosed, UpdatedAt: base.Add(time.Hour),
	})
	putTicket(t, st, &domain.Ticket{
		ID: "exact", ProjectID: "p1", Number: "ERP-EXACT", Title: strings.Repeat("标", 160),
		Status: domain.TicketStatusClosed,
	})

	if got := hitNumbers(searchHits(t, search, `{"query":"边界样例"}`)); !sameStrings(got, newestFirst[:5]) {
		t.Fatalf("default hits=%v", got)
	}
	one := 1
	if got := hitNumbers(searchHits(t, search, mustArgs(t, "边界样例", &one))); !sameStrings(got, newestFirst[:1]) {
		t.Fatalf("top_k 1 hits=%v", got)
	}
	ten := 10
	if got := hitNumbers(searchHits(t, search, mustArgs(t, "边界样例", &ten))); !sameStrings(got, newestFirst[:10]) {
		t.Fatalf("top_k 10 hits=%v", got)
	}
	eleven := 11
	if got := hitNumbers(searchHits(t, search, mustArgs(t, "边界样例", &eleven))); !sameStrings(got, newestFirst[:10]) {
		t.Fatalf("top_k 11 hits=%v", got)
	}
	negative := -3
	if got := hitNumbers(searchHits(t, search, mustArgs(t, "边界样例", &negative))); !sameStrings(got, newestFirst[:5]) {
		t.Fatalf("negative top_k hits=%v", got)
	}

	longHits := searchHits(t, search, `{"query":"题题"}`)
	if len(longHits) != 1 {
		t.Fatalf("long hits=%+v", longHits)
	}
	assertCut(t, "number", longHits[0].Number, 80, strings.Repeat("N", 100))
	assertCut(t, "title", longHits[0].Title, 160, strings.Repeat("题", 200))
	assertCut(t, "summary", longHits[0].Summary, 280, strings.Repeat("摘", 400))
	assertCut(t, "conclusion", longHits[0].Conclusion, 320, strings.Repeat("结", 500))
	assertCut(t, "fixed", longHits[0].FixedVersion, 80, strings.Repeat("v", 120))

	exact := searchHits(t, search, `{"query":"标标"}`)
	if len(exact) != 1 || exact[0].Title != strings.Repeat("标", 160) {
		t.Fatalf("exact title=%q", exact)
	}
}

func TestBuildToolset_RegistersTicketSearch(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	now := time.Date(2024, 5, 1, 0, 0, 0, 0, time.UTC)
	prj := &domain.Project{ID: "p1", Key: "ERP", Name: "ERP", CreatedAt: now, UpdatedAt: now}
	putTicket(t, st, &domain.Ticket{ID: "current", ProjectID: "p1", Number: "ERP-1", Title: "当前", Status: domain.TicketStatusInvestigating, CreatedAt: now, UpdatedAt: now})
	putTicket(t, st, &domain.Ticket{
		ID: "old", ProjectID: "p1", Number: "ERP-9", Title: "历史锁超时", Status: domain.TicketStatusClosed,
		HumanConclusionMD: "已调大锁超时", CreatedAt: now, UpdatedAt: now,
	})
	before, err := st.GetTicket(ctx, "old")
	if err != nil {
		t.Fatalf("get ticket: %v", err)
	}

	orch := NewOrchestrator(st, nil, nil, nil)
	if prompt := orch.BuildSystemPrompt(prj); !strings.Contains(prompt, "历史工单检索只提供线索，不能当作证据") {
		t.Fatalf("prompt missing clue rule: %s", prompt)
	}
	reg := orch.BuildToolset(prj, &domain.Ticket{ID: "current", ProjectID: "p1"})
	want := []string{"kb_search", "kb_read", "ticket_search", "ticket_note", "report_finding", "update_summary", "request_info", "request_tech_assist", "submit_conclusion", "request_escalation", "dismiss_unrelated_supplement"}
	defs := reg.Definitions()
	if len(defs) != len(want) {
		t.Fatalf("definitions=%d", len(defs))
	}
	for i, name := range want {
		if defs[i].Function.Name != name {
			t.Fatalf("tool[%d]=%s want %s", i, defs[i].Function.Name, name)
		}
	}
	registered, ok := reg.Get("ticket_search")
	if !ok || registered.Permission() != tool.PermReadOnly || registered.Yields() {
		t.Fatalf("ticket_search ok=%v tool=%v", ok, registered)
	}
	var schema map[string]any
	if err := json.Unmarshal(registered.Schema(), &schema); err != nil {
		t.Fatalf("schema: %v", err)
	}

	blocked, err := reg.Execute(ctx, "ticket_search", json.RawMessage(`{"query":" "}`), nil)
	if err != nil || !blocked.IsError || !strings.Contains(blocked.Output, "1 至 200") {
		t.Fatalf("empty query via registry: %+v err=%v", blocked, err)
	}
	res, err := reg.Execute(ctx, "ticket_search", json.RawMessage(`{"query":"锁超时"}`), nil)
	if err != nil || res.IsError || res.Yields || !strings.Contains(res.Output, "ERP-9") || strings.Contains(res.Output, "ERP-1") {
		t.Fatalf("search via registry: %+v err=%v", res, err)
	}
	after, err := st.GetTicket(ctx, "old")
	if err != nil || after.Revision != before.Revision || after.HumanConclusionMD != before.HumanConclusionMD {
		t.Fatalf("ticket mutated: before=%d after=%d err=%v", before.Revision, after.Revision, err)
	}
}

func putTicket(t *testing.T, st store.Store, tk *domain.Ticket) {
	t.Helper()
	if tk.HandlingMode == "" {
		tk.HandlingMode = domain.HandlingModeAI
	}
	if tk.CreatedAt.IsZero() {
		tk.CreatedAt = time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)
	}
	if tk.UpdatedAt.IsZero() {
		tk.UpdatedAt = tk.CreatedAt
	}
	if err := st.CreateTicket(context.Background(), tk); err != nil {
		t.Fatalf("create ticket %s: %v", tk.ID, err)
	}
}

func mustArgs(t *testing.T, query string, topK *int) string {
	t.Helper()
	body := map[string]any{"query": query}
	if topK != nil {
		body["top_k"] = *topK
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("args: %v", err)
	}
	return string(raw)
}

func searchRaw(t *testing.T, search *ticketSearchTool, args string) string {
	t.Helper()
	res, err := search.Run(context.Background(), json.RawMessage(args), nil)
	if err != nil {
		t.Fatalf("ticket_search %s: %v", args, err)
	}
	if res.IsError || res.Yields {
		t.Fatalf("ticket_search %s: %+v", args, res)
	}
	return res.Output
}

func searchHits(t *testing.T, search *ticketSearchTool, args string) []historyHit {
	t.Helper()
	return decodeHits(t, searchRaw(t, search, args))
}

func decodeHits(t *testing.T, raw string) []historyHit {
	t.Helper()
	var hits []historyHit
	if err := json.Unmarshal([]byte(raw), &hits); err != nil {
		t.Fatalf("decode: %v body=%s", err, raw)
	}
	return hits
}

func hitNumbers(hits []historyHit) []string {
	out := make([]string, len(hits))
	for i, hit := range hits {
		out[i] = hit.Number
	}
	return out
}

func sameStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func assertCut(t *testing.T, name, got string, max int, full string) {
	t.Helper()
	if utf8.RuneCountInString(got) != max || !strings.HasSuffix(got, "…") {
		t.Fatalf("%s runes=%d value=%q", name, utf8.RuneCountInString(got), got)
	}
	body := strings.TrimSuffix(got, "…")
	if utf8.RuneCountInString(body) != max-1 || !strings.HasPrefix(full, body) {
		t.Fatalf("%s body=%q", name, body)
	}
}
