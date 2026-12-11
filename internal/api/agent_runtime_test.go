package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"niuma/internal/auth"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/scheduler"
	"niuma/internal/store"
)

func TestBuildAgentRuntime_Statuses(t *testing.T) {
	now := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	prj := &domain.Project{ID: "prj_1", Key: "ERP", Name: "企业 ERP", Status: "active"}
	other := &domain.Project{ID: "prj_0", Key: "AAA", Name: "", Status: "archived"}
	tickets := []*domain.Ticket{
		{ID: "closed", ProjectID: prj.ID, Number: "ERP-9", Title: "已关闭", Status: domain.TicketStatusClosed, HandlingMode: domain.HandlingModeAI, LastActivityAt: now},
		{ID: "human", ProjectID: prj.ID, Number: "ERP-3", Title: "对账差异", Status: domain.TicketStatusHumanHandling, HandlingMode: domain.HandlingModeHuman, Priority: "P1", LastActivityAt: now},
		{ID: "hitl", ProjectID: prj.ID, Number: "ERP-1", Title: "调拨卡住", Status: domain.TicketStatusWaitingTechAssist, HandlingMode: domain.HandlingModeAI, Priority: "P2", LastActivityAt: now},
		{ID: "info", ProjectID: prj.ID, Number: "ERP-4", Title: "待补充", Status: domain.TicketStatusWaitingInfo, HandlingMode: domain.HandlingModeAI, LastActivityAt: now.Add(-time.Minute)},
		{ID: "live", ProjectID: prj.ID, Number: "ERP-2", Title: "导出失败", Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, Priority: "P2", LastActivityAt: now.Add(-2 * time.Minute)},
		{ID: "stale", ProjectID: prj.ID, Number: "ERP-5", Title: "旧运行已结束", Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, LastActivityAt: now.Add(-3 * time.Minute)},
		{ID: "queued", ProjectID: prj.ID, Number: "ERP-6", Title: "还没开始", Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, LastActivityAt: now.Add(-4 * time.Minute)},
		{ID: "broken", ProjectID: prj.ID, Number: "ERP-7", Title: "运行失败", Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, LastActivityAt: now.Add(-5 * time.Minute)},
	}
	runs := []*domain.AgentRun{
		{ID: "old-running", ProjectID: prj.ID, TicketID: "live", Role: domain.AgentRoleTicket, Status: "running", Model: "old", StartedAt: now.Add(-time.Hour)},
		{ID: "live-run", ProjectID: prj.ID, TicketID: "live", Role: domain.AgentRoleTicket, Status: "running", Model: "deepseek-chat", StartedAt: now},
		{ID: "stale-run", ProjectID: prj.ID, TicketID: "stale", Role: domain.AgentRoleTicket, Status: "completed", Model: "deepseek-chat", StopReason: "yield", StartedAt: now.Add(-time.Minute)},
		{ID: "fail-run", ProjectID: prj.ID, TicketID: "broken", Role: domain.AgentRoleTicket, Status: "failed", StopReason: "model timeout", StartedAt: now},
	}
	jobs := []*domain.KBImportJob{
		{ID: "done", ProjectID: prj.ID, Filename: "old.zip", Status: domain.KBImportStatusCompleted, CreatedAt: now.Add(-time.Hour)},
		{ID: "active", ProjectID: prj.ID, Filename: "kb.zip", Status: domain.KBImportStatusRunning, RunID: "kb-run", Model: "migrator", CreatedAt: now},
	}

	snap := buildAgentRuntime([]*domain.Project{prj, other, nil}, tickets, runs, jobs, nil, now, config.DefaultTicketPoolIdleDays)
	if snap.Summary.Projects != 2 || snap.Summary.Running != 2 || snap.Summary.Queued != 1 || snap.Summary.WaitingHuman != 1 || snap.Summary.WaitingInfo != 1 || snap.Summary.Silenced != 1 || snap.Summary.Failed != 1 {
		t.Fatalf("summary %+v", snap.Summary)
	}
	if snap.Projects[0].ProjectKey != "AAA" || snap.Projects[0].ProjectName != "AAA" || snap.Projects[0].Dispatcher.Status != "idle" {
		t.Fatalf("archived project: %+v", snap.Projects[0])
	}
	erp := snap.Projects[1]
	if len(erp.Channels) != 1 || erp.Channels[0].Kind != "web" || erp.Channels[0].Status != "active" {
		t.Fatalf("channels: %+v", erp.Channels)
	}
	if erp.Dispatcher.Status != "idle" {
		t.Fatalf("dispatcher status %s", erp.Dispatcher.Status)
	}
	byID := map[string]RuntimeNode{}
	for _, node := range erp.Agents {
		byID[node.ID] = node
	}
	if _, ok := byID["closed"]; ok {
		t.Fatal("closed ticket should be omitted")
	}
	if byID["stale"].Status != "idle" || byID["human"].Status != "silenced" || byID["broken"].Status != "failed" {
		t.Fatalf("inactive ticket agents: %+v", byID)
	}
	if byID["live"].Status != "running" || byID["live"].RunID != "live-run" || byID["live"].Model != "deepseek-chat" {
		t.Fatalf("live agent: %+v", byID["live"])
	}
	if byID["queued"].Status != "queued" || byID["hitl"].Status != "waiting_human" || byID["info"].Status != "waiting_info" {
		t.Fatalf("active ticket statuses: queued=%+v hitl=%+v info=%+v", byID["queued"], byID["hitl"], byID["info"])
	}
	if erp.Agents[0].ID != "live" || erp.Agents[1].ID != "queued" {
		t.Fatalf("order: %s then %s", erp.Agents[0].ID, erp.Agents[1].ID)
	}
	kb := byID[prj.ID+":kb_migrator"]
	if kb.Status != "running" || kb.Detail != "kb.zip" || kb.RunID != "kb-run" {
		t.Fatalf("kb node: %+v", kb)
	}
	if byID[prj.ID+":curator"].Status != "idle" || byID[prj.ID+":memory_reflect"].Status != "idle" {
		t.Fatal("support agents have the wrong idle state")
	}

	failedOnly := buildAgentRuntime([]*domain.Project{prj}, nil, nil, []*domain.KBImportJob{
		{ID: "bad", ProjectID: prj.ID, Filename: "bad.zip", Status: domain.KBImportStatusFailed, Error: "boom", CreatedAt: now},
	}, nil, now, config.DefaultTicketPoolIdleDays)
	if failedOnly.Projects[0].Agents[0].Status != "failed" || failedOnly.Summary.Failed != 1 {
		t.Fatalf("failed import: %+v", failedOnly.Projects[0].Agents[0])
	}
}

func TestAgentRuntime_RequiresLoginAndReturnsSnapshot(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	hash, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUser(ctx, &domain.User{ID: "viewer", Username: "viewer", PasswordHash: hash, Role: domain.RoleViewer, Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateProject(ctx, &domain.Project{ID: "prj_1", Key: "ERP", Name: "ERP", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTicket(ctx, &domain.Ticket{
		ID: "t1", ProjectID: "prj_1", Number: "ERP-1", Title: "导出失败",
		Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI,
	}); err != nil {
		t.Fatal(err)
	}
	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, "viewer", "test")
	if err != nil {
		t.Fatal(err)
	}
	handler := NewServer(config.Default(), st, authSvc, nil, nil, nil, slog.Default()).Router()

	anonymous := httptest.NewRequest(http.MethodGet, "/api/v1/agent-runtime", nil)
	anonResp := httptest.NewRecorder()
	handler.ServeHTTP(anonResp, anonymous)
	if anonResp.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status %d", anonResp.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/agent-runtime", nil)
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("status %d body %s", resp.Code, resp.Body)
	}
	var snap AgentRuntimeSnapshot
	if err := json.Unmarshal(resp.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Projects) != 1 || snap.Projects[0].Dispatcher.Status != "idle" || snap.Summary.Queued != 1 {
		t.Fatalf("snapshot %+v", snap)
	}
}

type stubScheduleLookup struct {
	nextRuns map[string]time.Time
	cronRuns map[string]time.Time
}

func (s stubScheduleLookup) NextRun(name string) (time.Time, bool) {
	t, ok := s.nextRuns[name]
	return t, ok
}

func (stubScheduleLookup) CronDue(string, string, time.Time) bool { return false }

func (s stubScheduleLookup) NextCronRun(key, _ string, _ time.Time) (time.Time, bool) {
	t, ok := s.cronRuns[key]
	return t, ok
}

func (stubScheduleLookup) ForgetCron(string) {}

func TestAgentRuntime_EnrichesFactsScheduleImportSummaryAndLiveAction(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	hash, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUser(ctx, &domain.User{ID: "u1", Username: "admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true}); err != nil {
		t.Fatal(err)
	}
	prjCfg := domain.DefaultProjectAgentConfig()
	prjCfg.Curator.Enabled = true
	prjCfg.Curator.LearnFromAutoClosed = true
	prjCfg.Memory.AutoReflectEnabled = true
	if err := st.CreateProject(ctx, &domain.Project{
		ID: "prj_1", Key: "ERP", Name: "企业 ERP", Status: "active", AgentConfig: prjCfg,
	}); err != nil {
		t.Fatal(err)
	}

	for _, account := range []*domain.IMAccount{
		{ID: "ima_dt", ProjectID: "prj_1", Name: "钉钉客服", Platform: domain.IMDingTalk, AppKey: "ding-app", AppSecret: "SUPER_SECRET_SHOULD_NOT_LEAK", Mode: "stream", Enabled: true, PullContext: true, DwsGroupIDs: []string{"cid-1"}},
		{ID: "ima_fs", ProjectID: "prj_1", Name: "飞书客服", Platform: domain.IMFeishu, AppKey: "feishu-app", AppSecret: "SUPER_SECRET_SHOULD_NOT_LEAK", Mode: "http", Enabled: true},
		{ID: "ima_wx", ProjectID: "prj_1", Name: "企微客服", Platform: domain.IMWeCom, AppKey: "wecom-corp", RobotCode: "100001", AppSecret: "SUPER_SECRET_SHOULD_NOT_LEAK", Mode: "http"},
	} {
		if err := st.SaveIMAccount(ctx, account); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC)
	if err := st.CreateTicket(ctx, &domain.Ticket{
		ID: "t_run", ProjectID: "prj_1", Number: "ERP-1", Title: "导出超时",
		Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI,
		SourceChannel: "dingtalk", ConversationType: "group", ReporterName: "张三",
		LastActivityAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAgentRun(ctx, &domain.AgentRun{
		ID: "arun_1", ProjectID: "prj_1", TicketID: "t_run", Role: domain.AgentRoleTicket,
		Model: "deepseek-chat", Status: "running", StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendAgentEvent(ctx, &domain.AgentEvent{
		ID: "aevt_1", RunID: "arun_1", Seq: 1, Type: "llm_request",
		Payload: []byte(`{"step":1}`), CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendAgentEvent(ctx, &domain.AgentEvent{
		ID: "aevt_2", RunID: "arun_1", Seq: 2, Type: "tool_call",
		Payload: []byte(`{"name":"bash","arguments":"{}"}`), CreatedAt: now.Add(time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	doneAt := now.Add(-5 * time.Minute)
	if err := st.CreateKBImportJob(ctx, &domain.KBImportJob{
		ID: "kbi_1", ProjectID: "prj_1", Filename: "faq.zip", ArchiveSize: 20480,
		Status: domain.KBImportStatusCompleted, Actor: "human:admin",
		SourceFiles: []domain.KBImportSourceFile{{Path: "a.md"}, {Path: "b.md"}, {Path: "c.txt"}},
		WrittenDocs: []domain.KBImportWrittenDoc{
			{Op: "created", Path: "faq/a.md", Title: "A"},
			{Op: "updated", Path: "faq/b.md", Title: "B"},
		},
		SkippedItems: []domain.KBImportSkippedItem{{SourcePath: "c.txt", Reason: "empty"}},
		Summary:      "已完成 FAQ 文档迁移",
		Steps:        4,
		CreatedAt:    now.Add(-10 * time.Minute),
		CompletedAt:  &doneAt,
	}); err != nil {
		t.Fatal(err)
	}

	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, "admin", "test")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(config.Default(), st, authSvc, nil, nil, nil, slog.Default())
	nextCurate := now.Add(10 * time.Minute)
	nextReflect := now.Add(24 * time.Hour)
	srv.SetScheduler(stubScheduleLookup{
		nextRuns: map[string]time.Time{"autoclose_answered": nextCurate},
		cronRuns: map[string]time.Time{"prj_1": nextReflect},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/agent-runtime", nil)
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	resp := httptest.NewRecorder()
	srv.Router().ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("status %d body %s", resp.Code, resp.Body)
	}
	if body := resp.Body.String(); json.Valid(resp.Body.Bytes()) && len(body) > 0 {
		if containsSubstr(body, "SUPER_SECRET_SHOULD_NOT_LEAK") {
			t.Fatalf("dingtalk app_secret leaked in runtime response")
		}
	}

	var snap AgentRuntimeSnapshot
	if err := json.Unmarshal(resp.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	prj := snap.Projects[0]

	channels := map[string]RuntimeNode{}
	for _, node := range prj.Channels {
		channels[node.ID] = node
	}
	if len(channels) != 4 {
		t.Fatalf("runtime channels: %+v", channels)
	}
	dt := channels["ima_dt"]
	if dt.Kind != "im" || dt.Status != "standby" || factValue(dt.Facts, "接入模式") != "Stream 长连接" ||
		factValue(dt.Facts, "dws 群上下文") != "已启用（1 个群）" || factValue(dt.Facts, "绑定群聊") != "" {
		t.Fatalf("stream channel: %+v", dt)
	}
	fs := channels["ima_fs"]
	if fs.Kind != "im" || fs.Status != "standby" || factValue(fs.Facts, "平台") != "飞书" || fs.CurrentAction != "等待 HTTP 回调" {
		t.Fatalf("feishu channel: %+v", fs)
	}
	wx := channels["ima_wx"]
	if wx.Kind != "im" || wx.Status != "disabled" || factValue(wx.Facts, "平台") != "企业微信" || factValue(wx.Facts, "绑定群聊") != "" {
		t.Fatalf("wecom channel: %+v", wx)
	}

	byKind := map[string]RuntimeNode{}
	for _, n := range prj.Agents {
		byKind[n.Kind] = n
	}

	// Ticket live action
	tk := byKind["ticket"]
	if tk.CurrentAction != "第 1 步 · 执行沙箱命令 (bash)" {
		t.Fatalf("unexpected ticket current_action: %q", tk.CurrentAction)
	}

	// KB migrator import summary
	kb := byKind["kb_migrator"]
	if factValue(kb.Facts, "导入汇总") != "写入 2 篇（新增 1 / 更新 1）" {
		t.Fatalf("unexpected kb import summary: %+v", kb.Facts)
	}
	if factValue(kb.Facts, "解析统计") != "3 个源文件 · 跳过 1 项" {
		t.Fatalf("unexpected kb parse stats: %+v", kb.Facts)
	}

	// Curator & Memory Reflect schedules
	cur := byKind["curator"]
	if cur.NextRunAt == nil || !cur.NextRunAt.Equal(nextCurate) {
		t.Fatalf("expected curator next_run_at=%v, got %v", nextCurate, cur.NextRunAt)
	}
	ref := byKind["memory_reflect"]
	if ref.NextRunAt == nil || !ref.NextRunAt.Equal(nextReflect) {
		t.Fatalf("expected memory_reflect next_run_at=%v, got %v", nextReflect, ref.NextRunAt)
	}
	if got := factValue(ref.Facts, "执行周期"); got != "Cron 0 3 * * *" {
		t.Fatalf("expected the reflect cron as the period, got %q", got)
	}
}

func TestAgentRuntime_UnparsableReflectCronHasNoNextRun(t *testing.T) {
	prj := &domain.Project{ID: "prj_bad", Key: "BAD"}
	prj.AgentConfig.Memory.AutoReflectEnabled = true
	prj.AgentConfig.Memory.ReflectCron = "every day at three"
	view := ProjectAgentRuntime{Agents: []RuntimeNode{buildMemoryReflectNode(prj, nil)}}

	enrichModelAndSchedule(&view, prj, config.LLMConfig{}, scheduler.New(nil))

	node := view.Agents[0]
	if node.NextRunAt != nil {
		t.Fatalf("unparsable cron reported a next run: %v", node.NextRunAt)
	}
	if factValue(node.Facts, "执行周期") != "Cron every day at three" || factTone(node.Facts, "执行周期") != "warning" {
		t.Fatalf("expected the invalid cron flagged as a warning, got %+v", node.Facts)
	}
	if !containsSubstr(node.ScheduleHint, "无效") {
		t.Fatalf("expected the hint to call out the invalid cron, got %q", node.ScheduleHint)
	}
}

func factValue(facts []RuntimeFact, label string) string {
	for _, f := range facts {
		if f.Label == label {
			return f.Value
		}
	}
	return ""
}

func factTone(facts []RuntimeFact, label string) string {
	for _, f := range facts {
		if f.Label == label {
			return f.Tone
		}
	}
	return ""
}

func containsSubstr(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestRuntimeWork_OverlappingMemoryReflection(t *testing.T) {
	st := store.NewMemoryStore()
	s := &Server{store: st, logger: slog.Default()}
	ctx := t.Context()
	prj := &domain.Project{ID: "p", Key: "TEST"}
	_, finishFirst := s.trackRuntimeWork(ctx, prj.ID, "", domain.AgentRoleMemoryReflect, "model", "memory.reflect")
	_, finishSecond := s.trackRuntimeWork(ctx, prj.ID, "", domain.AgentRoleMemoryReflect, "model", "memory.reflect")
	finishSecond(nil)

	runs, err := st.ListAgentRuns(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if node := buildMemoryReflectNode(prj, runs); node.Status != "running" {
		t.Fatalf("reflection still running, got %+v", node)
	}
	finishFirst(nil)
	runs, err = st.ListAgentRuns(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if node := buildMemoryReflectNode(prj, runs); node.Status != "idle" {
		t.Fatalf("reflection finished, got %+v", node)
	}
}

func TestBuildAgentRuntime_FiltersStaleTickets(t *testing.T) {
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	prj := &domain.Project{ID: "prj_1", Key: "ERP", Name: "ERP", Status: "active"}
	endedRecent := now.Add(-12 * time.Hour)
	tickets := []*domain.Ticket{
		{
			ID: "closed-plain", ProjectID: prj.ID, Number: "ERP-1", Title: "已关闭",
			Status: domain.TicketStatusClosed, HandlingMode: domain.HandlingModeAI, LastActivityAt: now,
		},
		{
			ID: "closed-resolved", ProjectID: prj.ID, Number: "ERP-2", Title: "已解决",
			Status: domain.TicketStatusClosed, Resolution: "resolved", HandlingMode: domain.HandlingModeAI, LastActivityAt: now,
		},
		{
			ID: "stale-answered", ProjectID: prj.ID, Number: "ERP-3", Title: "超过3天未更新已答复",
			Status: domain.TicketStatusAnswered, HandlingMode: domain.HandlingModeAI, LastActivityAt: now.Add(-(3*24*time.Hour + time.Minute)),
		},
		{
			ID: "stale-investigating", ProjectID: prj.ID, Number: "ERP-4", Title: "超过3天未更新排查中",
			Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, LastActivityAt: now.Add(-4 * 24 * time.Hour),
		},
		{
			ID: "stale-waiting-info", ProjectID: prj.ID, Number: "ERP-5", Title: "超过3天未更新待补充",
			Status: domain.TicketStatusWaitingInfo, HandlingMode: domain.HandlingModeAI, LastActivityAt: now.Add(-5 * 24 * time.Hour),
		},
		{
			ID: "stale-confirmed", ProjectID: prj.ID, Number: "ERP-6", Title: "超过3天未更新已确认缺陷",
			Status: domain.TicketStatusConfirmedIssue, HandlingMode: domain.HandlingModeAI, LastActivityAt: now.Add(-6 * 24 * time.Hour),
		},
		{
			ID: "boundary-3d", ProjectID: prj.ID, Number: "ERP-7", Title: "刚好3天仍在池中",
			Status: domain.TicketStatusAnswered, HandlingMode: domain.HandlingModeAI, LastActivityAt: now.Add(-3 * 24 * time.Hour),
		},
		{
			ID: "updated-at-recent", ProjectID: prj.ID, Number: "ERP-8", Title: "仅UpdatedAt较新",
			Status: domain.TicketStatusWaitingInfo, HandlingMode: domain.HandlingModeAI,
			LastActivityAt: now.Add(-10 * 24 * time.Hour), UpdatedAt: now.Add(-2 * 24 * time.Hour),
		},
		{
			ID: "run-ended-recent", ProjectID: prj.ID, Number: "ERP-9", Title: "最近刚结束运行",
			Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI,
			LastActivityAt: now.Add(-10 * 24 * time.Hour), UpdatedAt: now.Add(-10 * 24 * time.Hour),
		},
		{
			ID: "stale-still-running", ProjectID: prj.ID, Number: "ERP-10", Title: "超期但仍在运行",
			Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI,
			LastActivityAt: now.Add(-10 * 24 * time.Hour), UpdatedAt: now.Add(-10 * 24 * time.Hour),
		},
	}
	runs := []*domain.AgentRun{
		{
			ID: "run-recent", ProjectID: prj.ID, TicketID: "run-ended-recent", Role: domain.AgentRoleTicket,
			Status: "completed", StartedAt: now.Add(-13 * time.Hour), EndedAt: &endedRecent,
		},
		{
			ID: "run-live", ProjectID: prj.ID, TicketID: "stale-still-running", Role: domain.AgentRoleTicket,
			Status: "running", StartedAt: now.Add(-10 * 24 * time.Hour),
		},
	}

	snap := buildAgentRuntime([]*domain.Project{prj}, tickets, runs, nil, nil, now, 3)
	if snap.TicketPoolIdleDays != 3 {
		t.Fatalf("TicketPoolIdleDays = %d, want 3", snap.TicketPoolIdleDays)
	}
	if snap.Summary.Running != 1 || snap.Summary.WaitingInfo != 1 || snap.Summary.Queued != 0 {
		t.Fatalf("summary should omit stale/closed tickets: %+v", snap.Summary)
	}

	gotTickets := map[string]bool{}
	for _, node := range snap.Projects[0].Agents {
		if node.Kind == "ticket" {
			gotTickets[node.ID] = true
		}
	}
	for _, wantIn := range []string{"boundary-3d", "updated-at-recent", "run-ended-recent", "stale-still-running"} {
		if !gotTickets[wantIn] {
			t.Fatalf("ticket %s should stay in pool, got %+v", wantIn, gotTickets)
		}
	}
	for _, wantOut := range []string{"closed-plain", "closed-resolved", "stale-answered", "stale-investigating", "stale-waiting-info", "stale-confirmed"} {
		if gotTickets[wantOut] {
			t.Fatalf("ticket %s should be filtered out, got %+v", wantOut, gotTickets)
		}
	}
}

func TestAgentRuntime_AppliesSystemTicketPoolIdleDays(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	hash, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUser(ctx, &domain.User{
		ID: "admin", Username: "admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateProject(ctx, &domain.Project{ID: "prj_1", Key: "ERP", Name: "ERP", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.CreateTicket(ctx, &domain.Ticket{
		ID: "t_recent", ProjectID: "prj_1", Number: "ERP-1", Title: "2天前更新",
		Status: domain.TicketStatusAnswered, HandlingMode: domain.HandlingModeAI,
		LastActivityAt: now.Add(-48 * time.Hour), CreatedAt: now.Add(-48 * time.Hour), UpdatedAt: now.Add(-48 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTicket(ctx, &domain.Ticket{
		ID: "t_old", ProjectID: "prj_1", Number: "ERP-2", Title: "5天前更新",
		Status: domain.TicketStatusAnswered, HandlingMode: domain.HandlingModeAI,
		LastActivityAt: now.Add(-5 * 24 * time.Hour), CreatedAt: now.Add(-5 * 24 * time.Hour), UpdatedAt: now.Add(-5 * 24 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, "admin", "test")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(cfg, st, authSvc, nil, nil, nil, slog.Default())
	handler := srv.Router()

	getRuntime := func() AgentRuntimeSnapshot {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/agent-runtime", nil)
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/agent-runtime status=%d body=%s", resp.Code, resp.Body.String())
		}
		var snap AgentRuntimeSnapshot
		if err := json.Unmarshal(resp.Body.Bytes(), &snap); err != nil {
			t.Fatal(err)
		}
		return snap
	}

	ticketIDs := func(snap AgentRuntimeSnapshot) []string {
		var ids []string
		for _, n := range snap.Projects[0].Agents {
			if n.Kind == "ticket" {
				ids = append(ids, n.ID)
			}
		}
		return ids
	}

	// Default 3 days: t_recent stays, t_old is filtered.
	snap := getRuntime()
	if snap.TicketPoolIdleDays != 3 {
		t.Fatalf("default TicketPoolIdleDays = %d, want 3", snap.TicketPoolIdleDays)
	}
	if ids := ticketIDs(snap); len(ids) != 1 || ids[0] != "t_recent" {
		t.Fatalf("default pool = %v, want [t_recent]", ids)
	}

	// Update retention with ticket_pool_idle_days=1; also check unset falls back to previous/default.
	putReq := httptest.NewRequest(http.MethodPut, "/api/v1/system/config", strings.NewReader(`{"retention":{"agent_events_days":90,"ticket_pool_idle_days":1}}`))
	putReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	putResp := httptest.NewRecorder()
	handler.ServeHTTP(putResp, putReq)
	if putResp.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/system/config status=%d body=%s", putResp.Code, putResp.Body.String())
	}

	snap = getRuntime()
	if snap.TicketPoolIdleDays != 1 {
		t.Fatalf("updated TicketPoolIdleDays = %d, want 1", snap.TicketPoolIdleDays)
	}
	if ids := ticketIDs(snap); len(ids) != 0 {
		t.Fatalf("1-day pool = %v, want empty", ids)
	}

	// Reset restores default 3 days.
	resetReq := httptest.NewRequest(http.MethodPost, "/api/v1/system/config/reset", nil)
	resetReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	resetResp := httptest.NewRecorder()
	handler.ServeHTTP(resetResp, resetReq)
	if resetResp.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/system/config/reset status=%d body=%s", resetResp.Code, resetResp.Body.String())
	}

	snap = getRuntime()
	if snap.TicketPoolIdleDays != 3 {
		t.Fatalf("reset TicketPoolIdleDays = %d, want 3", snap.TicketPoolIdleDays)
	}
	if ids := ticketIDs(snap); len(ids) != 1 || ids[0] != "t_recent" {
		t.Fatalf("reset pool = %v, want [t_recent]", ids)
	}

	// Verify persisted config reloads cleanly and keeps ticket_pool_idle_days fallback when omitted.
	reloaded := config.Default()
	if err := config.ApplyRuntimeConfig(cfg.Storage.DataDir, reloaded); err != nil {
		t.Fatalf("ApplyRuntimeConfig: %v", err)
	}
	if reloaded.Retention.TicketPoolIdleDays != 3 {
		t.Fatalf("reloaded TicketPoolIdleDays = %d, want 3", reloaded.Retention.TicketPoolIdleDays)
	}
}
