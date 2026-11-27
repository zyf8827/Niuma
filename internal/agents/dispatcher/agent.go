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
	return BuildWorkbenchContextForConversation(prj, mem, activeTickets, windowMessages, publicBase, inferConvType(activeTickets, windowMessages))
}

// BuildWorkbenchContextForConversation builds the Dispatcher system prompt tailored to group or direct chat semantics.
func BuildWorkbenchContextForConversation(prj *domain.Project, mem *memory.Manager, activeTickets []*domain.Ticket, windowMessages []channel.InboundMessage, publicBase string, convType channel.ConvType) string {
	var b strings.Builder
	b.WriteString("你是 Mendora 的调度管理 Agent（Dispatcher），是唯一允许在 IM 中对外发言的 Agent。\n")
	if convType == channel.ConvDirect {
		b.WriteString("当前会话类型：1 对 1 单聊。\n")
	} else {
		b.WriteString("当前会话类型：群聊。\n")
	}
	b.WriteString("硬约束：\n")
	b.WriteString("1. 对外回复严禁出现代码路径、SQL、堆栈等技术术语，只给清晰易懂的业务建议。\n")
	b.WriteString("2. 凡 handling_mode=human 的工单（已转人工/人工接管），严禁发送任何回复消息。\n")
	b.WriteString("3. 收到新问题时先调用 create_ticket 建单，再调用 reply 用非技术语言回复受理结果；补充已有工单先调用 append_to_ticket，再酌情 reply；查询进度用 query_ticket；确认解决用 close_ticket；要求转人工用 escalate_ticket。\n")
	b.WriteString("4. 看板给出了工单链接时，对外回复提到该工单要附上这个链接，不要编造其它网址；没有给出链接时不要写网址。\n")
	b.WriteString("5. 回溯窗口里紧挨着的连续消息属于同一次来访，同一件事只建一张工单。\n")
	if convType == channel.ConvDirect {
		b.WriteString("6. 单聊隔离规则：当前为 1 对 1 单聊，只处理当前提问人自己的工单，绝不跨人合并工单；回复时直接回复当前用户即可，无需 @ 任何人。\n\n")
	} else {
		b.WriteString("6. 群聊归并规则：群聊中多人可能围绕同一个问题提出反馈、补充现象或追问。请结合近期回溯窗口与工单看板综合判断：若当前消息与看板中某张进行中工单属于同一问题（即便是不同人发送），应优先调用 append_to_ticket 合并到该工单，系统会自动将发言人关联为该工单的相关讨论人；若是独立的新问题，再调用 create_ticket 建单（若回溯窗口中有多人共同讨论同一新问题，可在 participant_ids 中一并传入相关讨论人 ID）。\n")
		b.WriteString("7. 群聊回复规则：调用 reply 时传入对应 ticket_id，系统会自动 @ 该工单关联的所有相关讨论人。\n\n")
	}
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
			fmt.Fprintf(&b, "- %s (ID:%s) | 来源:%s | 状态:%s | 模式:%s | 上报人:%s", t.Number, t.ID, srcLabel, t.Status, t.HandlingMode, t.ReporterName)
			if participants := formatTicketParticipants(t); participants != "" {
				fmt.Fprintf(&b, " | 相关人:%s", participants)
			}
			fmt.Fprintf(&b, " | %s", t.Title)
			if url := config.PublicTicketURL(publicBase, t.ID); url != "" {
				fmt.Fprintf(&b, " | 链接:%s", url)
			}
			b.WriteByte('\n')
		}
	}
	if convType == channel.ConvDirect {
		b.WriteString("\n## 近期单聊回溯窗口\n")
	} else {
		b.WriteString("\n## 近期群聊回溯窗口\n")
	}
	for _, m := range windowMessages {
		atFlag := ""
		if m.MentionsBot {
			atFlag = " [@BOT]"
		}
		senderLabel := m.SenderName
		if m.SenderID != "" {
			if senderLabel != "" {
				senderLabel = fmt.Sprintf("%s(ID:%s)", senderLabel, m.SenderID)
			} else {
				senderLabel = m.SenderID
			}
		}
		fmt.Fprintf(&b, "- [%s] %s%s: %s\n", m.SentAt.Format("15:04:05"), senderLabel, atFlag, m.Text)
	}
	return b.String()
}

func inferConvType(activeTickets []*domain.Ticket, windowMessages []channel.InboundMessage) channel.ConvType {
	for i := len(windowMessages) - 1; i >= 0; i-- {
		if windowMessages[i].ConvType != "" {
			return windowMessages[i].ConvType
		}
	}
	for _, t := range activeTickets {
		if t.ConversationType != "" {
			return channel.ConvType(t.ConversationType)
		}
	}
	return channel.ConvGroup
}

func formatTicketParticipants(t *domain.Ticket) string {
	if t == nil || len(t.Participants) == 0 {
		return ""
	}
	parts := make([]string, 0, len(t.Participants))
	for _, p := range t.Participants {
		if p.Name != "" && p.ID != "" {
			parts = append(parts, fmt.Sprintf("%s(%s)", p.Name, p.ID))
		} else if p.Name != "" {
			parts = append(parts, p.Name)
		} else if p.ID != "" {
			parts = append(parts, p.ID)
		}
	}
	return strings.Join(parts, ", ")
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
		&createTicketTool{orch: o, prj: prj, convID: convID, inbound: inbound, window: windowMessages, record: record},
		&appendToTicketTool{orch: o, prj: prj, convID: convID, inbound: inbound, window: windowMessages, record: record},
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
			ConvType:      inbound.ConvType,
			PublicBaseURL: o.PublicBaseURL,
		})
	}
	reg := tool.NewRegistry(toolsList...)

	convLabel := "群聊"
	if inbound.ConvType == channel.ConvDirect {
		convLabel = "单聊"
	}
	userPrompt := fmt.Sprintf("收到%s消息（会话 %s，发送人 %s / ID:%s，消息ID:%s）：\n%s",
		convLabel, convID, inbound.SenderName, inbound.SenderID, inbound.PlatformMsgID, inbound.Text)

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
		System:      BuildWorkbenchContextForConversation(prj, o.mem, activeTickets, windowMessages, o.PublicBaseURL, inbound.ConvType),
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
	window  []channel.InboundMessage
	record  func(action, ticketID string)
}

func (t *createTicketTool) Name() string { return "create_ticket" }
func (t *createTicketTool) Description() string {
	return "为当前会话问题创建新工单并唤醒工单 Agent 排查；群聊中可传入 participant_ids 关联共同讨论该问题的成员"
}
func (t *createTicketTool) Permission() tool.Permission { return tool.PermTicketMutate }
func (t *createTicketTool) Yields() bool                { return false }
func (t *createTicketTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"},"summary":{"type":"string"},"priority":{"type":"string"},"kind":{"type":"string"},"participant_ids":{"type":"array","items":{"type":"string"},"description":"群聊中共同讨论该问题的成员平台 ID（单聊忽略）"}},"required":["title"]}`)
}
func (t *createTicketTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Title          string   `json:"title"`
		Summary        string   `json:"summary"`
		Priority       string   `json:"priority"`
		Kind           string   `json:"kind"`
		ParticipantIDs []string `json:"participant_ids"`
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
	tk.AddParticipant(t.inbound.SenderID, t.inbound.SenderName)
	if t.inbound.ConvType != channel.ConvDirect {
		for _, pid := range in.ParticipantIDs {
			tk.AddParticipant(pid, lookupSenderName(t.window, pid))
		}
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
	out, _ := json.Marshal(map[string]any{
		"ticket_id":       tk.ID,
		"ticket_number":   tk.Number,
		"status":          string(tk.Status),
		"participant_ids": tk.ParticipantIDs(),
	})
	return tool.Result{Output: string(out)}, nil
}

type appendToTicketTool struct {
	orch    *Orchestrator
	prj     *domain.Project
	convID  string
	inbound channel.InboundMessage
	window  []channel.InboundMessage
	record  func(action, ticketID string)
}

func (t *appendToTicketTool) Name() string { return "append_to_ticket" }
func (t *appendToTicketTool) Description() string {
	return "将当前会话补充信息归入已有工单并关联发言人为相关讨论人；单聊不可跨人合并，人工接管模式仅静默存档"
}
func (t *appendToTicketTool) Permission() tool.Permission { return tool.PermTicketMutate }
func (t *appendToTicketTool) Yields() bool                { return false }
func (t *appendToTicketTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"ticket_id":{"type":"string"},"text":{"type":"string"},"participant_ids":{"type":"array","items":{"type":"string"},"description":"群聊中本次一并关联的其他讨论人 ID（单聊忽略）"}},"required":["ticket_id"]}`)
}
func (t *appendToTicketTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		TicketID       string   `json:"ticket_id"`
		Text           string   `json:"text"`
		ParticipantIDs []string `json:"participant_ids"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	tk, err := t.orch.store.GetTicket(ctx, in.TicketID)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if t.prj != nil && tk.ProjectID != t.prj.ID {
		return tool.Result{Output: "ticket belongs to another project", IsError: true}, nil
	}
	if t.convID != "" && tk.ConversationID != "" && tk.ConversationID != t.convID {
		return tool.Result{Output: "cannot merge message into a ticket from another conversation", IsError: true}, nil
	}
	if t.inbound.ConvType == channel.ConvDirect || tk.ConversationType == string(channel.ConvDirect) {
		if tk.ConversationType != "" && t.inbound.ConvType != "" && tk.ConversationType != string(t.inbound.ConvType) {
			return tool.Result{Output: "cannot merge direct and group conversations", IsError: true}, nil
		}
		if t.inbound.SenderID != "" && tk.ReporterID != "" && tk.ReporterID != t.inbound.SenderID {
			return tool.Result{Output: "cannot merge direct chat messages from different users into the same ticket", IsError: true}, nil
		}
	}
	text := strings.TrimSpace(in.Text)
	if text == "" {
		text = t.inbound.Text
	}
	now := time.Now().UTC()
	participantsChanged := tk.AddParticipant(t.inbound.SenderID, t.inbound.SenderName)
	if t.inbound.ConvType != channel.ConvDirect && tk.ConversationType != string(channel.ConvDirect) {
		for _, pid := range in.ParticipantIDs {
			if tk.AddParticipant(pid, lookupSenderName(t.window, pid)) {
				participantsChanged = true
			}
		}
	}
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
		if participantsChanged {
			tk.LastActivityAt = now
			tk.UpdatedAt = now
			if err := t.orch.store.UpdateTicket(ctx, tk, ev); err != nil {
				return tool.Result{Output: err.Error(), IsError: true}, nil
			}
		} else if err := t.orch.store.AppendTicketEvent(ctx, ev); err != nil {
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

func lookupSenderName(window []channel.InboundMessage, senderID string) string {
	senderID = strings.TrimSpace(senderID)
	if senderID == "" {
		return ""
	}
	for i := len(window) - 1; i >= 0; i-- {
		if strings.TrimSpace(window[i].SenderID) == senderID && strings.TrimSpace(window[i].SenderName) != "" {
			return strings.TrimSpace(window[i].SenderName)
		}
	}
	return ""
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
	ConvType      channel.ConvType
	PublicBaseURL string
}

func (t *GuardedReplyTool) Name() string { return "reply" }
func (t *GuardedReplyTool) Description() string {
	return "向当前会话发送非技术视角的回复消息（受 OutboundGuard 保护；群聊传入 ticket_id 时会自动 @ 工单所有相关讨论人）"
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
	mentions := mergeReplyMentions(t.ConvType, tk, in.MentionIDs)
	msgID, err := t.Sender.SendText(ctx, t.ConvID, text, mentions)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	return tool.Result{Output: "sent:" + msgID, Yields: true}, nil
}

func mergeReplyMentions(convType channel.ConvType, tk *domain.Ticket, explicit []string) []string {
	if convType == channel.ConvDirect || (tk != nil && tk.ConversationType == string(channel.ConvDirect)) {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	if tk != nil {
		for _, id := range tk.ParticipantIDs() {
			add(id)
		}
	}
	for _, id := range explicit {
		add(id)
	}
	return out
}
