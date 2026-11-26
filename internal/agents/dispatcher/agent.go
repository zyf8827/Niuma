package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"mendora/internal/channel"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/harness/llm"
	"mendora/internal/harness/memory"
	"mendora/internal/harness/runtime"
	"mendora/internal/harness/tool"
	"mendora/internal/store"
	"mendora/internal/ticket"
)

// BuildWorkbenchContext assembles a bounded per-event context for the Dispatcher Agent (02-architecture §4.2)
// instead of maintaining an unbounded conversation history.
func BuildWorkbenchContext(prj *domain.Project, mem *memory.Manager, activeTickets []*domain.Ticket, windowMessages []channel.InboundMessage, publicBase string) string {
	var b strings.Builder
	b.WriteString("你是 Mendora 的调度管理 Agent（Dispatcher），是唯一允许在 IM 中对外发言的 Agent。\n")
	b.WriteString("硬约束：\n")
	b.WriteString("1. 对外回复严禁出现代码路径、SQL、堆栈等技术术语，只给清晰易懂的业务建议。\n")
	b.WriteString("2. 凡 handling_mode=human 的工单（已转人工/人工接管），严禁发送任何回复消息。\n")
	b.WriteString("3. 收到新问题时先调用 create_ticket 建单，再调用 reply 用非技术语言向群里回复受理结果；补充已有工单先调用 append_to_ticket，再酌情 reply；查询进度用 query_ticket；确认解决用 close_ticket；要求转人工用 escalate_ticket。\n")
	b.WriteString("4. 看板给出了工单链接时，对外回复提到该工单要附上这个链接，不要编造其它网址；没有给出链接时不要写网址。\n")
	b.WriteString("5. 回溯窗口里紧挨着的连续消息属于同一次来访，同一件事只建一张工单。\n\n")
	if prj.ProfileMD != "" {
		b.WriteString("## Project 档案\n" + prj.ProfileMD + "\n\n")
	}
	if mem != nil {
		if m, err := mem.Read(prj.Key, domain.AgentRoleDispatcher); err == nil {
			b.WriteString("## 调度 Agent 私有记忆\n" + m + "\n\n")
		}
	}
	if prj.AgentConfig.Dispatcher.ExtraPrompt != "" {
		b.WriteString("## 项目调度附加指令\n" + prj.AgentConfig.Dispatcher.ExtraPrompt + "\n\n")
	}
	b.WriteString("## 当前进行中的工单看板\n")
	if len(activeTickets) == 0 {
		b.WriteString("- 暂无进行中工单\n")
	} else {
		for _, t := range activeTickets {
			srcLabel := ticketSourceLabel(t)
			fmt.Fprintf(&b, "- %s (ID:%s) | 来源:%s | 状态:%s | 模式:%s | 上报人:%s | %s", t.Number, t.ID, srcLabel, t.Status, t.HandlingMode, t.ReporterName, t.Title)
			if url := config.PublicTicketURL(publicBase, t.ID); url != "" {
				fmt.Fprintf(&b, " | 链接:%s", url)
			}
			b.WriteByte('\n')
		}
	}
	b.WriteString("\n## 近期群聊回溯窗口\n")
	for _, m := range windowMessages {
		atFlag := ""
		if m.MentionsBot {
			atFlag = " [@BOT]"
		}
		fmt.Fprintf(&b, "- [%s] %s%s: %s\n", m.SentAt.Format("15:04:05"), m.SenderName, atFlag, m.Text)
	}
	return b.String()
}

type RunOptions struct {
	MaxContext int
	Compaction runtime.CompactionConfig
	Publish    runtime.EventSink
	OnAction   func(action, ticketID string)
}

type Orchestrator struct {
	store             store.Store
	mem               *memory.Manager
	sender            channel.Sender
	guard             *channel.OutboundGuard
	runner            *runtime.Runner
	OnSnapshotRepos   func(ctx context.Context, prj *domain.Project) []domain.RepoSnapshot
	OnTicketClosed    func(ticketID string)
	OnTicketEscalated func(ctx context.Context, prj *domain.Project, tk *domain.Ticket, reason string)
	// PublicBaseURL is the external origin used for ticket links in outbound replies.
	PublicBaseURL string
}

func NewOrchestrator(st store.Store, mem *memory.Manager, sender channel.Sender, guard *channel.OutboundGuard, provider llm.Provider) *Orchestrator {
	if guard == nil {
		guard = channel.NewOutboundGuard()
	}
	return &Orchestrator{
		store:  st,
		mem:    mem,
		sender: sender,
		guard:  guard,
		runner: runtime.NewRunner(provider),
	}
}

func (o *Orchestrator) RunOnce(
	ctx context.Context,
	prj *domain.Project,
	convID, profileName, trigger string,
	activeTickets []*domain.Ticket,
	windowMessages []channel.InboundMessage,
	inbound channel.InboundMessage,
	opts RunOptions,
) (*domain.AgentRun, *runtime.RunResult, error) {
	now := time.Now().UTC()
	run := &domain.AgentRun{
		ID:        domain.NewID("arun"),
		ProjectID: prj.ID,
		Role:      domain.AgentRoleDispatcher,
		Model:     profileName,
		Trigger:   trigger,
		Status:    "running",
		StartedAt: now,
	}
	if err := o.store.CreateAgentRun(ctx, run); err != nil {
		return nil, nil, err
	}

	record := func(action, ticketID string) {
		if opts.OnAction != nil {
			opts.OnAction(action, ticketID)
		}
	}

	toolsList := []tool.Tool{
		&createTicketTool{orch: o, prj: prj, convID: convID, inbound: inbound, record: record},
		&appendToTicketTool{orch: o, inbound: inbound, record: record},
		&queryTicketTool{store: o.store, projectID: prj.ID},
		&escalateTicketTool{orch: o, prj: prj, record: record},
		&closeTicketTool{orch: o, record: record},
	}
	if o.sender != nil {
		toolsList = append(toolsList, &GuardedReplyTool{
			Store:         o.store,
			Sender:        o.sender,
			Guard:         o.guard,
			ConvID:        convID,
			PublicBaseURL: o.PublicBaseURL,
		})
	}
	reg := tool.NewRegistry(toolsList...)

	userPrompt := fmt.Sprintf("收到群聊消息（会话 %s，发送人 %s / ID:%s，消息ID:%s）：\n%s",
		convID, inbound.SenderName, inbound.SenderID, inbound.PlatformMsgID, inbound.Text)

	var eventErr error
	ctx = llm.WithCallAttr(ctx, llm.CallAttr{
		ProjectID: prj.ID,
		RunID:     run.ID,
		Role:      string(domain.AgentRoleDispatcher),
	})
	limits := prj.AgentConfig.Dispatcher.Resolved()
	comp := opts.Compaction
	if comp.MaxContextTokens <= 0 {
		comp.MaxContextTokens = opts.MaxContext
	}
	res, err := o.runner.Run(ctx, runtime.RunRequest{
		RunID:       run.ID,
		ProfileName: profileName,
		System:      BuildWorkbenchContext(prj, o.mem, activeTickets, windowMessages, o.PublicBaseURL),
		InitialUser: userPrompt,
		Limits: runtime.Limits{
			MaxSteps:   limits.MaxStepsPerRun,
			MaxTokens:  limits.MaxTokensPerRun,
			MaxElapsed: time.Duration(limits.MaxSecondsPerRun) * time.Second,
		},
		Tools:      reg,
		Env:        &tool.Env{ProjectID: prj.ID, AgentID: run.ID},
		Compaction: comp,
		OnEvent: func(ev *domain.AgentEvent) {
			if err := o.store.AppendAgentEvent(ctx, ev); err != nil {
				eventErr = err
			} else if opts.Publish != nil {
				opts.Publish(ev)
			}
		},
	})

	ended := time.Now().UTC()
	run.EndedAt = &ended
	if res != nil {
		run.StopReason = res.StopReason
		run.TokensIn = res.TokensIn
		run.TokensOut = res.TokensOut
	}
	if ctx.Err() != nil {
		run.Status = "cancelled"
	} else if err != nil || eventErr != nil {
		run.Status = "failed"
	} else {
		run.Status = "completed"
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return run, res, errors.Join(err, eventErr, o.store.UpdateAgentRun(saveCtx, run))
}

type createTicketTool struct {
	orch    *Orchestrator
	prj     *domain.Project
	convID  string
	inbound channel.InboundMessage
	record  func(action, ticketID string)
}

func (t *createTicketTool) Name() string { return "create_ticket" }
func (t *createTicketTool) Description() string {
	return "为当前群聊问题创建新工单并唤醒工单 Agent 排查"
}
func (t *createTicketTool) Permission() tool.Permission { return tool.PermTicketMutate }
func (t *createTicketTool) Yields() bool                { return false }
func (t *createTicketTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"},"summary":{"type":"string"},"priority":{"type":"string"},"kind":{"type":"string"}},"required":["title"]}`)
}
func (t *createTicketTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Title    string `json:"title"`
		Summary  string `json:"summary"`
		Priority string `json:"priority"`
		Kind     string `json:"kind"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if strings.TrimSpace(in.Title) == "" {
		return tool.Result{Output: "title is required", IsError: true}, nil
	}
	if in.Priority == "" {
		in.Priority = "P3"
	}
	if in.Kind != "quick" {
		in.Kind = "normal"
	}
	num, err := t.orch.store.NextTicketNumber(ctx, t.prj.ID, t.prj.Key)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	var snapshots []domain.RepoSnapshot
	if t.orch.OnSnapshotRepos != nil {
		snapshots = t.orch.OnSnapshotRepos(ctx, t.prj)
	}
	now := time.Now().UTC()
	srcChannel := strings.TrimSpace(t.inbound.Channel)
	if srcChannel == "" {
		srcChannel = "dingtalk"
	}
	tk := &domain.Ticket{
		ID:               domain.NewID("tkt"),
		ProjectID:        t.prj.ID,
		Number:           num,
		Title:            strings.TrimSpace(in.Title),
		Summary:          strings.TrimSpace(in.Summary),
		Status:           domain.TicketStatusInvestigating,
		HandlingMode:     domain.HandlingModeAI,
		Kind:             in.Kind,
		Priority:         in.Priority,
		Category:         "unknown",
		IssueKind:        domain.IssueKindNone,
		ReporterID:       t.inbound.SenderID,
		ReporterName:     t.inbound.SenderName,
		ConversationID:   t.convID,
		SourceChannel:    srcChannel,
		ConversationType: string(t.inbound.ConvType),
		RepoSnapshots:    snapshots,
		LastActivityAt:   now,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	statusPayload, _ := json.Marshal(map[string]any{"to": tk.Status, "reason": "dingtalk_dispatcher_created"})
	evStatus := &domain.TicketEvent{
		ID:           domain.NewID("tevt"),
		TicketID:     tk.ID,
		Type:         "status_changed",
		Actor:        "agent:dispatcher",
		Payload:      statusPayload,
		CreatedAt:    now,
		AgentTrigger: "ticket.created",
	}
	msgPayload, _ := json.Marshal(map[string]any{
		"platform_msg_id": t.inbound.PlatformMsgID,
		"sender_id":       t.inbound.SenderID,
		"sender_name":     t.inbound.SenderName,
		"text":            t.inbound.Text,
	})
	evMsg := &domain.TicketEvent{
		ID:        domain.NewID("tevt"),
		TicketID:  tk.ID,
		Type:      "im_message",
		Actor:     "im:" + t.inbound.SenderID,
		Payload:   msgPayload,
		CreatedAt: now,
	}
	if err := t.orch.store.CreateTicket(ctx, tk, evStatus, evMsg); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	t.record("created", tk.ID)
	out, _ := json.Marshal(map[string]string{
		"ticket_id":     tk.ID,
		"ticket_number": tk.Number,
		"status":        string(tk.Status),
	})
	return tool.Result{Output: string(out)}, nil
}

type appendToTicketTool struct {
	orch    *Orchestrator
	inbound channel.InboundMessage
	record  func(action, ticketID string)
}

func (t *appendToTicketTool) Name() string { return "append_to_ticket" }
func (t *appendToTicketTool) Description() string {
	return "将当前群聊补充信息归入已有工单；若工单处于人工接管模式则仅静默存档"
}
func (t *appendToTicketTool) Permission() tool.Permission { return tool.PermTicketMutate }
func (t *appendToTicketTool) Yields() bool                { return false }
func (t *appendToTicketTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"ticket_id":{"type":"string"},"text":{"type":"string"}},"required":["ticket_id"]}`)
}
func (t *appendToTicketTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		TicketID string `json:"ticket_id"`
		Text     string `json:"text"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	tk, err := t.orch.store.GetTicket(ctx, in.TicketID)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	text := strings.TrimSpace(in.Text)
	if text == "" {
		text = t.inbound.Text
	}
	now := time.Now().UTC()
	payload, _ := json.Marshal(map[string]any{
		"platform_msg_id": t.inbound.PlatformMsgID,
		"sender_id":       t.inbound.SenderID,
		"sender_name":     t.inbound.SenderName,
		"text":            text,
	})
	ev := &domain.TicketEvent{
		ID:        domain.NewID("tevt"),
		TicketID:  tk.ID,
		Type:      "im_message",
		Actor:     "im:" + t.inbound.SenderID,
		Payload:   payload,
		CreatedAt: now,
	}
	if tk.HandlingMode == domain.HandlingModeHuman {
		if err := t.orch.store.AppendTicketEvent(ctx, ev); err != nil {
			return tool.Result{Output: err.Error(), IsError: true}, nil
		}
		t.record("appended_silent", tk.ID)
		return tool.Result{Output: "appended silently; ticket is in human handling mode (DO NOT reply)"}, nil
	}
	if tk.Status == domain.TicketStatusWaitingInfo {
		if err := ticket.Transition(tk, domain.TicketStatusInvestigating, now); err != nil {
			return tool.Result{Output: err.Error(), IsError: true}, nil
		}
	} else {
		tk.LastActivityAt = now
		tk.UpdatedAt = now
	}
	ev.AgentTrigger = "ticket.message_appended"
	if err := t.orch.store.UpdateTicket(ctx, tk, ev); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	t.record("appended", tk.ID)
	return tool.Result{Output: "appended and dispatched to ticket agent"}, nil
}

type queryTicketTool struct {
	store     store.Store
	projectID string
}

func (t *queryTicketTool) Name() string { return "query_ticket" }
func (t *queryTicketTool) Description() string {
	return "按工单 ID 或工单号查询当前状态、处理模式与非技术建议"
}
func (t *queryTicketTool) Permission() tool.Permission { return tool.PermReadOnly }
func (t *queryTicketTool) Yields() bool                { return false }
func (t *queryTicketTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"ticket_id":{"type":"string"},"ticket_number":{"type":"string"}}}`)
}
func (t *queryTicketTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		TicketID     string `json:"ticket_id"`
		TicketNumber string `json:"ticket_number"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	var tk *domain.Ticket
	if in.TicketID != "" {
		found, err := t.store.GetTicket(ctx, in.TicketID)
		if err == nil {
			tk = found
		}
	} else if in.TicketNumber != "" {
		items, err := t.store.ListTickets(ctx, store.TicketFilter{ProjectID: t.projectID})
		if err == nil {
			for _, item := range items {
				if strings.EqualFold(item.Number, strings.TrimSpace(in.TicketNumber)) {
					tk = item
					break
				}
			}
		}
	}
	if tk == nil {
		return tool.Result{Output: "ticket not found", IsError: true}, nil
	}
	out := map[string]any{
		"ticket_id":               tk.ID,
		"ticket_number":           tk.Number,
		"status":                  tk.Status,
		"handling_mode":           tk.HandlingMode,
		"human_handling_silenced": tk.HandlingMode == domain.HandlingModeHuman,
	}
	if tk.AIConclusion != nil && tk.HandlingMode == domain.HandlingModeAI {
		out["user_advice"] = tk.AIConclusion.UserAdvice
	}
	b, _ := json.Marshal(out)
	return tool.Result{Output: string(b)}, nil
}

type escalateTicketTool struct {
	orch   *Orchestrator
	prj    *domain.Project
	record func(action, ticketID string)
}

func (t *escalateTicketTool) Name() string { return "escalate_ticket" }
func (t *escalateTicketTool) Description() string {
	return "将工单转为人工接管（锁定 handling_mode=human，此后禁止 AI 再回复）"
}
func (t *escalateTicketTool) Permission() tool.Permission { return tool.PermTicketMutate }
func (t *escalateTicketTool) Yields() bool                { return false }
func (t *escalateTicketTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"ticket_id":{"type":"string"},"reason":{"type":"string"}},"required":["ticket_id","reason"]}`)
}
func (t *escalateTicketTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		TicketID string `json:"ticket_id"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	tk, err := t.orch.store.GetTicket(ctx, in.TicketID)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	now := time.Now().UTC()
	if err := ticket.Transition(tk, domain.TicketStatusEscalated, now); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	payload, _ := json.Marshal(map[string]any{"to": tk.Status, "reason": in.Reason})
	ev := &domain.TicketEvent{
		ID: domain.NewID("tevt"), TicketID: tk.ID, Type: "status_changed", Actor: "agent:dispatcher",
		Payload: payload, CreatedAt: now,
	}
	if err := t.orch.store.UpdateTicket(ctx, tk, ev); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	t.record("escalated", tk.ID)
	if t.orch.OnTicketEscalated != nil {
		t.orch.OnTicketEscalated(ctx, t.prj, tk, in.Reason)
	}
	return tool.Result{Output: "ticket escalated to human"}, nil
}

type closeTicketTool struct {
	orch   *Orchestrator
	record func(action, ticketID string)
}

func (t *closeTicketTool) Name() string { return "close_ticket" }
func (t *closeTicketTool) Description() string {
	return "提问人确认问题已解决后关闭工单并触发知识沉淀"
}
func (t *closeTicketTool) Permission() tool.Permission { return tool.PermTicketMutate }
func (t *closeTicketTool) Yields() bool                { return false }
func (t *closeTicketTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"ticket_id":{"type":"string"},"reason":{"type":"string"}},"required":["ticket_id"]}`)
}
func (t *closeTicketTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		TicketID string `json:"ticket_id"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	tk, err := t.orch.store.GetTicket(ctx, in.TicketID)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	now := time.Now().UTC()
	if err := ticket.Transition(tk, domain.TicketStatusClosed, now); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	tk.Resolution = "reporter_confirmed"
	payload, _ := json.Marshal(map[string]any{"to": tk.Status, "reason": in.Reason})
	ev := &domain.TicketEvent{
		ID: domain.NewID("tevt"), TicketID: tk.ID, Type: "status_changed", Actor: "agent:dispatcher",
		Payload: payload, CreatedAt: now,
	}
	if err := t.orch.store.UpdateTicket(ctx, tk, ev); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	t.record("closed", tk.ID)
	if t.orch.OnTicketClosed != nil {
		t.orch.OnTicketClosed(tk.ID)
	}
	return tool.Result{Output: "ticket closed"}, nil
}

func ticketSourceLabel(t *domain.Ticket) string {
	switch t.SourceChannel {
	case "web":
		return "Web"
	case "dingtalk":
		if t.ConversationType == string(channel.ConvDirect) {
			return "钉钉单聊"
		}
		return "钉钉群聊"
	default:
		if t.ConversationID != "" {
			if t.ConversationType == string(channel.ConvDirect) {
				return "钉钉单聊"
			}
			return "钉钉群聊"
		}
		return "Web"
	}
}

// GuardedReplyTool wraps channel.Sender with OutboundGuard to enforce human-mode silence and non-tech replies.
type GuardedReplyTool struct {
	Store         store.Store
	Sender        channel.Sender
	Guard         *channel.OutboundGuard
	ConvID        string
	PublicBaseURL string
}

func (t *GuardedReplyTool) Name() string { return "reply" }
func (t *GuardedReplyTool) Description() string {
	return "向当前群聊发送非技术视角的回复消息（受 OutboundGuard 保护）"
}
func (t *GuardedReplyTool) Permission() tool.Permission { return tool.PermIMSend }
func (t *GuardedReplyTool) Yields() bool                { return true }
func (t *GuardedReplyTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"ticket_id":{"type":"string"},"text":{"type":"string"},"mention_ids":{"type":"array","items":{"type":"string"}}},"required":["text"]}`)
}

func (t *GuardedReplyTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		TicketID   string   `json:"ticket_id"`
		Text       string   `json:"text"`
		MentionIDs []string `json:"mention_ids"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	var tk *domain.Ticket
	if in.TicketID != "" && t.Store != nil {
		tk, _ = t.Store.GetTicket(ctx, in.TicketID)
	}
	text := in.Text
	if url := config.PublicTicketURL(t.PublicBaseURL, in.TicketID); url != "" && !strings.Contains(text, url) {
		text = strings.TrimRight(text, "\n") + "\n\n工单链接：" + url
	}
	if err := t.Guard.Check(tk, text, false); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	msgID, err := t.Sender.SendText(ctx, t.ConvID, text, in.MentionIDs)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	return tool.Result{Output: "sent:" + msgID, Yields: true}, nil
}
