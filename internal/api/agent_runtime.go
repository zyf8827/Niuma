package api

import (
	"net/http"
	"sort"
	"time"

	"mendora/internal/channel/dingtalk"
	"mendora/internal/domain"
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
	Agents        []RuntimeNode `json:"agents"`
}

type RuntimeNode struct {
	ID           string     `json:"id"`
	Kind         string     `json:"kind"`
	Title        string     `json:"title"`
	Status       string     `json:"status"`
	Detail       string     `json:"detail,omitempty"`
	TicketID     string     `json:"ticket_id,omitempty"`
	TicketNumber string     `json:"ticket_number,omitempty"`
	TicketStatus string     `json:"ticket_status,omitempty"`
	HandlingMode string     `json:"handling_mode,omitempty"`
	Priority     string     `json:"priority,omitempty"`
	RunID        string     `json:"run_id,omitempty"`
	RunStatus    string     `json:"run_status,omitempty"`
	Model        string     `json:"model,omitempty"`
	TokensIn     int        `json:"tokens_in,omitempty"`
	TokensOut    int        `json:"tokens_out,omitempty"`
	Calls        int        `json:"calls,omitempty"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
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
	calls, err := s.store.ListLLMCalls(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取模型用量")
		return
	}
	snap := buildAgentRuntime(projects, tickets, runs, jobs, calls)
	if s.dingtalk != nil {
		authErr := s.dingtalk.dwsAuthError()
		for i := range snap.Projects {
			prjSnap := s.projectDingTalkStatusSnapshot(orderedProjectForRuntime(projects, snap.Projects[i].ProjectID))
			mode, _ := prjSnap["mode"].(string)
			streamSt, _ := prjSnap["stream"].(dingtalk.StreamStatus)
			for j := range snap.Projects[i].Channels {
				if snap.Projects[i].Channels[j].Kind != "dingtalk" {
					continue
				}
				if mode == "stream" {
					switch streamSt.State {
					case "connected":
						snap.Projects[i].Channels[j].Detail = "企业内部应用 Stream 长连接已就绪（支持单聊与群聊，无需公网 IP）。"
					case "error":
						snap.Projects[i].Channels[j].Status = "failed"
						snap.Projects[i].Channels[j].Detail = "Stream 连接失败: " + streamSt.LastError
					default:
						snap.Projects[i].Channels[j].Detail = "企业内部应用 Stream 模式连接中。"
						if streamSt.LastError != "" {
							snap.Projects[i].Channels[j].Detail += "（" + streamSt.LastError + "）"
						}
					}
				}
				if authErr != "" {
					snap.Projects[i].Channels[j].Status = "failed"
					snap.Projects[i].Channels[j].Detail = authErr
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, snap)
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
func buildAgentRuntime(projects []*domain.Project, tickets []*domain.Ticket, runs []*domain.AgentRun, jobs []*domain.KBImportJob, calls []*domain.LLMCall) AgentRuntimeSnapshot {
	ordered := make([]*domain.Project, 0, len(projects))
	for _, prj := range projects {
		if prj != nil {
			ordered = append(ordered, prj)
		}
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Key < ordered[j].Key })
	projects = ordered

	openByProject := map[string][]*domain.Ticket{}
	for _, tk := range tickets {
		if tk == nil || tk.Status == domain.TicketStatusClosed {
			continue
		}
		openByProject[tk.ProjectID] = append(openByProject[tk.ProjectID], tk)
	}

	snap := AgentRuntimeSnapshot{Projects: []ProjectAgentRuntime{}}
	usageByTicket := ticketAgentUsageByTicket(calls, runs)
	for _, prj := range projects {
		name := prj.Name
		if name == "" {
			name = prj.Key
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
				},
			},
			Dispatcher: supportNode(prj.ID, "dispatcher", "调度 Agent", "idle", "按钉钉群事件触发运行，无常驻进程。", latestRoleRun(runs, prj.ID, domain.AgentRoleDispatcher)),
			Agents:     []RuntimeNode{},
		}

		activeTickets := make([]*domain.Ticket, 0, len(openByProject[prj.ID]))
		for _, tk := range openByProject[prj.ID] {
			if isActiveTicketAgent(ticketAgentStatus(tk, latestTicketRun(runs, tk.ID))) {
				activeTickets = append(activeTickets, tk)
			}
		}
		sort.Slice(activeTickets, func(i, j int) bool {
			si := ticketAgentStatus(activeTickets[i], latestTicketRun(runs, activeTickets[i].ID))
			sj := ticketAgentStatus(activeTickets[j], latestTicketRun(runs, activeTickets[j].ID))
			if statusRank(si) != statusRank(sj) {
				return statusRank(si) < statusRank(sj)
			}
			return activeTickets[i].LastActivityAt.After(activeTickets[j].LastActivityAt)
		})
		for _, tk := range activeTickets {
			node := ticketNode(tk, latestTicketRun(runs, tk.ID))
			if usage, ok := usageByTicket[tk.ID]; ok {
				node.TokensIn = usage.TokensIn
				node.TokensOut = usage.TokensOut
				node.Calls = usage.Calls
			}
			view.Agents = append(view.Agents, node)
		}
		view.Agents = append(view.Agents,
			kbNode(prj.ID, jobs),
			supportNode(prj.ID, "curator", "知识整理", "idle", "工单关闭后自动提炼公共知识，无常驻进程。", latestRoleRun(runs, prj.ID, domain.AgentRoleCurator)),
			supportNode(prj.ID, "memory_reflect", "记忆反思", "idle", "在项目页手动触发，没有常驻进程。", latestRoleRun(runs, prj.ID, domain.AgentRoleMemoryReflect)),
		)

		tally(&snap.Summary, view.Dispatcher.Status)
		for _, node := range view.Agents {
			tally(&snap.Summary, node.Status)
		}
		snap.Projects = append(snap.Projects, view)
	}
	snap.Summary.Projects = len(snap.Projects)
	return snap
}

func ticketNode(tk *domain.Ticket, run *domain.AgentRun) RuntimeNode {
	node := RuntimeNode{
		ID:           tk.ID,
		Kind:         "ticket",
		Title:        tk.Title,
		Status:       ticketAgentStatus(tk, run),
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
	}
	return node
}

func isActiveTicketAgent(status string) bool {
	switch status {
	case "running", "queued", "waiting_human", "waiting_info":
		return true
	default:
		return false
	}
}

func ticketAgentStatus(tk *domain.Ticket, run *domain.AgentRun) string {
	if tk.HandlingMode == domain.HandlingModeHuman || tk.Status == domain.TicketStatusEscalated || tk.Status == domain.TicketStatusHumanHandling {
		return "silenced"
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
		case "running":
			return "running"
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
	}
	job := pickKBJob(jobs, projectID)
	if job == nil {
		return node
	}
	node.RunID = job.RunID
	node.Model = job.Model
	node.StartedAt = job.StartedAt
	node.Detail = job.Filename
	if job.Status == domain.KBImportStatusFailed && job.Error != "" {
		node.Detail += " · " + clip(job.Error, 80)
	}
	switch job.Status {
	case domain.KBImportStatusRunning:
		node.Status = "running"
	case domain.KBImportStatusQueued:
		node.Status = "queued"
	case domain.KBImportStatusFailed:
		node.Status = "failed"
	default:
		node.Status = "idle"
	}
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

func latestTicketRun(runs []*domain.AgentRun, ticketID string) *domain.AgentRun {
	return latestRun(runs, func(run *domain.AgentRun) bool {
		return run.TicketID == ticketID && run.Role == domain.AgentRoleTicket
	})
}

func latestRoleRun(runs []*domain.AgentRun, projectID string, role domain.AgentRole) *domain.AgentRun {
	return latestRun(runs, func(run *domain.AgentRun) bool {
		return run.ProjectID == projectID && run.Role == role
	})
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
	case "failed":
		return 1
	case "queued":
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
