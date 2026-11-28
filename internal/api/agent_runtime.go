package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"mendora/internal/channel/dingtalk"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/harness/llm"
	"mendora/internal/store"
)

// AgentRuntimeSnapshot is the operator view of channels and agents.
// Status values are stable codes; the web UI supplies the Chinese labels.
type AgentRuntimeSnapshot struct {
	Summary  AgentRuntimeSummary   `json:"summary"`
	Projects []ProjectAgentRuntime `json:"projects"`
}

type AgentRuntimeSummary struct {
	Projects     int `json:"projects"`
	Running      int `json:"running"`
	Queued       int `json:"queued"`
	WaitingHuman int `json:"waiting_human"`
	WaitingInfo  int `json:"waiting_info"`
	Silenced     int `json:"silenced"`
	Failed       int `json:"failed"`
}

type ProjectAgentRuntime struct {
	ProjectID     string        `json:"project_id"`
	ProjectKey    string        `json:"project_key"`
	ProjectName   string        `json:"project_name"`
	ProjectStatus string        `json:"project_status"`
	Channels      []RuntimeNode `json:"channels"`
	Dispatcher    RuntimeNode   `json:"dispatcher"`
	QA            RuntimeNode   `json:"qa"`
	Agents        []RuntimeNode `json:"agents"`
}

type RuntimeFact struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Tone  string `json:"tone,omitempty"`
}

type RuntimeNode struct {
	ID             string        `json:"id"`
	Kind           string        `json:"kind"`
	Title          string        `json:"title"`
	Status         string        `json:"status"`
	Detail         string        `json:"detail,omitempty"`
	CurrentAction  string        `json:"current_action,omitempty"`
	NextRunAt      *time.Time    `json:"next_run_at,omitempty"`
	ScheduleHint   string        `json:"schedule_hint,omitempty"`
	Facts          []RuntimeFact `json:"facts,omitempty"`
	TicketID       string        `json:"ticket_id,omitempty"`
	TicketNumber   string        `json:"ticket_number,omitempty"`
	TicketStatus   string        `json:"ticket_status,omitempty"`
	HandlingMode   string        `json:"handling_mode,omitempty"`
	Priority       string        `json:"priority,omitempty"`
	RunID          string        `json:"run_id,omitempty"`
	RunStatus      string        `json:"run_status,omitempty"`
	Model          string        `json:"model,omitempty"`
	TokensIn       int           `json:"tokens_in,omitempty"`
	CachedTokensIn int           `json:"cached_tokens_in,omitempty"`
	TokensOut      int           `json:"tokens_out,omitempty"`
	Calls          int           `json:"calls,omitempty"`
	StartedAt      *time.Time    `json:"started_at,omitempty"`
	EndedAt        *time.Time    `json:"ended_at,omitempty"`
}

func (s *Server) handleAgentRuntime(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	projects, err := s.store.ListProjects(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取项目")
		return
	}
	tickets, err := s.store.ListTickets(ctx, store.TicketFilter{})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取工单")
		return
	}
	runs, err := s.store.ListAgentRuns(ctx, "")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取 Agent 运行记录")
		return
	}
	jobs, err := s.store.ListKBImportJobs(ctx, "")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取知识库迁移任务")
		return
	}
	usage, err := s.store.SumLLMUsageByTicket(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取模型用量")
		return
	}

	snap := buildAgentRuntime(projects, tickets, runs, jobs, usage)

	s.cfgMu.RLock()
	llmCfg := s.cfg.LLM
	chCfg := s.cfg.Channel
	sched := s.scheduler
	s.cfgMu.RUnlock()

	authErr := ""
	if s.dingtalk != nil {
		authErr = s.dingtalk.dwsAuthError()
	}

	for i := range snap.Projects {
		prj := orderedProjectForRuntime(projects, snap.Projects[i].ProjectID)
		if prj == nil {
			continue
		}

		// Enrich DingTalk channel node with bot configuration & live Stream metrics.
		var prjSnap map[string]any
		if s.dingtalk != nil {
			prjSnap = s.projectDingTalkStatusSnapshot(prj)
		}
		for j := range snap.Projects[i].Channels {
			if snap.Projects[i].Channels[j].Kind != "dingtalk" {
				continue
			}
			enrichDingTalkChannelNode(&snap.Projects[i].Channels[j], prj, chCfg, prjSnap, authErr)
		}

		// Enrich models, scheduled next-run times, and live running actions.
		enrichModelAndSchedule(&snap.Projects[i], prj, llmCfg, sched)
		s.enrichRunningActions(ctx, &snap.Projects[i])
	}

	writeJSON(w, http.StatusOK, snap)
}

func enrichDingTalkChannelNode(node *RuntimeNode, prj *domain.Project, sysCh config.ChannelConfig, prjSnap map[string]any, authErr string) {
	projectScoped, _ := prjSnap["project_scoped"].(bool)
	mode, _ := prjSnap["mode"].(string)
	if mode == "" {
		if prj.AgentConfig.DingTalkBot != nil && prj.AgentConfig.DingTalkBot.Enabled && prj.AgentConfig.DingTalkBot.Mode != "" {
			mode = strings.ToLower(strings.TrimSpace(prj.AgentConfig.DingTalkBot.Mode))
			projectScoped = true
		} else if sysCh.DingTalkBotMode != "" {
			mode = strings.ToLower(strings.TrimSpace(sysCh.DingTalkBotMode))
		} else {
			mode = "http"
		}
	}
	openapiReady, _ := prjSnap["openapi_configured"].(bool)
	streamSt, _ := prjSnap["stream"].(dingtalk.StreamStatus)

	appKey := strings.TrimSpace(sysCh.DingTalkAppKey)
	robotCode := strings.TrimSpace(sysCh.DingTalkRobotCode)
	if projectScoped && prj.AgentConfig.DingTalkBot != nil {
		appKey = strings.TrimSpace(prj.AgentConfig.DingTalkBot.AppKey)
		robotCode = strings.TrimSpace(prj.AgentConfig.DingTalkBot.RobotCode)
	}

	if mode == "stream" {
		switch streamSt.State {
		case "connected":
			node.Status = "active"
			node.Detail = "企业内部应用 Stream 长连接已就绪（支持单聊与群聊，无需公网 IP）。"
			node.CurrentAction = "实时监听钉钉单聊与群聊事件流"
		case "error":
			node.Status = "failed"
			node.Detail = "Stream 连接失败: " + streamSt.LastError
			node.CurrentAction = "Stream 连接异常，等待重连或检查配置"
		case "connecting":
			node.Status = "queued"
			node.Detail = "企业内部应用 Stream 模式连接中。"
			node.CurrentAction = "正在建立 Stream 长连接"
		default:
			node.Detail = "企业内部应用 Stream 模式连接中。"
			if streamSt.LastError != "" {
				node.Detail += "（" + streamSt.LastError + "）"
			}
		}
	} else {
		node.CurrentAction = "等待 HTTP 回调与群消息轮询"
	}
	if authErr != "" {
		node.Status = "failed"
		node.Detail = authErr
	}

	facts := make([]RuntimeFact, 0, 8)
	scopeLabel := "继承系统"
	if projectScoped {
		scopeLabel = "项目专属"
	}
	modeLabel := "HTTP 回调"
	modeTone := "default"
	if mode == "stream" {
		modeLabel = "Stream 长连接"
		modeTone = "info"
	}
	facts = append(facts,
		RuntimeFact{Label: "机器人", Value: scopeLabel + " · " + modeLabel, Tone: modeTone},
	)
	if appKey != "" {
		facts = append(facts, RuntimeFact{Label: "AppKey", Value: maskIdentifier(appKey)})
	} else {
		facts = append(facts, RuntimeFact{Label: "AppKey", Value: "未配置", Tone: "warning"})
	}
	if robotCode != "" {
		facts = append(facts, RuntimeFact{Label: "RobotCode", Value: maskIdentifier(robotCode)})
	}
	if openapiReady {
		facts = append(facts, RuntimeFact{Label: "OpenAPI", Value: "已就绪", Tone: "success"})
	} else {
		facts = append(facts, RuntimeFact{Label: "OpenAPI", Value: "未配置", Tone: "warning"})
	}

	enabledGroups := 0
	contextGroups := 0
	for _, g := range prj.AgentConfig.DingTalkGroups {
		if g.Enabled {
			enabledGroups++
			if g.TriggerMode == "context" {
				contextGroups++
			}
		}
	}
	if enabledGroups > 0 {
		groupVal := fmt.Sprintf("%d 个已启用", enabledGroups)
		if contextGroups > 0 {
			groupVal += fmt.Sprintf("（%d 上下文感知）", contextGroups)
		}
		facts = append(facts, RuntimeFact{Label: "绑定群聊", Value: groupVal, Tone: "info"})
	} else {
		facts = append(facts, RuntimeFact{Label: "绑定群聊", Value: "未绑定群聊"})
	}

	if mode == "stream" {
		stateLabel, stateTone := streamStateLabel(streamSt.State)
		facts = append(facts, RuntimeFact{Label: "连接状态", Value: stateLabel, Tone: stateTone})
		facts = append(facts, RuntimeFact{Label: "已收消息", Value: fmt.Sprintf("%d 条", streamSt.MessagesReceived), Tone: "accent"})
		if streamSt.ReconnectCount > 0 {
			facts = append(facts, RuntimeFact{Label: "重连次数", Value: fmt.Sprintf("%d 次", streamSt.ReconnectCount), Tone: "warning"})
		}
		if streamSt.LastMessageAt != nil {
			t := *streamSt.LastMessageAt
			node.StartedAt = &t
		} else if streamSt.ConnectedAt != nil {
			t := *streamSt.ConnectedAt
			node.StartedAt = &t
		}
	} else if sysCh.DingTalkPollIntervalSec > 0 && enabledGroups > 0 {
		facts = append(facts, RuntimeFact{Label: "轮询周期", Value: fmt.Sprintf("每 %d 秒", sysCh.DingTalkPollIntervalSec)})
	}
	node.Facts = facts
}

func enrichModelAndSchedule(view *ProjectAgentRuntime, prj *domain.Project, llmCfg config.LLMConfig, sched ScheduleLookup) {
	resolveName := func(role domain.AgentRole) string {
		res, err := llm.ResolveModel(role, prj.AgentConfig.Models, llmCfg)
		if err != nil {
			return ""
		}
		if res.Profile.Model != "" {
			return res.Profile.Model
		}
		return res.ProfileName
	}

	if m := resolveName(domain.AgentRoleDispatcher); m != "" {
		if view.Dispatcher.Model == "" {
			view.Dispatcher.Model = m
		}
		view.Dispatcher.Facts = prependFactIfMissing(view.Dispatcher.Facts, RuntimeFact{Label: "模型", Value: view.Dispatcher.Model, Tone: "info"})
	}

	for i := range view.Agents {
		node := &view.Agents[i]
		switch node.Kind {
		case "ticket":
			if node.Model == "" {
				node.Model = resolveName(domain.AgentRoleTicket)
			}
			if node.Model != "" {
				node.Facts = prependFactIfMissing(node.Facts, RuntimeFact{Label: "模型", Value: node.Model, Tone: "info"})
			}
		case "curator":
			if node.Model == "" {
				node.Model = resolveName(domain.AgentRoleCurator)
			}
			if node.Model != "" {
				node.Facts = prependFactIfMissing(node.Facts, RuntimeFact{Label: "模型", Value: node.Model, Tone: "info"})
			}
			if prj.AgentConfig.Curator.Enabled && prj.AgentConfig.Curator.LearnFromAutoClosed && sched != nil {
				if nextAt, ok := sched.NextRun("autoclose_answered"); ok {
					t := nextAt
					node.NextRunAt = &t
				}
			}
		case "memory_reflect":
			if node.Model == "" {
				node.Model = resolveName(domain.AgentRoleMemoryReflect)
			}
			if node.Model != "" {
				node.Facts = prependFactIfMissing(node.Facts, RuntimeFact{Label: "模型", Value: node.Model, Tone: "info"})
			}
			if prj.AgentConfig.Memory.AutoReflectEnabled && sched != nil {
				if nextAt, ok := sched.NextRun("memory_reflect"); ok {
					t := nextAt
					node.NextRunAt = &t
				}
			}
		}
	}
}

func (s *Server) enrichRunningActions(ctx context.Context, view *ProjectAgentRuntime) {
	fill := func(node *RuntimeNode) {
		if node.Status != "running" || node.RunID == "" {
			return
		}
		events, err := s.store.ListAgentEvents(ctx, node.RunID)
		if err != nil || len(events) == 0 {
			return
		}
		if action := describeLatestAgentEvent(events); action != "" {
			node.CurrentAction = action
		}
	}
	fill(&view.Dispatcher)
	for i := range view.Agents {
		fill(&view.Agents[i])
	}
}

func describeLatestAgentEvent(events []*domain.AgentEvent) string {
	if len(events) == 0 {
		return ""
	}
	steps := 0
	for _, ev := range events {
		if ev != nil && ev.Type == "llm_request" {
			steps++
		}
	}
	last := events[len(events)-1]
	if last == nil {
		return ""
	}
	var payload map[string]any
	_ = json.Unmarshal(last.Payload, &payload)

	prefix := ""
	if steps > 0 {
		prefix = fmt.Sprintf("第 %d 步 · ", steps)
	}

	switch last.Type {
	case "llm_request":
		if step, ok := payload["step"].(float64); ok && step > 0 {
			return fmt.Sprintf("第 %d 步 · 模型推理分析中", int(step))
		}
		return prefix + "模型推理分析中"
	case "llm_response":
		if tc, ok := payload["tool_calls"].(float64); ok && tc > 0 {
			return fmt.Sprintf("%s准备调用 %d 个工具", prefix, int(tc))
		}
		return prefix + "整理分析结论"
	case "tool_call":
		name, _ := payload["name"].(string)
		return prefix + describeToolAction(name)
	case "tool_result":
		name, _ := payload["name"].(string)
		if name != "" {
			return prefix + "消化工具返回 (" + name + ")"
		}
		return prefix + "消化工具返回结果"
	case "compaction":
		return prefix + "压缩对话上下文"
	case "inbox_message":
		return prefix + "接收新的补充消息"
	default:
		return prefix + "处理中"
	}
}

func describeToolAction(name string) string {
	switch name {
	case "bash":
		return "执行沙箱命令 (bash)"
	case "read":
		return "读取工作区/代码文件"
	case "grep":
		return "检索代码与日志 (grep)"
	case "find":
		return "查找目录与文件 (find)"
	case "write", "edit":
		return "编写工作区脚本或笔记"
	case "search_kb", "kb_search":
		return "检索项目知识库"
	case "read_kb", "kb_read":
		return "阅读知识库条目"
	case "ticket_search":
		return "检索相似历史工单"
	case "list_source_files":
		return "扫描迁移压缩包文件清单"
	case "read_source_file":
		return "解析待迁移源文件"
	case "write_kb_doc", "upsert_kb_doc":
		return "写入知识库文档"
	case "request_tech_assist":
		return "整理技术协助请求"
	case "submit_conclusion", "set_conclusion":
		return "提交结构化排查结论"
	case "create_ticket":
		return "创建新工单并分派"
	case "attach_to_ticket":
		return "归并消息到已有工单"
	case "quick_answer":
		return "生成快速答复"
	default:
		if strings.HasPrefix(name, "mcp_") {
			return "调用外部 MCP 工具 (" + strings.TrimPrefix(name, "mcp_") + ")"
		}
		if strings.Contains(name, "sql") {
			return "查询外部只读数据库"
		}
		if name == "" {
			return "调用工具中"
		}
		return "调用工具: " + name
	}
}

func orderedProjectForRuntime(projects []*domain.Project, id string) *domain.Project {
	for _, p := range projects {
		if p != nil && p.ID == id {
			return p
		}
	}
	return nil
}

// buildAgentRuntime joins the live records into one topology per project.
// Closed tickets are omitted. DingTalk and Dispatcher reflect active webhook/dws wiring.
// usage holds each ticket's ticket-agent totals.
func buildAgentRuntime(projects []*domain.Project, tickets []*domain.Ticket, runs []*domain.AgentRun, jobs []*domain.KBImportJob, usage []store.TicketLLMUsage) AgentRuntimeSnapshot {
	ordered := make([]*domain.Project, 0, len(projects))
	for _, prj := range projects {
		if prj != nil {
			ordered = append(ordered, prj)
		}
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Key < ordered[j].Key })
	projects = ordered

	type projectTicketStats struct {
		total    int
		open     int
		answered int
		web      int
		dingtalk int
	}
	statsByProject := map[string]*projectTicketStats{}
	openByProject := map[string][]*domain.Ticket{}
	for _, tk := range tickets {
		if tk == nil {
			continue
		}
		st := statsByProject[tk.ProjectID]
		if st == nil {
			st = &projectTicketStats{}
			statsByProject[tk.ProjectID] = st
		}
		st.total++
		if tk.SourceChannel == "dingtalk" {
			st.dingtalk++
		} else {
			st.web++
		}
		if tk.Status == domain.TicketStatusAnswered {
			st.answered++
		}
		if tk.Status == domain.TicketStatusClosed {
			continue
		}
		st.open++
		openByProject[tk.ProjectID] = append(openByProject[tk.ProjectID], tk)
	}

	ticketRuns := make(map[string]*domain.AgentRun)
	for _, run := range runs {
		if run == nil || run.Role != domain.AgentRoleTicket {
			continue
		}
		if latest := ticketRuns[run.TicketID]; latest == nil || run.StartedAt.After(latest.StartedAt) {
			ticketRuns[run.TicketID] = run
		}
	}

	snap := AgentRuntimeSnapshot{Projects: []ProjectAgentRuntime{}}
	usageByTicket := make(map[string]store.TicketLLMUsage, len(usage))
	for _, u := range usage {
		usageByTicket[u.TicketID] = u
	}
	for _, prj := range projects {
		name := prj.Name
		if name == "" {
			name = prj.Key
		}
		tStats := statsByProject[prj.ID]
		if tStats == nil {
			tStats = &projectTicketStats{}
		}

		webFacts := []RuntimeFact{
			{Label: "活跃工单", Value: fmt.Sprintf("%d 个", tStats.open), Tone: toneIfPositive(tStats.open, "info")},
			{Label: "Web / IM", Value: fmt.Sprintf("%d / %d", tStats.web, tStats.dingtalk)},
			{Label: "累计工单", Value: fmt.Sprintf("%d 个", tStats.total)},
		}
		if prj.AgentConfig.TicketAgent.MaxConcurrent > 0 {
			webFacts = append(webFacts, RuntimeFact{
				Label: "并发上限",
				Value: fmt.Sprintf("%d 路", prj.AgentConfig.TicketAgent.MaxConcurrent),
			})
		}

		dispatcherNode := supportNode(prj.ID, "dispatcher", "调度 Agent", "idle", "按钉钉群事件触发运行，无常驻进程。", latestRoleRun(runs, prj.ID, domain.AgentRoleDispatcher))
		dispatcherNode.Facts = buildDispatcherFacts(prj, countRoleRuns(runs, prj.ID, domain.AgentRoleDispatcher), dispatcherNode.Model)
		if dispatcherNode.Status == "running" && dispatcherNode.CurrentAction == "" {
			dispatcherNode.CurrentAction = "正在分析消息并执行归属调度"
		}

		view := ProjectAgentRuntime{
			ProjectID:     prj.ID,
			ProjectKey:    prj.Key,
			ProjectName:   name,
			ProjectStatus: prj.Status,
			Channels: []RuntimeNode{
				{
					ID:     prj.ID + ":dingtalk",
					Kind:   "dingtalk",
					Title:  "钉钉 IM",
					Status: "active",
					Detail: "HTTP 回调与调度入站已接线（可配合 dws 轮询群消息）。",
				},
				{
					ID:     prj.ID + ":web",
					Kind:   "web",
					Title:  "Web 建单",
					Status: "active",
					Detail: "后台建单会创建工单，并直接交给工单 Agent。",
					Facts:  webFacts,
				},
			},
			Dispatcher: dispatcherNode,
			QA:         supportNode(prj.ID, "qa", "问答 Agent", "idle", "由调度发起，按需检索项目知识库。", latestRoleRun(runs, prj.ID, domain.AgentRoleQA)),
			Agents:     []RuntimeNode{},
		}

		openTickets := openByProject[prj.ID]
		sort.Slice(openTickets, func(i, j int) bool {
			si := ticketAgentStatus(openTickets[i], ticketRuns[openTickets[i].ID])
			sj := ticketAgentStatus(openTickets[j], ticketRuns[openTickets[j].ID])
			if statusRank(si) != statusRank(sj) {
				return statusRank(si) < statusRank(sj)
			}
			return openTickets[i].LastActivityAt.After(openTickets[j].LastActivityAt)
		})
		for _, tk := range openTickets {
			node := ticketNode(tk, ticketRuns[tk.ID])
			if u, ok := usageByTicket[tk.ID]; ok {
				node.TokensIn = int(u.TokensIn)
				node.CachedTokensIn = int(u.CachedTokensIn)
				node.TokensOut = int(u.TokensOut)
				node.Calls = int(u.Calls)
			}
			view.Agents = append(view.Agents, node)
		}

		curatorNode := buildCuratorNode(prj, runs, tStats.answered)
		reflectNode := buildMemoryReflectNode(prj, runs)

		view.Agents = append(view.Agents,
			kbNode(prj.ID, jobs),
			curatorNode,
			reflectNode,
		)

		tally(&snap.Summary, view.Dispatcher.Status)
		tally(&snap.Summary, view.QA.Status)
		for _, node := range view.Agents {
			tally(&snap.Summary, node.Status)
		}
		snap.Projects = append(snap.Projects, view)
	}
	snap.Summary.Projects = len(snap.Projects)
	return snap
}

func buildDispatcherFacts(prj *domain.Project, runCount int, model string) []RuntimeFact {
	facts := make([]RuntimeFact, 0, 5)
	if model != "" {
		facts = append(facts, RuntimeFact{Label: "模型", Value: model, Tone: "info"})
	}
	if prj.AgentConfig.Dispatcher.LookbackMinutes > 0 || prj.AgentConfig.Dispatcher.LookbackMaxMessages > 0 {
		facts = append(facts, RuntimeFact{
			Label: "上下文回溯",
			Value: fmt.Sprintf("%d 分钟 / %d 条", prj.AgentConfig.Dispatcher.LookbackMinutes, prj.AgentConfig.Dispatcher.LookbackMaxMessages),
		})
	}
	if prj.AgentConfig.Dispatcher.DebounceSeconds > 0 {
		facts = append(facts, RuntimeFact{
			Label: "消息防抖",
			Value: fmt.Sprintf("%ds–%ds", prj.AgentConfig.Dispatcher.DebounceSeconds, max(prj.AgentConfig.Dispatcher.DebounceMaxSeconds, prj.AgentConfig.Dispatcher.DebounceSeconds)),
		})
	}
	facts = append(facts, RuntimeFact{Label: "历史调度", Value: fmt.Sprintf("%d 次", runCount)})
	return facts
}

func buildCuratorNode(prj *domain.Project, runs []*domain.AgentRun, answeredCount int) RuntimeNode {
	node := supportNode(prj.ID, "curator", "知识整理", "idle", "工单关闭后自动提炼公共知识，无常驻进程。", latestRoleRun(runs, prj.ID, domain.AgentRoleCurator))
	cfg := prj.AgentConfig.Curator
	if !cfg.Enabled {
		node.ScheduleHint = "已关闭自动整理"
	} else if cfg.LearnFromAutoClosed {
		node.ScheduleHint = "工单关闭即触发 · 自动结单巡检每 10 分钟"
	} else {
		node.ScheduleHint = "工单关闭即触发（自动结单不整理）"
	}
	if node.Status == "running" && node.CurrentAction == "" {
		node.CurrentAction = "正在从已关闭工单提炼公共知识"
	}

	facts := make([]RuntimeFact, 0, 5)
	if node.Model != "" {
		facts = append(facts, RuntimeFact{Label: "模型", Value: node.Model, Tone: "info"})
	}
	if cfg.Enabled {
		facts = append(facts, RuntimeFact{Label: "自动整理", Value: "已开启", Tone: "success"})
	} else {
		facts = append(facts, RuntimeFact{Label: "自动整理", Value: "已关闭", Tone: "warning"})
	}
	if cfg.LearnFromAutoClosed {
		facts = append(facts, RuntimeFact{Label: "自动结单学习", Value: "开启", Tone: "info"})
	} else {
		facts = append(facts, RuntimeFact{Label: "自动结单学习", Value: "关闭"})
	}
	facts = append(facts,
		RuntimeFact{Label: "待自动结单", Value: fmt.Sprintf("%d 个", answeredCount), Tone: toneIfPositive(answeredCount, "accent")},
		RuntimeFact{Label: "历史整理", Value: fmt.Sprintf("%d 次", countRoleRuns(runs, prj.ID, domain.AgentRoleCurator))},
	)
	node.Facts = facts
	return node
}

func buildMemoryReflectNode(prj *domain.Project, runs []*domain.AgentRun) RuntimeNode {
	node := supportNode(prj.ID, "memory_reflect", "记忆反思", "idle", "按周期反思近期工单并沉淀角色经验，也支持手动触发。", latestRoleRun(runs, prj.ID, domain.AgentRoleMemoryReflect))
	cfg := prj.AgentConfig.Memory
	if cfg.AutoReflectEnabled {
		node.ScheduleHint = "每 24 小时自动反思（支持手动触发）"
	} else {
		node.ScheduleHint = "自动反思已关闭 · 仅手动触发"
	}
	if node.Status == "running" && node.CurrentAction == "" {
		node.CurrentAction = "正在反思近期工单并更新角色记忆"
	}

	facts := make([]RuntimeFact, 0, 5)
	if node.Model != "" {
		facts = append(facts, RuntimeFact{Label: "模型", Value: node.Model, Tone: "info"})
	}
	if cfg.AutoReflectEnabled {
		facts = append(facts,
			RuntimeFact{Label: "自动反思", Value: "已开启", Tone: "success"},
			RuntimeFact{Label: "执行周期", Value: "每 24 小时", Tone: "info"},
		)
	} else {
		facts = append(facts,
			RuntimeFact{Label: "自动反思", Value: "已关闭", Tone: "warning"},
			RuntimeFact{Label: "触发方式", Value: "手动触发"},
		)
	}
	if cfg.MaxCharsPerRole > 0 {
		facts = append(facts, RuntimeFact{Label: "记忆上限", Value: fmt.Sprintf("%d 字符", cfg.MaxCharsPerRole)})
	}
	facts = append(facts, RuntimeFact{Label: "历史反思", Value: fmt.Sprintf("%d 次", countRoleRuns(runs, prj.ID, domain.AgentRoleMemoryReflect))})
	node.Facts = facts
	return node
}

func ticketNode(tk *domain.Ticket, run *domain.AgentRun) RuntimeNode {
	status := ticketAgentStatus(tk, run)
	node := RuntimeNode{
		ID:           tk.ID,
		Kind:         "ticket",
		Title:        tk.Title,
		Status:       status,
		Detail:       ticketRunDetail(run),
		TicketID:     tk.ID,
		TicketNumber: tk.Number,
		TicketStatus: string(tk.Status),
		HandlingMode: string(tk.HandlingMode),
		Priority:     tk.Priority,
	}
	if run != nil {
		node.RunID = run.ID
		node.RunStatus = run.Status
		node.Model = run.Model
		started := run.StartedAt
		node.StartedAt = &started
		node.EndedAt = run.EndedAt
	}
	switch status {
	case "running":
		node.CurrentAction = "正在沙箱中排查工单"
	case "queued":
		node.CurrentAction = "排队等待沙箱调度槽位"
	case "waiting_human":
		node.CurrentAction = "已发起技术协助，等待研发回复"
	case "waiting_info":
		node.CurrentAction = "已向现场追问，等待补充信息"
	}

	facts := make([]RuntimeFact, 0, 4)
	if node.Model != "" {
		facts = append(facts, RuntimeFact{Label: "模型", Value: node.Model, Tone: "info"})
	}
	sourceLabel := "Web 后台"
	if tk.SourceChannel == "dingtalk" {
		if tk.ConversationType == "direct" {
			sourceLabel = "钉钉单聊"
		} else {
			sourceLabel = "钉钉群聊"
		}
	}
	facts = append(facts, RuntimeFact{Label: "来源", Value: sourceLabel})
	if tk.ReporterName != "" {
		facts = append(facts, RuntimeFact{Label: "报告人", Value: tk.ReporterName})
	}
	node.Facts = facts
	return node
}

func ticketAgentStatus(tk *domain.Ticket, run *domain.AgentRun) string {
	if tk.HandlingMode == domain.HandlingModeHuman || tk.Status == domain.TicketStatusEscalated || tk.Status == domain.TicketStatusHumanHandling {
		return "silenced"
	}
	if run != nil && run.Status == "running" {
		return "running"
	}
	switch tk.Status {
	case domain.TicketStatusWaitingTechAssist:
		return "waiting_human"
	case domain.TicketStatusWaitingInfo:
		return "waiting_info"
	case domain.TicketStatusInvestigating:
		if run == nil {
			return "queued"
		}
		switch run.Status {
		case "failed":
			return "failed"
		default:
			return "idle"
		}
	default:
		return "idle"
	}
}

func ticketRunDetail(run *domain.AgentRun) string {
	if run == nil {
		return "尚无运行记录"
	}
	label := map[string]string{
		"running":   "进行中",
		"completed": "已完成",
		"failed":    "失败",
		"cancelled": "已取消",
	}[run.Status]
	if label == "" {
		label = run.Status
	}
	detail := "最近运行" + label
	if run.Model != "" {
		detail += " · " + run.Model
	}
	if run.StopReason != "" && run.Status != "running" {
		detail += " · " + clip(run.StopReason, 80)
	}
	return detail
}

func supportNode(projectID, kind, title, idleStatus, idleDetail string, run *domain.AgentRun) RuntimeNode {
	node := RuntimeNode{
		ID:     projectID + ":" + kind,
		Kind:   kind,
		Title:  title,
		Status: idleStatus,
		Detail: idleDetail,
	}
	if run == nil {
		return node
	}
	node.RunID = run.ID
	node.RunStatus = run.Status
	node.Model = run.Model
	started := run.StartedAt
	node.StartedAt = &started
	node.EndedAt = run.EndedAt
	switch run.Status {
	case "running":
		node.Status = "running"
		node.Detail = "正在运行"
		if run.Model != "" {
			node.Detail += " · " + run.Model
		}
	case "failed":
		node.Status = "failed"
		node.Detail = "最近一次运行失败"
		if run.StopReason != "" {
			node.Detail += " · " + clip(run.StopReason, 80)
		}
	}
	return node
}

func kbNode(projectID string, jobs []*domain.KBImportJob) RuntimeNode {
	node := RuntimeNode{
		ID:     projectID + ":kb_migrator",
		Kind:   "kb_migrator",
		Title:  "知识库迁移",
		Status: "idle",
		Detail: "暂无迁移任务",
		Facts: []RuntimeFact{
			{Label: "累计导入", Value: "0 次"},
			{Label: "触发方式", Value: "上传 .zip 压缩包"},
		},
	}
	totalJobs := 0
	for _, j := range jobs {
		if j != nil && j.ProjectID == projectID {
			totalJobs++
		}
	}
	job := pickKBJob(jobs, projectID)
	if job == nil {
		return node
	}
	node.RunID = job.RunID
	node.Model = job.Model
	node.StartedAt = job.StartedAt
	node.EndedAt = job.CompletedAt
	node.TokensIn = job.TokensIn
	node.TokensOut = job.TokensOut
	node.Detail = job.Filename
	if job.Status == domain.KBImportStatusFailed && job.Error != "" {
		node.Detail += " · " + clip(job.Error, 80)
	}

	switch job.Status {
	case domain.KBImportStatusRunning:
		node.Status = "running"
		node.CurrentAction = "正在解析并迁移 " + job.Filename
	case domain.KBImportStatusQueued:
		node.Status = "queued"
		node.CurrentAction = "排队等待迁移 " + job.Filename
	case domain.KBImportStatusFailed:
		node.Status = "failed"
	default:
		node.Status = "idle"
	}

	createdCount, updatedCount := 0, 0
	for _, doc := range job.WrittenDocs {
		if doc.Op == "updated" {
			updatedCount++
		} else {
			createdCount++
		}
	}
	writtenTotal := len(job.WrittenDocs)
	writtenSummary := fmt.Sprintf("写入 %d 篇", writtenTotal)
	if writtenTotal > 0 {
		writtenSummary = fmt.Sprintf("写入 %d 篇（新增 %d / 更新 %d）", writtenTotal, createdCount, updatedCount)
	}

	sourceVal := fmt.Sprintf("%d 个源文件", len(job.SourceFiles))
	if len(job.SkippedItems) > 0 {
		sourceVal += fmt.Sprintf(" · 跳过 %d 项", len(job.SkippedItems))
	}

	fileVal := job.Filename
	if job.ArchiveSize > 0 {
		fileVal += " (" + formatByteSize(job.ArchiveSize) + ")"
	}

	facts := make([]RuntimeFact, 0, 7)
	facts = append(facts,
		RuntimeFact{Label: "最近导入", Value: fileVal},
		RuntimeFact{Label: "导入汇总", Value: writtenSummary, Tone: toneIfPositive(writtenTotal, "success")},
		RuntimeFact{Label: "解析统计", Value: sourceVal, Tone: "info"},
	)
	if job.Steps > 0 {
		facts = append(facts, RuntimeFact{Label: "执行步数", Value: fmt.Sprintf("%d 步", job.Steps)})
	}
	if len(job.Warnings) > 0 {
		facts = append(facts, RuntimeFact{Label: "告警", Value: fmt.Sprintf("%d 条", len(job.Warnings)), Tone: "warning"})
	}
	if totalJobs > 0 {
		facts = append(facts, RuntimeFact{Label: "累计导入", Value: fmt.Sprintf("%d 次", totalJobs)})
	}
	if job.Summary != "" && job.Status == domain.KBImportStatusCompleted {
		facts = append(facts, RuntimeFact{Label: "导入摘要", Value: clip(job.Summary, 64)})
	}
	node.Facts = facts
	return node
}

func pickKBJob(jobs []*domain.KBImportJob, projectID string) *domain.KBImportJob {
	var latest, active *domain.KBImportJob
	for _, job := range jobs {
		if job == nil || job.ProjectID != projectID {
			continue
		}
		if latest == nil || job.CreatedAt.After(latest.CreatedAt) {
			latest = job
		}
		rank := 2
		if job.Status == domain.KBImportStatusRunning {
			rank = 0
		} else if job.Status == domain.KBImportStatusQueued {
			rank = 1
		}
		if rank > 1 {
			continue
		}
		if active == nil || rank < kbJobRank(active) || (rank == kbJobRank(active) && job.CreatedAt.After(active.CreatedAt)) {
			active = job
		}
	}
	if active != nil {
		return active
	}
	return latest
}

func kbJobRank(job *domain.KBImportJob) int {
	if job.Status == domain.KBImportStatusRunning {
		return 0
	}
	if job.Status == domain.KBImportStatusQueued {
		return 1
	}
	return 2
}

func latestRoleRun(runs []*domain.AgentRun, projectID string, role domain.AgentRole) *domain.AgentRun {
	if running := latestRun(runs, func(run *domain.AgentRun) bool {
		return run.ProjectID == projectID && run.Role == role && run.Status == "running"
	}); running != nil {
		return running
	}
	return latestRun(runs, func(run *domain.AgentRun) bool {
		return run.ProjectID == projectID && run.Role == role
	})
}

func countRoleRuns(runs []*domain.AgentRun, projectID string, role domain.AgentRole) int {
	n := 0
	for _, run := range runs {
		if run != nil && run.ProjectID == projectID && run.Role == role {
			n++
		}
	}
	return n
}

func latestRun(runs []*domain.AgentRun, match func(*domain.AgentRun) bool) *domain.AgentRun {
	var latest *domain.AgentRun
	for _, run := range runs {
		if run == nil || !match(run) {
			continue
		}
		if latest == nil || run.StartedAt.After(latest.StartedAt) {
			latest = run
		}
	}
	return latest
}

func statusRank(status string) int {
	switch status {
	case "running":
		return 0
	case "queued":
		return 1
	case "failed":
		return 2
	case "waiting_human":
		return 3
	case "waiting_info":
		return 4
	case "idle":
		return 5
	case "silenced":
		return 6
	default:
		return 9
	}
}

func tally(sum *AgentRuntimeSummary, status string) {
	switch status {
	case "running":
		sum.Running++
	case "queued":
		sum.Queued++
	case "waiting_human":
		sum.WaitingHuman++
	case "waiting_info":
		sum.WaitingInfo++
	case "silenced":
		sum.Silenced++
	case "failed":
		sum.Failed++
	}
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func maskIdentifier(v string) string {
	r := []rune(strings.TrimSpace(v))
	if len(r) <= 10 {
		return string(r)
	}
	return string(r[:5]) + "…" + string(r[len(r)-4:])
}

func formatByteSize(bytes int64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%d B", bytes)
	}
	kb := float64(bytes) / 1024
	if kb < 1024 {
		return fmt.Sprintf("%.1f KB", kb)
	}
	return fmt.Sprintf("%.1f MB", kb/1024)
}

func streamStateLabel(state string) (string, string) {
	switch state {
	case "connected":
		return "已连接", "success"
	case "connecting":
		return "连接中", "info"
	case "error":
		return "异常", "danger"
	default:
		return "未连接", "default"
	}
}

func toneIfPositive(n int, tone string) string {
	if n > 0 {
		return tone
	}
	return "default"
}

func prependFactIfMissing(facts []RuntimeFact, fact RuntimeFact) []RuntimeFact {
	for _, existing := range facts {
		if existing.Label == fact.Label {
			return facts
		}
	}
	return append([]RuntimeFact{fact}, facts...)
}

func (s *Server) trackRuntimeWork(ctx context.Context, projectID, ticketID string, role domain.AgentRole, model, trigger string) (context.Context, func(error)) {
	run := &domain.AgentRun{
		ID: domain.NewID("arun"), ProjectID: projectID,
		Role: role, Model: model, Trigger: trigger, Status: "running", StartedAt: time.Now().UTC(),
	}
	attr := llm.CallAttr{ProjectID: projectID, TicketID: ticketID, Role: string(role)}
	if err := s.store.CreateAgentRun(ctx, run); err != nil {
		s.logger.Warn("create runtime work record failed", "role", role, "error", err)
		return llm.WithCallAttr(ctx, attr), func(error) {}
	}
	attr.RunID = run.ID
	return llm.WithCallAttr(ctx, attr), func(workErr error) {
		ended := time.Now().UTC()
		run.EndedAt = &ended
		run.Status = "completed"
		if workErr != nil {
			run.Status = "failed"
			run.StopReason = "operation_failed"
		}
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := s.store.UpdateAgentRun(saveCtx, run); err != nil {
			s.logger.Warn("finish runtime work record failed", "run_id", run.ID, "error", err)
		}
	}
}
