package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"niuma/internal/agents/qa"
	"niuma/internal/channel"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/harness/memory"
	"niuma/internal/harness/runtime"
	"niuma/internal/harness/tool"
	"niuma/internal/knowledge/builtin"
	"niuma/internal/store"
	"niuma/internal/ticket"
)

// BuildSystemPrompt builds the byte-stable Dispatcher system prompt for a project.
// Per-event dynamic fields (conversation type, trigger mode, active ticket board, lookback window)
// are kept out of the system prompt so all calls in the same project share one KV-cache prefix.
func BuildSystemPrompt(prj *domain.Project, mem *memory.Manager) string {
	var b strings.Builder
	b.WriteString("你是 NiuMa 的一线调度管理 Agent（Dispatcher），是唯一允许在 IM 中对外发言的 Agent。\n")
	b.WriteString("你的职责是：判断消息准入、归并或创建工单、同步进度，并用非技术语言与提问人沟通；你不做代码排查。\n")
	b.WriteString("\n## 硬约束（绝不可违反）\n")
	b.WriteString("1. 非技术口径：对外回复严禁出现代码路径、文件名、表名、SQL、堆栈、异常类名等技术术语，只用清晰易懂的业务语言说明状态或操作建议。\n")
	b.WriteString("2. 转人工彻底静默：凡 handling_mode=human 的工单（已转人工/人工接管），严禁调用 reply 发送任何消息；如有补充信息仅可调用 append_to_ticket 静默归档，或调用 ignore_message 静默结束。\n")
	b.WriteString("3. 非问题绝不建单：测试消息、调试台连通性消息（如“测试”“你好，这是一条来自钉钉调试台的消息”）、纯打招呼/寒暄、内部闲聊、纯礼貌致谢（非确认关单），以及未提供新线索的纯催问进展，一律不得调用 create_ticket。\n")
	b.WriteString("4. 主动触发必回应、闲聊不接话茬：凡私聊或群聊主动 @ 机器人（除关联已转人工 handling_mode=human 工单外），严禁静默忽略；收到闲聊、寒暄、打招呼或测试消息时，必须调用 reply 礼貌回应，但绝不能接话茬或顺着闲聊话题展开讨论（不要附和天气、吃饭、玩笑等日常话题），只需简要说明自己的本职工作（负责受理系统技术支持问题、建单排查、同步工单进展）并引导对方如有问题可直接描述现象或提供工单号。\n")
	b.WriteString("5. 工单链接规范：回复关联工单时传入 ticket_id，系统会附上工单链接；回复正文不要写工单网址。\n")
	b.WriteString("6. 合并去重：回溯窗口里紧挨着的连续消息属于同一次来访，同一件事只建一张工单；建单标题须提炼核心现象（去掉 @人名 与口水词），摘要须整合回溯窗口里的前序图片/视频与多人上下文。\n")
	b.WriteString("7. 优先级只使用 " + domain.PriorityStandard + "\n")
	b.WriteString("\n## 决策流程（按顺序判断）\n")
	b.WriteString("1. 已有工单指令或追问进展（优先检查）：\n")
	b.WriteString("   - 若相关人员主动 @ 机器人或私聊询问已有工单进展（即便没有提供新线索、未带工单号，只是问“查得怎么样了/好了没/什么进展/催一下”），结合看板与回溯窗口定位对应工单：\n")
	b.WriteString("     * 若工单处于 handling_mode=human（已转人工）：保持彻底静默，严禁调用 reply。\n")
	b.WriteString("     * 若工单处于 handling_mode=ai：不要建新单，且在未提供新线索时不要调用 append_to_ticket（避免打断正在进行的排查）；先调用 query_ticket 获取最新进展，再必须调用 reply（传入 ticket_id）用非技术语言清晰回复当前进度。\n")
	b.WriteString("   - 确认问题已解决 → close_ticket 后 reply；明确要求转人工 → escalate_ticket。\n")
	b.WriteString("2. 非问题消息（闲聊 / 打招呼 / 寒暄 / 测试 / 纯致谢）：\n")
	b.WriteString("   - 群聊未 @ 机器人（上下文智能监听）：直接调用 ignore_message 静默结束。\n")
	b.WriteString("   - 私聊或群聊主动 @ 机器人（且非关联 handling_mode=human 工单）：严禁建单、严禁静默忽略；必须调用 reply 简短礼貌回应，不要接话茬，只需说明自己的本职工作即可。\n")
	b.WriteString("2.5 知识问答：先完成下述单聊与群聊的既有工单归并判断。确认属于独立的使用咨询、操作指引或可能已有说明的轻量问题时，单独调用 ask_qa。该工具负责完成回复或转工单。明确要求建单、明显故障或明确需要源码或日志排查时，走现有建单流程。\n")
	b.WriteString("3. 单聊归并规则（当前会话为 1 对 1 单聊时适用）：只处理当前提问人自己的工单，绝不跨人合并工单；若属于当前用户已有进行中工单的新线索或补充信息，调用 append_to_ticket 后调用 reply 确认已收到；若是独立新问题，按知识问答规则分流，否则直接调用 create_ticket（工具建单后会自动立即回复确认受理并结束本轮，无需重复调用 reply）。\n")
	b.WriteString("4. 群聊归并规则（当前会话为群聊时适用，优先于建新单）：结合近期回溯窗口（含 [图片]/[视频]/[文件]、引用链与多人接力发言）与工单看板综合判断：若当前消息提供了与看板中某张进行中工单属于同一问题的新线索或补充信息（即便是不同人发送、未引用、未带工单号，或先发图/视频后补文字），优先调用 append_to_ticket 合并到该工单并传入相关 participant_ids；若用户主动 @ 机器人或明确需要回应时再 reply，未 @ 时（im.context）调用 append_to_ticket 后直接静默结束，严禁调用 reply 或输出对外刷屏文本。\n")
	b.WriteString("5. 群聊新问题建单（当前会话为群聊时适用）：确认为独立新问题且无需走知识问答时，直接调用 create_ticket（汇总上下文并把共同讨论人写入 participant_ids；工具建单后会自动立即在群内回复确认受理并结束本轮，无需再调用 reply）。\n")
	b.WriteString("6. 上下文智能监听补充规则（群聊未 @ 机器人时适用）：\n")
	b.WriteString("   - 纯闲聊、寒暄、内部无关讨论、或无新诉求的“好的/收到/谢谢” → 务必调用 ignore_message 静默结束。\n")
	b.WriteString("   - 仅单独发了图片/视频/文件且无文字说明，且无法确定属于已有工单 → 先调用 ignore_message 静默等待后续文字说明，等后续文字到达再结合窗口一并处理。\n\n")
	if prj != nil && prj.ProfileMD != "" {
		b.WriteString("## Project 档案\n" + prj.ProfileMD + "\n\n")
	}
	if prj != nil && mem != nil {
		if m, err := mem.Read(prj.Key, domain.AgentRoleDispatcher); err == nil {
			if body := memory.PromptBody(m); body != "" {
				b.WriteString("## 调度 Agent 私有记忆\n" + body + "\n\n")
			}
		}
	}
	if prj != nil && prj.AgentConfig.Dispatcher.ExtraPrompt != "" {
		b.WriteString("## 项目调度附加指令\n" + prj.AgentConfig.Dispatcher.ExtraPrompt + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// BuildWorkbenchInput builds the per-event dynamic workbench snapshot placed in the user message.
// Active tickets are sorted stably by CreatedAt ASC, ID ASC so updates do not shuffle earlier entries.
func BuildWorkbenchInput(activeTickets []*domain.Ticket, windowMessages []channel.InboundMessage, convType channel.ConvType, trigger string) string {
	var b strings.Builder
	if convType == channel.ConvDirect {
		b.WriteString("当前会话类型：1 对 1 单聊（用户主动私聊机器人）。\n")
	} else {
		b.WriteString("当前会话类型：群聊。\n")
	}
	if trigger == "im.context" && convType != channel.ConvDirect {
		b.WriteString("当前触发方式：群聊上下文智能监听（本条消息未 @ 机器人，由你结合近期群聊上下文与常识自主判断是否需要介入）。\n")
	} else if convType != channel.ConvDirect {
		b.WriteString("当前触发方式：群聊主动 @ 机器人。\n")
	}
	b.WriteString("\n## 当前进行中的工单看板\n")
	if len(activeTickets) == 0 {
		b.WriteString("- 暂无进行中工单\n")
	} else {
		ordered := make([]*domain.Ticket, 0, len(activeTickets))
		for _, t := range activeTickets {
			if t != nil {
				ordered = append(ordered, t)
			}
		}
		sort.SliceStable(ordered, func(i, j int) bool {
			if !ordered[i].CreatedAt.Equal(ordered[j].CreatedAt) {
				return ordered[i].CreatedAt.Before(ordered[j].CreatedAt)
			}
			return ordered[i].ID < ordered[j].ID
		})
		for _, t := range ordered {
			srcLabel := t.SourceLabel()
			fmt.Fprintf(&b, "- %s (ID:%s) | 来源:%s | 状态:%s | 模式:%s | 上报人:%s", t.Number, t.ID, srcLabel, t.Status, t.HandlingMode, t.ReporterName)
			if participants := formatTicketParticipants(t); participants != "" {
				fmt.Fprintf(&b, " | 相关人:%s", participants)
			}
			fmt.Fprintf(&b, " | %s", t.Title)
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

// BuildWorkbenchContext assembles a bounded per-event context for the Dispatcher Agent (02-architecture §4.2)
// instead of maintaining an unbounded conversation history.
func BuildWorkbenchContext(prj *domain.Project, mem *memory.Manager, activeTickets []*domain.Ticket, windowMessages []channel.InboundMessage) string {
	return BuildWorkbenchContextForConversation(prj, mem, activeTickets, windowMessages, inferConvType(activeTickets, windowMessages))
}

// BuildWorkbenchContextForConversation builds the combined Dispatcher prompt tailored to group or direct chat semantics.
func BuildWorkbenchContextForConversation(prj *domain.Project, mem *memory.Manager, activeTickets []*domain.Ticket, windowMessages []channel.InboundMessage, convType channel.ConvType) string {
	return BuildWorkbenchContextForTrigger(prj, mem, activeTickets, windowMessages, convType, "")
}

// BuildWorkbenchContextForTrigger combines the static system prompt and dynamic workbench snapshot.
func BuildWorkbenchContextForTrigger(prj *domain.Project, mem *memory.Manager, activeTickets []*domain.Ticket, windowMessages []channel.InboundMessage, convType channel.ConvType, trigger string) string {
	return BuildSystemPrompt(prj, mem) + "\n\n" + BuildWorkbenchInput(activeTickets, windowMessages, convType, trigger)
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
	MaxContext     int
	Compaction     runtime.CompactionConfig
	Publish        runtime.EventSink
	OnAction       func(action, ticketID string)
	SilentFollowUp bool
	LinkedTicketID string
	CheckQALink    func(context.Context) (bool, error)
	PreviousQA     *domain.QARecord
}

type Orchestrator struct {
	store                 store.Store
	mem                   *memory.Manager
	KB                    *builtin.Service
	sender                channel.Sender
	guard                 *channel.OutboundGuard
	runner                *runtime.Runner
	provider              llm.Provider
	OnSnapshotRepos       func(ctx context.Context, prj *domain.Project) []domain.RepoSnapshot
	OnHandoff             func(from, to string)
	OnTicketClosed        func(ticketID string)
	OnTicketCreated       func(prj *domain.Project, tk *domain.Ticket)
	OnTicketEscalated     func(ctx context.Context, prj *domain.Project, tk *domain.Ticket, reason string)
	OnTicketMessageLinked func(ctx context.Context, prj *domain.Project, ticketID string, msgs []channel.InboundMessage)
	// TicketURL supplies the public ticket link for outbound replies.
	TicketURL func(*domain.Ticket) string
}

func NewOrchestrator(st store.Store, mem *memory.Manager, sender channel.Sender, guard *channel.OutboundGuard, provider llm.Provider) *Orchestrator {
	if guard == nil {
		guard = channel.NewOutboundGuard()
	}
	return &Orchestrator{
		store:    st,
		mem:      mem,
		sender:   sender,
		guard:    guard,
		runner:   runtime.NewRunner(provider),
		provider: provider,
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

	explicitTrigger := isExplicitTrigger(inbound.ConvType, inbound.MentionsBot, trigger)
	hasHumanTicket := hasHumanModeTicket(activeTickets)

	var replied, ignored, appended, appendedSilent bool
	var ticketWriteErr error
	onWriteError := func(err error) {
		ticketWriteErr = err
	}
	var createdTicketID string
	targetTicketID := opts.LinkedTicketID
	record := func(action, ticketID string) {
		switch action {
		case "replied":
			replied = true
		case "ignored":
			ignored = true
		case "created":
			createdTicketID = ticketID
			targetTicketID = ticketID
		case "appended":
			appended = true
			targetTicketID = ticketID
		case "appended_silent":
			appendedSilent = true
			targetTicketID = ticketID
		case "queried":
			if targetTicketID == "" {
				targetTicketID = ticketID
			}
			return
		}
		if opts.OnAction != nil {
			opts.OnAction(action, ticketID)
		}
	}

	acceptsTicket := func(t *domain.Ticket) bool { return t != nil && t.SourceAccountID == "" && t.ProjectID == prj.ID }
	if inbound.AccountID != "" {
		acceptsTicket = inbound.ConversationRef().MatchesTicket
	}
	var replyTool *GuardedReplyTool
	if o.sender != nil {
		mentionSenderID := ""
		if inbound.ConvType != channel.ConvDirect && (inbound.MentionsBot || opts.PreviousQA != nil) {
			mentionSenderID = inbound.SenderID
		}
		replyTool = &GuardedReplyTool{
			Store:          o.store,
			Sender:         o.sender,
			Guard:          o.guard,
			linkedTicketID: opts.LinkedTicketID,
			acceptsTicket:  acceptsTicket,
			managed:        inbound.AccountID != "",
			ConvID:         convID,
			ConvType:       inbound.ConvType,
			SenderID:       mentionSenderID,
			TicketURL:      o.TicketURL,
			repliedTickets: map[string]bool{},
			OnSent: func(ticketID string) {
				record("replied", ticketID)
			},
		}
	}
	createTool := &createTicketTool{orch: o, prj: prj, convID: convID, inbound: inbound, window: windowMessages, replyTool: replyTool, record: record, onWriteError: onWriteError}
	appendTool := &appendToTicketTool{orch: o, prj: prj, convID: convID, inbound: inbound, window: windowMessages, explicitTrigger: explicitTrigger, silentFollowUp: opts.SilentFollowUp, record: record, onWriteError: onWriteError}
	toolsList := []tool.Tool{
		createTool,
		appendTool,
		&queryTicketTool{store: o.store, projectID: prj.ID, record: record, acceptsTicket: acceptsTicket},
		&escalateTicketTool{orch: o, prj: prj, record: record, acceptsTicket: acceptsTicket},
		&closeTicketTool{orch: o, record: record, acceptsTicket: acceptsTicket},
		&ignoreMessageTool{record: record, explicitTrigger: explicitTrigger, allowHumanSilence: hasHumanTicket, silentFollowUp: opts.SilentFollowUp},
	}
	var qaHandled bool
	var qaErr error
	limits := prj.AgentConfig.Dispatcher.Resolved()
	if o.KB != nil {
		toolsList = append(toolsList, &quickAnswerTool{run: func(ctx context.Context, selected []string) (tool.Result, error) {
			qaHandled = true
			var result tool.Result
			qaDeadline := now.Add(time.Duration(limits.MaxSecondsPerRun)*time.Second - 3*time.Second)
			result, qaErr = o.handleQA(ctx, createTool, profileName, selected, opts.CheckQALink, qaDeadline, nil)
			return tool.Result{Output: result.Output, Yields: true}, nil
		}})
	}
	if replyTool != nil {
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
	} else if msgBody == "" {
		if inbound.MentionsBot {
			msgBody = "(仅 @ 了机器人，未附带文字)"
		} else {
			msgBody = "(空消息)"
		}
	}
	mentionNote := ""
	if inbound.ConvType != channel.ConvDirect && inbound.MentionsBot {
		mentionNote = "，主动@机器人"
	}
	replyNote := ""
	if strings.TrimSpace(inbound.ReplyToMsgID) != "" {
		replyNote = "，回复消息:" + strings.TrimSpace(inbound.ReplyToMsgID)
	}
	userPrompt := fmt.Sprintf("收到%s消息（会话 %s，发送人 %s / ID:%s，消息ID:%s%s%s）：\n%s",
		convLabel, convID, inbound.SenderName, inbound.SenderID, inbound.PlatformMsgID, mentionNote, replyNote, msgBody)
	if opts.SilentFollowUp {
		userPrompt += "\n\n（注意：当前为建单后拉取到的最新消息静默核对轮次，刚才已向群内发送过建单受理确认。若该消息属于进行中工单的补充信息或附件，请直接调用 append_to_ticket 静默归并，严禁再次调用 reply 刷屏；若是无关闲聊或无需处理，请调用 ignore_message 静默结束。）"
	} else if trigger == "im.context" && inbound.ConvType != channel.ConvDirect {
		userPrompt += "\n\n（注意：本条消息未 @ 机器人，请结合近期群聊回溯窗口与进行中工单看板，基于上下文与常识判断是否需要建单、归并已有工单，或调用 ignore_message 静默忽略；归并已有工单后直接静默结束，勿在群内刷屏。）"
	}

	var eventErr error
	ctx = llm.WithCallAttr(ctx, llm.CallAttr{
		ProjectID: prj.ID,
		RunID:     run.ID,
		Role:      string(domain.AgentRoleDispatcher),
	})
	comp := opts.Compaction
	if comp.MaxContextTokens <= 0 {
		comp.MaxContextTokens = opts.MaxContext
	}
	beforeToolCall := func(_ context.Context, call llm.ToolCall, _ *tool.Env) string {
		if qaHandled {
			return "问答已接管本轮处理"
		}
		if ticketWriteErr != nil {
			return "工单写入失败，将由系统重试"
		}
		if call.Function.Name == "create_ticket" && opts.LinkedTicketID != "" {
			return "当前消息已关联工单，请按原工单处理"
		}
		if call.Function.Name == "ask_qa" {
			switch {
			case opts.SilentFollowUp:
				return "当前为建单后静默核对轮次"
			case opts.LinkedTicketID != "":
				return "当前消息已关联工单，请按原工单处理"
			case replied || ignored || appended || appendedSilent || createdTicketID != "" || targetTicketID != "":
				return "本轮已处理，无需问答"
			}
		}
		return ""
	}
	workbenchInput := BuildWorkbenchInput(activeTickets, windowMessages, inbound.ConvType, trigger)
	var res *runtime.RunResult
	var err error
	if opts.PreviousQA != nil {
		qaHandled = true
		if !hasHumanTicket {
			selected := make([]string, 0, len(windowMessages))
			for _, msg := range windowMessages {
				selected = append(selected, msg.PlatformMsgID)
			}
			qaDeadline := now.Add(time.Duration(limits.MaxSecondsPerRun)*time.Second - 3*time.Second)
			_, err = o.handleQA(ctx, createTool, profileName, selected, opts.CheckQALink, qaDeadline, opts.PreviousQA)
		}
	} else if !opts.SilentFollowUp && opts.LinkedTicketID == "" {
		qaHandled, err = o.handleQAFeedback(ctx, createTool, appendTool)
	}
	if err == nil && !qaHandled && trigger != "im.qa_feedback" {
		res, err = o.runner.Run(ctx, runtime.RunRequest{
			RunID:       run.ID,
			ProfileName: profileName,
			System:      BuildSystemPrompt(prj, o.mem),
			InitialUser: workbenchInput + "\n" + userPrompt,
			Limits: runtime.Limits{
				MaxSteps:   limits.MaxStepsPerRun,
				MaxTokens:  limits.MaxTokensPerRun,
				MaxElapsed: time.Duration(limits.MaxSecondsPerRun) * time.Second,
			},
			Tools:          reg,
			Env:            &tool.Env{ProjectID: prj.ID, AgentID: run.ID},
			Compaction:     comp,
			BeforeToolCall: beforeToolCall,
			OnEvent: func(ev *domain.AgentEvent) {
				if err := o.store.AppendAgentEvent(ctx, ev); err != nil {
					eventErr = err
				} else if opts.Publish != nil {
					opts.Publish(ev)
				}
			},
		})

	}

	// Guarantee an IM reply when the model wrote plain FinalText instead of calling reply,
	// or ended an explicit trigger without acknowledging the user (never breaking human-mode or unmentioned-context silence).
	if err == nil && ticketWriteErr == nil && res != nil && replyTool != nil && !qaHandled && !replied && !ignored && !appendedSilent && !opts.SilentFollowUp && (explicitTrigger || createdTicketID != "") {
		var targetTk *domain.Ticket
		if targetTicketID != "" {
			targetTk, _ = o.store.GetTicket(ctx, targetTicketID)
		}
		if targetTk == nil || (targetTk.HandlingMode != domain.HandlingModeHuman &&
			targetTk.Status != domain.TicketStatusEscalated &&
			targetTk.Status != domain.TicketStatusHumanHandling) {
			replyText := strings.TrimSpace(res.FinalText)
			if replyText == "" {
				switch {
				case createdTicketID != "":
					if targetTk != nil {
						replyText = fmt.Sprintf("问题已收到（工单编号：%s），正在为您排查处理。", targetTk.Number)
					} else {
						replyText = "问题已收到，正在为您排查处理。"
					}
				case appended && targetTk != nil && explicitTrigger:
					replyText = fmt.Sprintf("补充信息已收到并关联至工单 %s，正在为您继续排查处理。", targetTk.Number)
				case targetTk != nil && explicitTrigger:
					prog := buildTicketProgress(ctx, o.store, targetTk)
					replyText = formatTicketProgressReply(targetTk, prog)
				case explicitTrigger && !hasHumanTicket:
					replyText = defaultDispatcherDutyReply
				}
			}
			if replyText != "" {
				rawArgs, _ := json.Marshal(map[string]any{
					"ticket_id": targetTicketID,
					"text":      replyText,
				})
				_, _ = replyTool.Run(ctx, rawArgs, &tool.Env{ProjectID: prj.ID, AgentID: run.ID})
			}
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
	} else if err != nil || eventErr != nil || qaErr != nil || ticketWriteErr != nil {
		run.Status = "failed"
	} else {
		run.Status = "completed"
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return run, res, errors.Join(err, eventErr, qaErr, ticketWriteErr, o.store.UpdateAgentRun(saveCtx, run))
}

type createTicketTool struct {
	orch         *Orchestrator
	prj          *domain.Project
	convID       string
	inbound      channel.InboundMessage
	window       []channel.InboundMessage
	replyTool    *GuardedReplyTool
	record       func(action, ticketID string)
	qa           *qa.Handoff
	onWriteError func(error)
}

func (t *createTicketTool) Name() string { return "create_ticket" }
func (t *createTicketTool) Description() string {
	return "为当前会话问题创建新工单并唤醒工单 Agent 排查，同时立即向群内/单聊发送建单受理确认并结束本轮；群聊中可传入 participant_ids 关联共同讨论该问题的成员"
}
func (t *createTicketTool) Permission() tool.Permission { return tool.PermTicketMutate }
func (t *createTicketTool) Yields() bool                { return false }
func (t *createTicketTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"},"summary":{"type":"string"},"context_message_ids":{"type":"array","maxItems":6,"items":{"type":"string"},"description":"同一问题的必要上下文消息 ID"},"symptom_text":{"type":"string","description":"可公开的现象原话，只写已观察到的事实。来源由服务端记录，不要传事件 ID"},"priority":{"type":"string","enum":["P1","P2","P3","P4"],"description":"P1 生产不可用或错误正在扩散；P2 核心功能受损但有临时绕过；P3 个别功能异常且主流程可用，拿不准用 P3；P4 体验、咨询或可排期改进"},"kind":{"type":"string"},"participant_ids":{"type":"array","items":{"type":"string"},"description":"群聊中共同讨论该问题的成员平台 ID（单聊忽略）"}},"required":["title"]}`)
}
func (t *createTicketTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Title          string   `json:"title"`
		Summary        string   `json:"summary"`
		SymptomText    string   `json:"symptom_text"`
		ContextIDs     []string `json:"context_message_ids"`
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
		SourceChannel:    t.inbound.Channel,
		SourceAccountID:  t.inbound.AccountID,
		ConversationType: string(t.inbound.ConvType),
		RepoSnapshots:    snapshots,
		LastActivityAt:   now,
		CreatedAt:        now,
		UpdatedAt:        now,
		InitialSymptom:   strings.TrimSpace(in.SymptomText),
	}
	tk.AddParticipant(t.inbound.SenderID, t.inbound.SenderName)
	if t.inbound.ConvType != channel.ConvDirect {
		for _, pid := range in.ParticipantIDs {
			tk.AddParticipant(pid, lookupSenderName(t.window, pid))
		}
	}
	statusPayload, _ := json.Marshal(map[string]any{"to": tk.Status, "reason": "im_dispatcher_created"})
	evStatus := &domain.TicketEvent{
		ID:           domain.NewID("tevt"),
		TicketID:     tk.ID,
		Type:         "status_changed",
		Actor:        "agent:dispatcher",
		Payload:      statusPayload,
		CreatedAt:    now,
		AgentTrigger: "ticket.created",
	}
	contextIDs := in.ContextIDs[:min(6, len(in.ContextIDs))]
	if t.qa != nil {
		contextIDs = nil
		for _, msg := range t.window {
			if msg.PlatformMsgID != "" {
				contextIDs = append(contextIDs, msg.PlatformMsgID)
			}
		}
	}
	related := qaContext(t.inbound, t.window, contextIDs)
	seen := map[string]bool{t.inbound.PlatformMsgID: true}
	linked := []channel.InboundMessage{t.inbound}
	events := []*domain.TicketEvent{evStatus, imMaterialEvent(tk.ID, t.convID, t.inbound, "", now)}
	for _, msg := range related {
		if seen[msg.PlatformMsgID] || (t.inbound.ConvType == channel.ConvDirect && msg.SenderID != t.inbound.SenderID) {
			continue
		}
		seen[msg.PlatformMsgID] = true
		events = append(events, imMaterialEvent(tk.ID, t.convID, msg, "", now))
		linked = append(linked, msg)
	}
	if t.qa != nil {
		payload, _ := json.Marshal(t.qa)
		events = append(events, &domain.TicketEvent{
			ID: domain.NewID("tevt"), TicketID: tk.ID, Type: "qa_handoff",
			Actor: "agent:qa", Payload: payload, CreatedAt: now,
		})
		if feedback := strings.TrimSpace(t.qa.Observation); feedback != "" && feedback != strings.TrimSpace(t.inbound.Text) {
			events = append(events, imMaterialEvent(tk.ID, t.convID, channel.InboundMessage{
				SenderID: t.inbound.SenderID, SenderName: t.inbound.SenderName, Text: feedback,
			}, "", now))
			events[len(events)-1].SourceKey = domain.SourceKey("qa", t.qa.RunID)
			events[len(events)-1].Actor = "agent:qa"
		}
	}
	if err := t.orch.store.CreateTicket(ctx, tk, events...); err != nil {
		if t.onWriteError != nil {
			t.onWriteError(err)
		}
		return tool.Result{}, err
	}
	if t.orch.OnTicketCreated != nil {
		t.orch.OnTicketCreated(t.prj, tk)
	}
	if t.orch.OnHandoff != nil {
		t.orch.OnHandoff("dispatcher", tk.ID)
	}
	if t.orch.OnTicketMessageLinked != nil {
		t.orch.OnTicketMessageLinked(ctx, t.prj, tk.ID, linked)
	}
	t.record("created", tk.ID)

	// Immediately reply once ticket creation is decided so the user gets an instant acknowledgement
	// before any follow-up LLM turn.
	replySent := false
	if t.replyTool != nil {
		ackText := fmt.Sprintf("问题已收到，已为您创建工单 %s，正在为您排查处理中。", tk.Number)
		rawReply, _ := json.Marshal(map[string]any{
			"ticket_id": tk.ID,
			"text":      ackText,
		})
		if rRes, rErr := t.replyTool.Run(ctx, rawReply, nil); rErr == nil && !rRes.IsError {
			replySent = true
		}
	}

	out, _ := json.Marshal(map[string]any{
		"ticket_id":       tk.ID,
		"ticket_number":   tk.Number,
		"status":          string(tk.Status),
		"participant_ids": tk.ParticipantIDs(),
		"reply_sent":      replySent,
	})
	return tool.Result{Output: string(out), Yields: replySent}, nil
}

type appendToTicketTool struct {
	orch            *Orchestrator
	prj             *domain.Project
	convID          string
	inbound         channel.InboundMessage
	window          []channel.InboundMessage
	explicitTrigger bool
	silentFollowUp  bool
	record          func(action, ticketID string)
	onWriteError    func(error)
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
	if tk.Status == domain.TicketStatusClosed {
		return tool.Result{Output: "工单已关闭", IsError: true}, nil
	}
	if (t.inbound.AccountID != "" && !t.inbound.ConversationRef().MatchesTicket(tk)) || tk.SourceAccountID != t.inbound.AccountID {
		return tool.Result{Output: "工单不属于当前会话", IsError: true}, nil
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
	now := time.Now().UTC()
	participantsChanged := tk.AddParticipant(t.inbound.SenderID, t.inbound.SenderName)
	if t.inbound.ConvType != channel.ConvDirect && tk.ConversationType != string(channel.ConvDirect) {
		for _, pid := range in.ParticipantIDs {
			if tk.AddParticipant(pid, lookupSenderName(t.window, pid)) {
				participantsChanged = true
			}
		}
	}
	ev := imMaterialEvent(tk.ID, t.convID, t.inbound, in.Text, now)
	if tk.HandlingMode == domain.HandlingModeHuman {
		if participantsChanged {
			tk.LastActivityAt = now
			tk.UpdatedAt = now
			if err := t.orch.store.UpdateTicket(ctx, tk, ev); err != nil {
				if errors.Is(err, store.ErrDuplicate) {
					return tool.Result{Output: "材料已收到"}, nil
				}
				return tool.Result{Output: err.Error(), IsError: true}, nil
			}
		} else if err := t.orch.store.AppendTicketEvent(ctx, ev); err != nil {
			if errors.Is(err, store.ErrDuplicate) {
				return tool.Result{Output: "材料已收到"}, nil
			}
			return tool.Result{Output: err.Error(), IsError: true}, nil
		}
		t.record("appended_silent", tk.ID)
		return tool.Result{Output: "appended silently; ticket is in human handling mode (DO NOT reply)"}, nil
	}
	keepAssist := tk.Status == domain.TicketStatusWaitingTechAssist
	if !keepAssist && tk.Status == domain.TicketStatusWaitingInfo {
		if err := ticket.Transition(tk, domain.TicketStatusInvestigating, now); err != nil {
			return tool.Result{Output: err.Error(), IsError: true}, nil
		}
	} else if !keepAssist {
		tk.LastActivityAt = now
		tk.UpdatedAt = now
	} else {
		tk.UpdatedAt = now
	}
	if t.orch.OnTicketMessageLinked != nil {
		t.orch.OnTicketMessageLinked(ctx, t.prj, tk.ID, []channel.InboundMessage{t.inbound})
	}
	if !keepAssist {
		ev.AgentTrigger = "ticket.message_appended"
	}
	ackQueued := t.explicitTrigger && !t.silentFollowUp && tk.Status != domain.TicketStatusClosed && store.IMInboundContext(ctx).ID != ""
	if ackQueued {
		ctx = store.WithIMAppendAcknowledgement(ctx)
	}
	if err := t.orch.store.UpdateTicket(ctx, tk, ev); err != nil {
		if errors.Is(err, store.ErrDuplicate) {
			return tool.Result{Output: "材料已收到"}, nil
		}
		if t.onWriteError != nil {
			t.onWriteError(err)
		}
		return tool.Result{}, err
	}
	if ev.AgentTrigger != "" && t.orch.OnHandoff != nil {
		t.orch.OnHandoff("dispatcher", tk.ID)
	}
	t.record("appended", tk.ID)
	if ackQueued {
		t.record("replied", tk.ID)
		return tool.Result{Output: "appended; acknowledgement queued", Yields: true}, nil
	}
	if !t.explicitTrigger || t.silentFollowUp {
		return tool.Result{Output: "appended silently to ticket; no reply needed", Yields: true}, nil
	}
	return tool.Result{Output: "appended and dispatched to ticket agent"}, nil
}

func sameInbound(a, b channel.InboundMessage) bool {
	return a.SenderID == b.SenderID && strings.TrimSpace(a.Text) == strings.TrimSpace(b.Text) && a.PlatformMsgID == b.PlatformMsgID
}

func imMaterialEvent(ticketID, convID string, msg channel.InboundMessage, summary string, now time.Time) *domain.TicketEvent {
	text := strings.TrimSpace(msg.Text)
	summary = strings.TrimSpace(summary)
	if text == "" {
		text = summary
		summary = ""
	}
	payload := map[string]any{
		"platform_msg_id": msg.PlatformMsgID,
		"sender_id":       msg.SenderID,
		"sender_name":     msg.SenderName,
		"text":            text,
	}
	if summary != "" && summary != text {
		payload["dispatcher_summary"] = summary
	}
	raw, _ := json.Marshal(payload)
	return &domain.TicketEvent{
		ID: domain.NewID("tevt"), TicketID: ticketID, Type: "im_message",
		Actor: "im:" + msg.SenderID, Payload: raw, CreatedAt: now,
		SourceKey: messageSourceKey(convID, msg),
	}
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

const defaultDispatcherDutyReply = "您好，我是 NiuMa 技术支持调度助手，主要负责受理系统问题、建单排查及同步处理进展。如有需要处理的问题，请直接描述具体现象或提供工单号。"

func isExplicitTrigger(convType channel.ConvType, mentionsBot bool, trigger string) bool {
	return convType == channel.ConvDirect || mentionsBot || (trigger != "" && trigger != "im.context")
}

func hasHumanModeTicket(tickets []*domain.Ticket) bool {
	for _, t := range tickets {
		if t != nil && (t.HandlingMode == domain.HandlingModeHuman ||
			t.Status == domain.TicketStatusEscalated ||
			t.Status == domain.TicketStatusHumanHandling) {
			return true
		}
	}
	return false
}

type ticketProgress struct {
	Summary             string
	InvestigationActive bool
	PendingQuestions    []string
	UserAdvice          string
	FixedVersion        string
}

func buildTicketProgress(ctx context.Context, st store.Store, tk *domain.Ticket) ticketProgress {
	var p ticketProgress
	if tk == nil {
		return p
	}
	if tk.HandlingMode == domain.HandlingModeHuman ||
		tk.Status == domain.TicketStatusEscalated ||
		tk.Status == domain.TicketStatusHumanHandling {
		p.Summary = "已转人工处理，AI 保持静默（请勿调用 reply 回复）"
		return p
	}
	switch tk.Status {
	case domain.TicketStatusInvestigating:
		p.Summary = "工单已受理，正在排队或持续排查处理中"
		if st != nil {
			if runs, err := st.ListAgentRuns(ctx, tk.ID); err == nil {
				for _, r := range runs {
					if r.Role == domain.AgentRoleTicket && r.Status == "running" {
						p.InvestigationActive = true
						p.Summary = "技术支持问题正在自动排查分析中，目前尚未得出最终结论"
						break
					}
				}
			}
			if !p.InvestigationActive {
				if events, err := st.ListTicketEvents(ctx, tk.ID); err == nil {
					for i := len(events) - 1; i >= 0; i-- {
						if events[i].Type == "agent_budget_exhausted" {
							p.Summary = "最近一次自动排查达到额度上限，尚未得出结论"
							break
						}
						if events[i].Type == "agent_outcome_missing" {
							p.Summary = "最近一次自动排查尚未得出结论，工单仍待排查"
							break
						}
						if events[i].Type == "agent_run_unavailable" {
							p.Summary = "当前正在等待排查处理（自动排查环境暂未就绪）"
							break
						}
					}
				}
			}
		}
	case domain.TicketStatusWaitingInfo:
		p.Summary = "当前正在等待提问人补充更多现象或报错信息，补充后将继续排查"
		if st != nil {
			if events, err := st.ListTicketEvents(ctx, tk.ID); err == nil {
				for i := len(events) - 1; i >= 0; i-- {
					if events[i].Type != "agent_report" {
						continue
					}
					var payload struct {
						Questions []string `json:"questions"`
					}
					if json.Unmarshal(events[i].Payload, &payload) == nil && len(payload.Questions) > 0 {
						for _, q := range payload.Questions {
							if trimmed := strings.TrimSpace(q); trimmed != "" {
								p.PendingQuestions = append(p.PendingQuestions, trimmed)
							}
						}
						if len(p.PendingQuestions) > 0 {
							p.Summary = "当前正在等待提问人补充所需信息，补充后将继续排查"
						}
						break
					}
				}
			}
		}
	case domain.TicketStatusWaitingTechAssist:
		p.Summary = "已转交技术人员协助核查相关信息，核查完成后将继续跟进"
	case domain.TicketStatusConfirmedIssue:
		p.Summary = "已核实属于系统问题，已同步技术团队安排修复"
		p.FixedVersion = strings.TrimSpace(tk.FixedVersion)
		if tk.AIConclusion != nil {
			p.UserAdvice = strings.TrimSpace(tk.AIConclusion.UserAdvice)
		}
	case domain.TicketStatusAnswered:
		p.Summary = "已完成排查并给出处理建议"
		if tk.AIConclusion != nil {
			p.UserAdvice = strings.TrimSpace(tk.AIConclusion.UserAdvice)
		}
	case domain.TicketStatusClosed:
		p.Summary = "工单已关闭"
	default:
		p.Summary = "工单处理中"
	}
	return p
}

func formatTicketProgressReply(tk *domain.Ticket, prog ticketProgress) string {
	var b strings.Builder
	fmt.Fprintf(&b, "工单 %s（%s）当前进展：%s。", tk.Number, tk.Title, prog.Summary)
	if len(prog.PendingQuestions) > 0 {
		b.WriteString("\n待补充信息：\n")
		for i, q := range prog.PendingQuestions {
			fmt.Fprintf(&b, "%d. %s\n", i+1, q)
		}
	}
	if prog.FixedVersion != "" {
		fmt.Fprintf(&b, "\n修复版本：%s。", prog.FixedVersion)
	}
	if prog.UserAdvice != "" {
		fmt.Fprintf(&b, "\n处理建议：%s", prog.UserAdvice)
	}
	return strings.TrimSpace(b.String())
}

type queryTicketTool struct {
	acceptsTicket func(*domain.Ticket) bool
	store         store.Store
	projectID     string
	record        func(action, ticketID string)
}

func (t *queryTicketTool) Name() string { return "query_ticket" }
func (t *queryTicketTool) Description() string {
	return "按工单 ID 或工单号查询当前状态、处理进展、待补充问题与非技术建议"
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
		if err == nil && (t.projectID == "" || found.ProjectID == t.projectID) {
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
	if tk == nil || t.acceptsTicket != nil && !t.acceptsTicket(tk) {
		return tool.Result{Output: "ticket not found", IsError: true}, nil
	}
	if t.record != nil {
		t.record("queried", tk.ID)
	}
	prog := buildTicketProgress(ctx, t.store, tk)
	out := map[string]any{
		"ticket_id":               tk.ID,
		"ticket_number":           tk.Number,
		"title":                   tk.Title,
		"priority":                tk.Priority,
		"status":                  tk.Status,
		"handling_mode":           tk.HandlingMode,
		"human_handling_silenced": tk.HandlingMode == domain.HandlingModeHuman,
		"last_activity_at":        tk.LastActivityAt.Format(time.RFC3339),
		"progress_summary":        prog.Summary,
	}
	if prog.InvestigationActive {
		out["investigation_active"] = true
	}
	if len(prog.PendingQuestions) > 0 {
		out["pending_questions"] = prog.PendingQuestions
	}
	if prog.FixedVersion != "" {
		out["fixed_version"] = prog.FixedVersion
	}
	if prog.UserAdvice != "" {
		out["user_advice"] = prog.UserAdvice
	}
	if events, err := t.store.ListTicketEvents(ctx, tk.ID); err == nil {
		if finding := ticket.LatestPublicFinding(events); finding != "" {
			out["latest_public_finding"] = finding
		}
	}
	b, _ := json.Marshal(out)
	return tool.Result{Output: string(b)}, nil
}

type escalateTicketTool struct {
	acceptsTicket func(*domain.Ticket) bool
	orch          *Orchestrator
	prj           *domain.Project
	record        func(action, ticketID string)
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
	if t.acceptsTicket != nil && !t.acceptsTicket(tk) {
		return tool.Result{Output: "工单不属于当前会话", IsError: true}, nil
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
	acceptsTicket func(*domain.Ticket) bool
	orch          *Orchestrator
	record        func(action, ticketID string)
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
	if t.acceptsTicket != nil && !t.acceptsTicket(tk) {
		return tool.Result{Output: "工单不属于当前会话", IsError: true}, nil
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

type ignoreMessageTool struct {
	record            func(action, ticketID string)
	explicitTrigger   bool
	allowHumanSilence bool
	silentFollowUp    bool
}

func (t *ignoreMessageTool) Name() string { return "ignore_message" }
func (t *ignoreMessageTool) Description() string {
	return "仅限未 @ 机器人的群聊上下文监听，或关联已转人工（handling_mode=human）工单需保持静默时调用；私聊或群聊主动 @ 机器人遇到闲聊/打招呼/问进展时禁止调用本工具"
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
	if t.explicitTrigger && !t.allowHumanSilence && !t.silentFollowUp {
		return tool.Result{
			Output:  "当前为私聊或群聊主动 @ 机器人触发，且会话中无人工接管工单，不可静默忽略：若是闲聊/打招呼/测试，请不要建单也不要接话茬，调用 reply 礼貌说明本职工作；若是询问已有工单进展，请先调用 query_ticket 再调用 reply 回复当前进度。",
			IsError: true,
		}, nil
	}
	if t.record != nil {
		t.record("ignored", "")
	}
	return tool.Result{Output: "ignored: " + strings.TrimSpace(in.Reason), Yields: true}, nil
}

// GuardedReplyTool wraps channel.Sender with OutboundGuard to enforce human-mode silence and non-tech replies.
type GuardedReplyTool struct {
	managed        bool
	qaRecordID     string
	acceptsTicket  func(*domain.Ticket) bool
	Store          store.Store
	Sender         channel.Sender
	Guard          *channel.OutboundGuard
	ConvID         string
	ConvType       channel.ConvType
	SenderID       string
	TicketURL      func(*domain.Ticket) string
	OnSent         func(ticketID string)
	repliedTickets map[string]bool
	linkedTicketID string
}

func (t *GuardedReplyTool) Name() string { return "reply" }
func (t *GuardedReplyTool) Description() string {
	return "向当前会话发送非技术视角的回复消息（受 OutboundGuard 保护；群聊传入 ticket_id 时会自动 @ 工单所有相关讨论人及当前提问人）"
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
	if in.TicketID != "" && t.repliedTickets != nil && t.repliedTickets[in.TicketID] {
		return tool.Result{Output: "already_replied_for_ticket:" + in.TicketID, Yields: true}, nil
	}
	if t.linkedTicketID != "" {
		linked, err := t.Store.GetTicket(ctx, t.linkedTicketID)
		if err != nil {
			return tool.Result{Output: "无法核对关联工单状态", IsError: true}, nil
		}
		if err := t.Guard.Check(linked, "", false); err != nil {
			return tool.Result{Output: err.Error(), IsError: true}, nil
		}
	}
	var tk *domain.Ticket
	if in.TicketID != "" && t.Store != nil {
		tk, _ = t.Store.GetTicket(ctx, in.TicketID)
		if t.acceptsTicket != nil && !t.acceptsTicket(tk) {
			return tool.Result{Output: "工单不属于当前会话", IsError: true}, nil
		}
	}
	text := in.Text
	if tk != nil && t.TicketURL != nil {
		if url := t.TicketURL(tk); url != "" && !strings.Contains(text, url) {
			text = strings.TrimRight(text, "\n") + "\n\n工单链接：" + url
		}
	}
	if err := t.Guard.Check(tk, text, false); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if t.managed {
		in.MentionIDs = nil
	}
	if tk == nil && t.linkedTicketID != "" {
		tk, _ = t.Store.GetTicket(ctx, t.linkedTicketID)
	}
	mentions := mergeReplyMentions(t.ConvType, tk, in.MentionIDs, t.SenderID)
	var msgID string
	var queued bool
	var err error
	if sender, ok := t.Sender.(channel.TicketSender); ok && t.managed {
		msgID, queued, err = sender.SendTicketText(ctx, tk, t.ConvID, text, mentions, t.qaRecordID)
	} else {
		msgID, err = t.Sender.SendText(ctx, t.ConvID, text, mentions)
	}
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if in.TicketID != "" && t.repliedTickets != nil {
		t.repliedTickets[in.TicketID] = true
	}
	if t.OnSent != nil {
		t.OnSent(in.TicketID)
	}
	if queued {
		return tool.Result{Output: "queued:" + msgID, Yields: true}, nil
	}
	return tool.Result{Output: "sent:" + msgID, Yields: true}, nil
}

func mergeReplyMentions(convType channel.ConvType, tk *domain.Ticket, explicit []string, senderID string) []string {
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
	add(senderID)
	for _, id := range explicit {
		add(id)
	}
	return out
}

func messageSourceKey(convID string, msg channel.InboundMessage) string {
	if msg.ConvPlatformID == "" {
		msg.ConvPlatformID = convID
	}
	return msg.TicketSourceKey()
}
