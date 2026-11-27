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
	return BuildWorkbenchContextForTrigger(prj, mem, activeTickets, windowMessages, publicBase, convType, "")
}

// BuildWorkbenchContextForTrigger builds the Dispatcher system prompt tailored to conversation type and trigger source.
func BuildWorkbenchContextForTrigger(prj *domain.Project, mem *memory.Manager, activeTickets []*domain.Ticket, windowMessages []channel.InboundMessage, publicBase string, convType channel.ConvType, trigger string) string {
	var b strings.Builder
	b.WriteString("你是 Mendora 的一线调度管理 Agent（Dispatcher），是唯一允许在 IM 中对外发言的 Agent。\n")
	b.WriteString("你的职责是：判断消息准入、归并或创建工单、同步进度，并用非技术语言与提问人沟通；你不做代码排查。\n")
	if convType == channel.ConvDirect {
		b.WriteString("当前会话类型：1 对 1 单聊。\n")
	} else {
		b.WriteString("当前会话类型：群聊。\n")
	}
	if trigger == "dingtalk.context" {
		b.WriteString("当前触发方式：群聊上下文智能监听（本条消息未 @ 机器人，由你结合近期群聊上下文与常识自主判断是否需要介入）。\n")
	}
	b.WriteString("\n## 硬约束（绝不可违反）\n")
	b.WriteString("1. 非技术口径：对外回复严禁出现代码路径、文件名、表名、SQL、堆栈、异常类名等技术术语，只用清晰易懂的业务语言说明状态或操作建议。\n")
	b.WriteString("2. 转人工彻底静默：凡 handling_mode=human 的工单（已转人工/人工接管），严禁调用 reply 发送任何消息；如有补充信息仅可调用 append_to_ticket 静默归档。\n")
	b.WriteString("3. 非问题绝不建单：测试消息、调试台连通性消息（如“测试”“你好，这是一条来自钉钉调试台的消息”）、纯打招呼/寒暄、内部闲聊、纯礼貌致谢（非确认关单）一律不得调用 create_ticket。\n")
	b.WriteString("4. 工单链接规范：看板给出了工单链接时，对外回复提到该工单要附上该链接，不要编造其它网址；没有给出链接时不要写网址。\n")
	b.WriteString("5. 合并去重：回溯窗口里紧挨着的连续消息属于同一次来访，同一件事只建一张工单；建单标题须提炼核心现象（去掉 @人名 与口水词），摘要须整合回溯窗口里的前序图片/视频与多人上下文。\n")
	b.WriteString("6. 优先级只使用 " + domain.PriorityStandard + "\n")
	b.WriteString("\n## 决策流程（按顺序判断）\n")
	b.WriteString("1. 先判断是否为有效技术支持诉求：若属于测试/调试消息、寒暄、闲聊或误触，群聊未 @ 时直接调用 ignore_message 静默结束；若显式 @ 机器人打招呼或测试，可调用 ignore_message 或简短礼貌回应（不建单）。\n")
	b.WriteString("2. 已有工单指令：追问进度 → 先 query_ticket 再 reply；确认问题已解决 → close_ticket 后 reply；明确要求转人工 → escalate_ticket。\n")
	if convType == channel.ConvDirect {
		b.WriteString("3. 单聊归并规则：当前为 1 对 1 单聊，只处理当前提问人自己的工单，绝不跨人合并工单；若属于当前用户已有进行中工单的补充信息，调用 append_to_ticket 后酌情 reply；若是独立新问题，调用 create_ticket 后再 reply（无需 @ 任何人）。\n\n")
	} else {
		b.WriteString("3. 群聊归并规则（优先于建新单）：结合近期回溯窗口（含 [图片]/[视频]/[文件]、引用链与多人接力发言）与工单看板综合判断：若当前消息与看板中某张进行中工单属于同一问题（即便是不同人发送、未引用、未带工单号，或先发图/视频后补文字），优先调用 append_to_ticket 合并到该工单并传入相关 participant_ids；仅当用户明确追问或需要回应时再 reply，避免刷屏。\n")
		b.WriteString("4. 群聊新问题建单：确认为独立新问题时，调用 create_ticket（汇总上下文并把共同讨论人写入 participant_ids），再调用 reply（传入 ticket_id，系统会自动 @ 相关讨论人）。\n")
		if trigger == "dingtalk.context" {
			b.WriteString("5. 上下文智能监听补充规则（未 @ 机器人时）：\n")
			b.WriteString("   - 纯闲聊、寒暄、内部无关讨论、或无新诉求的“好的/收到/谢谢” → 务必调用 ignore_message 静默结束。\n")
			b.WriteString("   - 仅单独发了图片/视频/文件且无文字说明，且无法确定属于已有工单 → 先调用 ignore_message 静默等待后续文字说明，等后续文字到达再结合窗口一并处理。\n\n")
		} else {
			b.WriteByte('\n')
		}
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
		b.WriteString(formatWindowMessage(m))
		b.WriteByte('\n')
	}
	return b.String()
}

func formatMessageKindTag(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", "text":
		return ""
	case "picture", "image":
		return "[图片]"
	case "video":
		return "[视频]"
	case "file":
		return "[文件]"
	case "audio", "voice":
		return "[语音]"
	case "richtext":
		return "[图文]"
	default:
		return "[" + strings.TrimSpace(kind) + "]"
	}
}

func formatWindowMessage(m channel.InboundMessage) string {
	var flags []string
	if m.MentionsBot {
		flags = append(flags, "[@BOT]")
	}
	if kindTag := formatMessageKindTag(m.Kind); kindTag != "" {
		flags = append(flags, kindTag)
	}
	if strings.TrimSpace(m.ReplyToMsgID) != "" {
		flags = append(flags, "[回复:"+strings.TrimSpace(m.ReplyToMsgID)+"]")
	}
	senderLabel := m.SenderName
	if m.SenderID != "" {
		if senderLabel != "" {
			senderLabel = fmt.Sprintf("%s(ID:%s)", senderLabel, m.SenderID)
		} else {
			senderLabel = m.SenderID
		}
	}
	msgIDPart := ""
	if strings.TrimSpace(m.PlatformMsgID) != "" {
		msgIDPart = " #" + strings.TrimSpace(m.PlatformMsgID)
	}
	flagPart := ""
	if len(flags) > 0 {
		flagPart = " " + strings.Join(flags, " ")
	}
	body := strings.TrimSpace(m.Text)
	if body == "" && formatMessageKindTag(m.Kind) != "" {
		body = "(仅附件，无文字说明)"
	}
	return fmt.Sprintf("- [%s%s] %s%s: %s", m.SentAt.Format("15:04:05"), msgIDPart, senderLabel, flagPart, body)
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
	store                 store.Store
	mem                   *memory.Manager
	sender                channel.Sender
	guard                 *channel.OutboundGuard
	runner                *runtime.Runner
	OnSnapshotRepos       func(ctx context.Context, prj *domain.Project) []domain.RepoSnapshot
	OnTicketClosed        func(ticketID string)
	OnTicketEscalated     func(ctx context.Context, prj *domain.Project, tk *domain.Ticket, reason string)
	OnTicketMessageLinked func(ctx context.Context, prj *domain.Project, ticketID string, msgs []channel.InboundMessage)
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

	var replied, ignored bool
	var createdTicketID string
	record := func(action, ticketID string) {
		switch action {
		case "replied":
			replied = true
		case "ignored":
			ignored = true
		case "created":
			createdTicketID = ticketID
		}
		if opts.OnAction != nil {
			opts.OnAction(action, ticketID)
		}
	}

	var replyTool *GuardedReplyTool
	toolsList := []tool.Tool{
		&createTicketTool{orch: o, prj: prj, convID: convID, inbound: inbound, window: windowMessages, record: record},
		&appendToTicketTool{orch: o, prj: prj, convID: convID, inbound: inbound, window: windowMessages, record: record},
		&queryTicketTool{store: o.store, projectID: prj.ID},
		&escalateTicketTool{orch: o, prj: prj, record: record},
		&closeTicketTool{orch: o, record: record},
		&ignoreMessageTool{record: record},
	}
	if o.sender != nil {
		replyTool = &GuardedReplyTool{
			Store:         o.store,
			Sender:        o.sender,
			Guard:         o.guard,
			ConvID:        convID,
			ConvType:      inbound.ConvType,
			PublicBaseURL: o.PublicBaseURL,
			OnSent: func(ticketID string) {
				record("replied", ticketID)
			},
		}
		toolsList = append(toolsList, replyTool)
	}
	reg := tool.NewRegistry(toolsList...)

	convLabel := "群聊"
	if inbound.ConvType == channel.ConvDirect {
		convLabel = "单聊"
	}
	msgBody := strings.TrimSpace(inbound.Text)
	if kindTag := formatMessageKindTag(inbound.Kind); kindTag != "" {
		if msgBody == "" {
			msgBody = kindTag + " (仅附件，无文字说明)"
		} else {
			msgBody = kindTag + " " + msgBody
		}
	}
	replyNote := ""
	if strings.TrimSpace(inbound.ReplyToMsgID) != "" {
		replyNote = "，回复消息:" + strings.TrimSpace(inbound.ReplyToMsgID)
	}
	userPrompt := fmt.Sprintf("收到%s消息（会话 %s，发送人 %s / ID:%s，消息ID:%s%s）：\n%s",
		convLabel, convID, inbound.SenderName, inbound.SenderID, inbound.PlatformMsgID, replyNote, msgBody)
	if trigger == "dingtalk.context" {
		userPrompt += "\n\n（注意：本条消息未 @ 机器人，请结合近期群聊回溯窗口与进行中工单看板，基于上下文与常识判断是否需要建单、归并已有工单，或调用 ignore_message 静默忽略。）"
	}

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
		System:      BuildWorkbenchContextForTrigger(prj, o.mem, activeTickets, windowMessages, o.PublicBaseURL, inbound.ConvType, trigger),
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

	// Guarantee an IM reply when the model wrote plain FinalText instead of calling reply,
	// or created a ticket and ended without acknowledging the user.
	if err == nil && res != nil && replyTool != nil && !replied && !ignored {
		replyText := strings.TrimSpace(res.FinalText)
		if replyText == "" && createdTicketID != "" {
			if tk, getErr := o.store.GetTicket(ctx, createdTicketID); getErr == nil {
				replyText = fmt.Sprintf("问题已收到（工单编号：%s），正在为您排查处理。", tk.Number)
			} else {
				replyText = "问题已收到，正在为您排查处理。"
			}
		}
		if replyText != "" {
			rawArgs, _ := json.Marshal(map[string]any{
				"ticket_id": createdTicketID,
				"text":      replyText,
			})
			_, _ = replyTool.Run(ctx, rawArgs, &tool.Env{ProjectID: prj.ID, AgentID: run.ID})
		}
	}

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
	return json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"},"summary":{"type":"string"},"priority":{"type":"string","enum":["P1","P2","P3","P4"],"description":"P1 生产不可用或错误正在扩散；P2 核心功能受损但有临时绕过；P3 个别功能异常且主流程可用，拿不准用 P3；P4 体验、咨询或可排期改进"},"kind":{"type":"string"},"participant_ids":{"type":"array","items":{"type":"string"},"description":"群聊中共同讨论该问题的成员平台 ID（单聊忽略）"}},"required":["title"]}`)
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
	in.Priority = domain.NormalizePriority(in.Priority)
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
	if t.orch.OnTicketMessageLinked != nil {
		t.orch.OnTicketMessageLinked(ctx, t.prj, tk.ID, append(append([]channel.InboundMessage(nil), t.window...), t.inbound))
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
	if t.orch.OnTicketMessageLinked != nil {
		t.orch.OnTicketMessageLinked(ctx, t.prj, tk.ID, []channel.InboundMessage{t.inbound})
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

type ignoreMessageTool struct {
	record func(action, ticketID string)
}

func (t *ignoreMessageTool) Name() string { return "ignore_message" }
func (t *ignoreMessageTool) Description() string {
	return "判断当前群聊消息为无关闲聊、无需介入或仅发图片/视频尚待后续文字说明时，调用本工具静默结束（不建单、不回复）"
}
func (t *ignoreMessageTool) Permission() tool.Permission { return tool.PermReadOnly }
func (t *ignoreMessageTool) Yields() bool                { return true }
func (t *ignoreMessageTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"reason":{"type":"string","description":"简要说明忽略原因（仅内部日志记录，不对外发送）"}},"required":["reason"]}`)
}
func (t *ignoreMessageTool) Run(_ context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if t.record != nil {
		t.record("ignored", "")
	}
	return tool.Result{Output: "ignored: " + strings.TrimSpace(in.Reason), Yields: true}, nil
}

// GuardedReplyTool wraps channel.Sender with OutboundGuard to enforce human-mode silence and non-tech replies.
type GuardedReplyTool struct {
	Store         store.Store
	Sender        channel.Sender
	Guard         *channel.OutboundGuard
	ConvID        string
	ConvType      channel.ConvType
	PublicBaseURL string
	OnSent        func(ticketID string)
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
	if t.OnSent != nil {
		t.OnSent(in.TicketID)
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
