package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"niuma/internal/channel"
	"niuma/internal/conversation"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/harness/memory"
	"niuma/internal/harness/runtime"
	"niuma/internal/harness/tool"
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
	b.WriteString("2. 转人工彻底静默：凡 handling_mode=human 的工单（已转人工/人工接管），严禁发送任何消息；有补充时调用 append_to_ticket 静默归档，否则调用 ignore_message 并传入人工工单 ID。\n")
	b.WriteString("3. 非业务消息绝不建单：询问机器人职责（如“你能做什么”“你擅长什么”“这个项目你支持哪些事项”）、测试消息、调试台连通性消息（如“测试”“你好，这是一条来自钉钉调试台的消息”）、纯打招呼/寒暄、内部闲聊、纯礼貌致谢（非确认关单），以及未提供新线索的纯催问进展，一律不得调用 create_ticket。\n")
	b.WriteString("4. 主动触发必回应、闲聊不接话茬：凡私聊或群聊主动 @ 机器人（除关联已转人工 handling_mode=human 工单外），严禁静默忽略；收到闲聊、寒暄、打招呼、测试或询问机器人职责（如“你能做什么”）时，必须调用 reply_duty 说明本职工作，但绝不能接话茬或顺着闲聊话题展开讨论（不要附和天气、吃饭、玩笑等日常话题），只需简要说明自己的本职工作（负责受理系统技术支持问题、建单排查、同步工单进展）并引导对方如有问题可直接描述现象或提供工单号。\n")
	b.WriteString("5. 工单链接规范：回复关联工单时传入 ticket_id，系统会附上工单链接；回复正文不要写工单网址。\n")
	b.WriteString("6. 合并去重：回溯窗口里紧挨着的连续消息属于同一次来访，同一件事只建一张工单；建单标题须提炼核心现象（去掉 @人名 与口水词），摘要须整合回溯窗口里的前序图片/视频与多人上下文。\n")
	b.WriteString("7. 优先级只使用 " + domain.PriorityStandard + "\n")
	b.WriteString("8. 每轮必须调用一个处置工具。工具动作由系统执行，普通文本不会发送给用户。\n")
	b.WriteString("\n## 决策流程（按顺序判断，只需回答两个问题：是否涉及已有工单、是否为业务诉求）\n")
	b.WriteString("1. 是否涉及已有工单（优先检查）：进度查询和补充材料都走原单，不建新单。\n")
	b.WriteString("   - 若相关人员主动 @ 机器人或私聊询问已有工单进展（即便没有提供新线索、未带工单号，只是问“查得怎么样了/好了没/什么进展/催一下”），结合看板与回溯窗口定位对应工单：\n")
	b.WriteString("     * 若工单处于 handling_mode=human（已转人工）：调用 ignore_message 并传入工单 ID，保持彻底静默。\n")
	b.WriteString("     * 若工单处于 handling_mode=ai：不要建新单，且在未提供新线索时不要调用 append_to_ticket（避免打断正在进行的排查）；调用 query_ticket，系统会读取工单并回复当前进度。\n")
	b.WriteString("   - 属于已有工单的新线索或补充材料 → 按下面第 3、4 步的归并规则调用 append_to_ticket。\n")
	b.WriteString("   - 提问人明确说“问题已解决”“已经恢复正常”等，且能唯一对应一张已答复工单 → close_ticket。纯致谢、询问是否已好、仍有问题或工单指代不清时，不得结案；若有多张可能的工单，使用 reply_duty 引导对方提供工单号。明确要求转人工 → escalate_ticket。\n")
	b.WriteString("2. 不涉及已有工单时，判断是否为业务诉求：\n")
	b.WriteString("   - 非业务消息（闲聊 / 寒暄 / 测试 / 纯致谢 / 询问机器人职责）：\n")
	b.WriteString("     * 群聊未 @ 机器人（上下文智能监听）：直接调用 ignore_message 静默结束。\n")
	b.WriteString("     * 私聊或群聊主动 @ 机器人（且非关联 handling_mode=human 工单）：严禁建单、严禁静默忽略；调用 reply_duty，由系统简短说明本职工作。\n")
	b.WriteString("   - 业务诉求（一律建单，不区分使用咨询、异常上报还是需求反馈）：使用咨询（如“扫码激活入口在哪”）、异常上报和需求反馈都调用 create_ticket，由工单 Agent 核对知识库后在单内答复或追问。调度不直接给出产品操作答案，也不在建单前追问已明确提出的业务诉求。把同一事项的前序文字和附件消息 ID 写入 context_message_ids。\n")
	b.WriteString("   - 显式新工单信号优先建单：若消息明确提出“新工单/新建工单/新问题/另一个问题/另开一单”且未指定已有工单号或引用旧消息，优先调用 create_ticket 建新单，不要强行合并到旧单；若用户在刚刚误归并了前序附件后才发出此类新单说明，可在 create_ticket 中传入 reclaim_from_ticket_id 与 reclaim_message_ids 将误归并的消息与附件收回至新单。\n")
	b.WriteString("3. 单聊归并规则（当前会话为 1 对 1 单聊时适用）：只处理当前提问人自己的工单，绝不跨人合并工单；若明确属于当前用户已有进行中工单的新线索或补充信息，调用 append_to_ticket（可传 context_message_ids 带上同批暂挂或前序附件）；若是独立业务诉求，调用 create_ticket。系统会发送适用的受理确认。\n")
	b.WriteString("4. 群聊归并规则（当前会话为群聊时适用，优先于建新单）：结合近期回溯窗口（含 [图片]/[视频]/[文件] 与文件名、引用链与多人接力发言）与工单看板综合判断：若当前消息提供了与看板中某张进行中工单属于同一问题的新线索或补充信息（即便是不同人发送、未引用、未带工单号，或先发图/视频后补文字），优先调用 append_to_ticket 合并到该工单并传入相关 participant_ids；主动 @ 时由系统确认归并，未 @ 时静默归并。\n")
	b.WriteString("5. 纯附件或归属不明消息处理（仅限消歧，严禁用于业务追问）：\n")
	b.WriteString("   - 群聊未 @ 机器人时：仅单独发了图片/视频/文件且无文字说明，且无法确定属于已有工单 → 先调用 ignore_message 静默等待后续文字说明。\n")
	b.WriteString("   - 单聊或群聊主动 @ 机器人时：若仅收到图片/视频/文件且无文字说明、且没有高置信度依据（无引用、非正在等待同类材料的唯一待补单）确认它属于哪张工单 → 严禁盲目调用 append_to_ticket！请调用 clarify_pending_material 暂挂该文件并简短反问用户确认（点名候选工单号和标题，询问是补充对应工单还是新问题；若无进行中工单则请对方补充问题现象）。\n")
	b.WriteString("   - 当看板下方存在「待用户确认归属的暂挂材料」时：用户回复确认补充旧单则调用 append_to_ticket 并带上暂挂消息 ID；用户说明是新问题则调用 create_ticket 并带上暂挂消息 ID；用户说明发错了/不用管则调用 discard_pending_material 清理。\n")
	b.WriteString("6. 事后纠偏与回滚：若用户明确澄清之前的消息或附件关联错了工单（如“刚才的日志不是 TJ-4 的，放到 TJ-7”或“撤回刚才错发到 TJ-4 的文件”），调用 reassign_ticket_messages 完成迁移或撤回，系统会安全处理附件并回滚受影响的工单状态。\n")
	b.WriteString("7. 群聊新问题建单（当前会话为群聊时适用）：独立业务诉求直接调用 create_ticket（汇总上下文并把共同讨论人写入 participant_ids；建单后由系统在群内确认受理）。\n\n")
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
	return strings.TrimRight(b.String(), "\n")
}

// TicketHint carries optional per-ticket summary hints for the Dispatcher workbench snapshot.
type TicketHint struct {
	WaitingQuestions []string
}

// BuildWorkbenchInput builds the per-event dynamic workbench snapshot placed in the user message.
// Active tickets are sorted stably by CreatedAt ASC, ID ASC so updates do not shuffle earlier entries.
func BuildWorkbenchInput(activeTickets []*domain.Ticket, windowMessages []channel.InboundMessage, convType channel.ConvType, trigger string) string {
	return buildWorkbenchInput(activeTickets, windowMessages, convType, trigger, nil, nil)
}

func buildWorkbenchInput(activeTickets []*domain.Ticket, windowMessages []channel.InboundMessage, convType channel.ConvType, trigger string, pendingMaterials []channel.InboundMessage, hints map[string]TicketHint) string {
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
			if !t.LastActivityAt.IsZero() {
				fmt.Fprintf(&b, " | 最近活跃:%s", t.LastActivityAt.Local().Format("15:04"))
			}
			if participants := formatTicketParticipants(t); participants != "" {
				fmt.Fprintf(&b, " | 相关人:%s", participants)
			}
			fmt.Fprintf(&b, " | %s", t.Title)
			if summary := truncateRunes(strings.TrimSpace(t.Summary), 80); summary != "" && summary != strings.TrimSpace(t.Title) {
				fmt.Fprintf(&b, "（摘要:%s）", summary)
			}
			if hint, ok := hints[t.ID]; ok && len(hint.WaitingQuestions) > 0 {
				fmt.Fprintf(&b, " | 待补充:%s", truncateRunes(strings.Join(hint.WaitingQuestions, "；"), 100))
			}
			b.WriteByte('\n')
		}
	}
	if len(pendingMaterials) > 0 {
		b.WriteString("\n## 待用户确认归属的暂挂材料（尚未归入任何工单）\n")
		for _, m := range pendingMaterials {
			b.WriteString(formatWindowMessage(m))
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

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || s == "" {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "..."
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

func formatAttachmentSummary(m channel.InboundMessage) string {
	tag := formatMessageKindTag(m.Kind)
	if tag == "" && len(m.Attachments) > 0 {
		tag = formatMessageKindTag(m.Attachments[0].Kind)
		if tag == "" {
			tag = "[附件]"
		}
	}
	var names []string
	for _, att := range m.Attachments {
		if name := strings.TrimSpace(att.FileName); name != "" {
			names = append(names, name)
		}
	}
	if len(names) > 0 && tag != "" {
		inner := strings.TrimSuffix(strings.TrimPrefix(tag, "["), "]")
		return fmt.Sprintf("[%s: %s]", inner, strings.Join(names, ", "))
	}
	return tag
}

func formatWindowMessage(m channel.InboundMessage) string {
	var flags []string
	if m.MentionsBot {
		flags = append(flags, "[@BOT]")
	}
	kindTag := formatAttachmentSummary(m)
	if kindTag != "" {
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
	if body == "" && kindTag != "" {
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
	MaxContext            int
	Compaction            runtime.CompactionConfig
	Publish               runtime.EventSink
	OnAction              func(action, ticketID string)
	SilentFollowUp        bool
	LinkedTicketID        string
	DutyChatProfile       string
	PendingMaterials      []channel.InboundMessage
	TicketHints           map[string]TicketHint
	OnMarkPending         func(ctx context.Context, msgIDs []string)
	OnClearPending        func(ctx context.Context, msgIDs []string)
	OnReassignAttachments func(ctx context.Context, fromTicketID, toTicketID string, platformMsgIDs []string, rolledBack bool)
}

type Orchestrator struct {
	store                 store.Store
	mem                   *memory.Manager
	sender                channel.Sender
	guard                 *channel.OutboundGuard
	runner                *runtime.Runner
	provider              llm.Provider
	OnSnapshotRepos       func(ctx context.Context, prj *domain.Project) []domain.RepoSnapshot
	OnHandoff             func(from, to string)
	OnTicketClosed        func(ticketID string)
	OnTicketCreated       func(prj *domain.Project, tk *domain.Ticket)
	OnTicketEscalated     func(ctx context.Context, prj *domain.Project, tk *domain.Ticket, reason string)
	OnTicketMessageLinked func(ctx context.Context, prj *domain.Project, ticketID string, initial bool, msgs []channel.InboundMessage)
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
	var action, ticketID, replyOverride string
	var replyTicket *domain.Ticket
	var ticketWriteErr error
	onWriteError := func(err error) { ticketWriteErr = err }
	record := func(nextAction, id string) {
		action, ticketID = nextAction, id
		if opts.OnAction != nil && action != "queried" && action != "duty" {
			opts.OnAction(action, ticketID)
		}
	}
	allWindow := mergeWindowMessages(opts.PendingMaterials, windowMessages)

	acceptsTicket := func(t *domain.Ticket) bool { return t != nil && t.SourceAccountID == "" && t.ProjectID == prj.ID }
	if inbound.AccountID != "" {
		acceptsTicket = inbound.ConversationRef().MatchesTicket
	}
	if opts.LinkedTicketID != "" {
		inConversation := acceptsTicket
		acceptsTicket = func(tk *domain.Ticket) bool { return inConversation(tk) && tk.ID == opts.LinkedTicketID }
	}
	closeCandidateCount := 0
	for _, tk := range activeTickets {
		if acceptsTicket(tk) && tk.ReporterID == inbound.SenderID && tk.Status == domain.TicketStatusAnswered &&
			tk.HandlingMode == domain.HandlingModeAI {
			closeCandidateCount++
		}
	}
	mentioned := conversation.MentionedTicketNumbers(inbound.Text)
	acceptsResolution := func(tk *domain.Ticket) bool {
		if !acceptsTicket(tk) {
			return false
		}
		if len(mentioned) != 0 {
			return len(mentioned) == 1 && mentioned[0] == strings.ToUpper(tk.Number)
		}
		return closeCandidateCount <= 1
	}
	reg := tool.NewRegistry(
		&createTicketTool{orch: o, prj: prj, convID: convID, inbound: inbound, window: allWindow, acceptsTicket: acceptsTicket, onClearPending: opts.OnClearPending, onReassignAttachments: opts.OnReassignAttachments, record: record, onWriteError: onWriteError},
		&appendToTicketTool{orch: o, prj: prj, convID: convID, inbound: inbound, window: allWindow, explicitTrigger: explicitTrigger, silentFollowUp: opts.SilentFollowUp, linkedTicketID: opts.LinkedTicketID, onClearPending: opts.OnClearPending, record: record, onWriteError: onWriteError},
		&queryTicketTool{store: o.store, projectID: prj.ID, record: record, acceptsTicket: acceptsTicket},
		&escalateTicketTool{orch: o, prj: prj, record: record, acceptsTicket: acceptsTicket},
		&closeTicketTool{orch: o, record: record, acceptsTicket: acceptsResolution, senderID: inbound.SenderID, explicit: explicitTrigger},
		&ignoreMessageTool{record: record, explicitTrigger: explicitTrigger, silentFollowUp: opts.SilentFollowUp, canIgnoreForHuman: func(ctx context.Context, id string) bool {
			if opts.LinkedTicketID != "" {
				id = opts.LinkedTicketID
			}
			if id == "" {
				return false
			}
			tk, err := o.store.GetTicket(ctx, id)
			return err == nil && acceptsTicket(tk) && errors.Is(o.guard.Check(tk, "", false), channel.ErrHumanModeSilenced)
		}},
		&replyDutyTool{record: record},
		&clarifyPendingMaterialTool{orch: o, inbound: inbound, window: allWindow, explicitTrigger: explicitTrigger, silentFollowUp: opts.SilentFollowUp, linkedTicketID: opts.LinkedTicketID, onMarkPending: opts.OnMarkPending, setReply: func(text string) { replyOverride = text }, record: record},
		&discardPendingMaterialTool{inbound: inbound, hasPending: len(opts.PendingMaterials) > 0, explicitTrigger: explicitTrigger, onClearPending: opts.OnClearPending, setReply: func(text string) { replyOverride = text }, record: record},
		&reassignTicketMessagesTool{orch: o, prj: prj, convID: convID, inbound: inbound, acceptsTicket: acceptsTicket, onReassignAttachments: opts.OnReassignAttachments, setReply: func(tk *domain.Ticket, text string) { replyTicket, replyOverride = tk, text }, record: record},
	)
	limits := prj.AgentConfig.Dispatcher.Resolved()

	convLabel := "群聊"
	if inbound.ConvType == channel.ConvDirect {
		convLabel = "单聊"
	}
	msgBody := strings.TrimSpace(inbound.Text)
	if kindTag := formatAttachmentSummary(inbound); kindTag != "" {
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
		userPrompt += "\n\n（注意：当前为建单后拉取到的最新消息静默核对轮次，刚才已向群内发送过建单受理确认。若该消息属于进行中工单的补充信息或附件，请直接调用 append_to_ticket 静默归并，归并后保持静默；若是无关闲聊或无需处理，请调用 ignore_message 静默结束。）"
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
		if ticketWriteErr != nil {
			return "工单写入失败，将由系统重试"
		}
		if action != "" {
			return "本轮已完成处置"
		}
		name := call.Function.Name
		if opts.SilentFollowUp && name != "append_to_ticket" && name != "ignore_message" {
			return "当前为静默核对轮次，请归并补充或静默结束"
		}
		if name == "reply_duty" && !explicitTrigger {
			return "群聊未主动触发，请按上下文规则处理"
		}
		if name == "clarify_pending_material" && (!explicitTrigger || opts.SilentFollowUp || opts.LinkedTicketID != "") {
			return "当前场景不支持暂挂反问，请按归并或忽略规则处理"
		}
		if name == "discard_pending_material" && (!explicitTrigger || len(opts.PendingMaterials) == 0) {
			return "当前没有待处理的暂挂材料"
		}
		if opts.LinkedTicketID != "" && (name == "create_ticket" || name == "reply_duty") {
			return "当前消息已关联工单，请按原工单处理"
		}
		return ""
	}
	workbenchInput := buildWorkbenchInput(activeTickets, windowMessages, inbound.ConvType, trigger, opts.PendingMaterials, opts.TicketHints)
	res, err := o.runner.Run(ctx, runtime.RunRequest{
		RunID:       run.ID,
		ProfileName: profileName,
		System:      BuildSystemPrompt(prj, o.mem),
		InitialUser: workbenchInput + "\n" + userPrompt,
		Limits: runtime.Limits{
			MaxSteps:   limits.MaxStepsPerRun,
			MaxTokens:  limits.MaxTokensPerRun,
			MaxElapsed: time.Duration(limits.MaxSecondsPerRun) * time.Second,
		},
		Tools:              reg,
		Env:                &tool.Env{ProjectID: prj.ID, AgentID: run.ID},
		Compaction:         comp,
		BeforeToolCall:     beforeToolCall,
		RequireYieldPrompt: "请调用一个处置工具。新业务诉求调用 create_ticket，已有工单走原单，只有非业务消息才调用 reply_duty。",
		OnEvent: func(ev *domain.AgentEvent) {
			if err := o.store.AppendAgentEvent(ctx, ev); err != nil {
				eventErr = err
			} else if opts.Publish != nil {
				opts.Publish(ev)
			}
		},
	})

	if err == nil && ticketWriteErr == nil && eventErr == nil {
		if action == "" {
			err = errMissingDispatchAction
		} else if o.sender != nil && !opts.SilentFollowUp {
			replyCtx := llm.WithCallAttr(ctx, llm.CallAttr{ProjectID: prj.ID, RunID: run.ID, Role: string(domain.AgentRoleDispatcher)})
			var dutyText string
			if action == "duty" {
				dutyText = o.dutyReply(replyCtx, opts.DutyChatProfile, prj, inbound.Text)
			} else if replyOverride != "" {
				dutyText = replyOverride
			}
			sent, replyErr := o.replyToAction(ctx, convID, inbound, action, ticketID, explicitTrigger, acceptsTicket, dutyText, replyTicket)
			err = replyErr
			if sent && opts.OnAction != nil {
				opts.OnAction("replied", ticketID)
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
	} else if err != nil || eventErr != nil || ticketWriteErr != nil {
		run.Status = "failed"
	} else {
		run.Status = "completed"
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return run, res, errors.Join(err, eventErr, ticketWriteErr, o.store.UpdateAgentRun(saveCtx, run))
}

var errMissingDispatchAction = errors.New("dispatcher did not complete a disposition action")

type createTicketTool struct {
	orch                  *Orchestrator
	prj                   *domain.Project
	convID                string
	inbound               channel.InboundMessage
	window                []channel.InboundMessage
	acceptsTicket         func(*domain.Ticket) bool
	onClearPending        func(ctx context.Context, msgIDs []string)
	onReassignAttachments func(ctx context.Context, fromTicketID, toTicketID string, platformMsgIDs []string, rolledBack bool)
	record                func(action, ticketID string)
	onWriteError          func(error)
}

func (t *createTicketTool) Name() string { return "create_ticket" }
func (t *createTicketTool) Description() string {
	return "为当前会话的业务诉求（使用咨询、异常上报或需求反馈）创建新工单并唤醒工单 Agent 处理，同时立即向群内/单聊发送建单受理确认并结束本轮；群聊中可传入 participant_ids 关联共同讨论该问题的成员"
}
func (t *createTicketTool) Permission() tool.Permission { return tool.PermTicketMutate }
func (t *createTicketTool) Yields() bool                { return true }
func (t *createTicketTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"},"summary":{"type":"string"},"context_message_ids":{"type":"array","maxItems":6,"items":{"type":"string"},"description":"同一问题的必要上下文消息或暂挂附件 ID"},"symptom_text":{"type":"string","description":"可公开的现象原话，只写已观察到的事实。来源由服务端记录，不要传事件 ID"},"priority":{"type":"string","enum":["P1","P2","P3","P4"],"description":"P1 生产不可用或错误正在扩散；P2 核心功能受损但有临时绕过；P3 个别功能异常且主流程可用，拿不准用 P3；P4 体验、咨询或可排期改进"},"kind":{"type":"string"},"participant_ids":{"type":"array","items":{"type":"string"},"description":"群聊中共同讨论该问题的成员平台 ID（单聊忽略）"},"reclaim_from_ticket_id":{"type":"string","description":"可选：若前序附件刚被误归并到旧工单，填入该旧工单 ID 以同时回收迁移到新单"},"reclaim_message_ids":{"type":"array","items":{"type":"string"},"description":"可选：要从旧工单回收的平台消息 ID（留空时自动匹配近期误归并的补充）"}},"required":["title"]}`)
}
func (t *createTicketTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Title               string   `json:"title"`
		Summary             string   `json:"summary"`
		SymptomText         string   `json:"symptom_text"`
		ContextIDs          []string `json:"context_message_ids"`
		Priority            string   `json:"priority"`
		Kind                string   `json:"kind"`
		ParticipantIDs      []string `json:"participant_ids"`
		ReclaimFromTicketID string   `json:"reclaim_from_ticket_id"`
		ReclaimMessageIDs   []string `json:"reclaim_message_ids"`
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
		TicketID:     tk.ID,
		Type:         "status_changed",
		Actor:        "agent:dispatcher",
		Payload:      statusPayload,
		CreatedAt:    now,
		AgentTrigger: "ticket.created",
	}
	contextIDs := in.ContextIDs[:min(6, len(in.ContextIDs))]
	related := relatedMessages(t.inbound, t.window, contextIDs)
	seen := map[string]bool{t.inbound.PlatformMsgID: true}
	linked := []channel.InboundMessage{t.inbound}
	var consumedIDs []string
	// The linked conversation is stamped with when each message was sent, so the ticket
	// opens in the order things happened: earlier context, the message that raised it, the ticket.
	var material []*domain.TicketEvent
	for _, msg := range related {
		if seen[msg.PlatformMsgID] || (t.inbound.ConvType == channel.ConvDirect && msg.SenderID != t.inbound.SenderID) {
			continue
		}
		seen[msg.PlatformMsgID] = true
		material = append(material, imMaterialEvent(tk.ID, t.convID, msg, "", materialTime(msg, now)))
		linked = append(linked, msg)
		consumedIDs = append(consumedIDs, msg.PlatformMsgID)
	}
	material = append(material, imMaterialEvent(tk.ID, t.convID, t.inbound, "", materialTime(t.inbound, now)))
	sort.SliceStable(material, func(i, j int) bool { return material[i].CreatedAt.Before(material[j].CreatedAt) })
	events := append(material, evStatus)
	// The timeline is listed by created_at then id, so mint the ids in this order: a message
	// without a usable send time shares the ticket's instant and must still come first.
	for i, id := range domain.NewIDs("tevt", len(events)) {
		events[i].ID = id
	}
	if err := t.orch.store.CreateTicket(ctx, tk, events...); err != nil {
		if t.onWriteError != nil {
			t.onWriteError(err)
		}
		return tool.Result{}, err
	}
	if t.onClearPending != nil && len(consumedIDs) > 0 {
		t.onClearPending(ctx, consumedIDs)
	}
	if t.orch.OnTicketCreated != nil {
		t.orch.OnTicketCreated(t.prj, tk)
	}
	if t.orch.OnHandoff != nil {
		t.orch.OnHandoff("dispatcher", tk.ID)
	}
	if t.orch.OnTicketMessageLinked != nil {
		t.orch.OnTicketMessageLinked(ctx, t.prj, tk.ID, true, linked)
	}
	if fromID := strings.TrimSpace(in.ReclaimFromTicketID); fromID != "" && fromID != tk.ID {
		_, _ = reassignMessages(ctx, t.orch, t.prj, t.convID, t.inbound, t.acceptsTicket, t.onReassignAttachments, fromID, tk.ID, in.ReclaimMessageIDs, "用户澄清为新工单，回收误归并材料")
	}
	t.record("created", tk.ID)

	out, _ := json.Marshal(map[string]any{
		"ticket_id": tk.ID, "ticket_number": tk.Number, "status": tk.Status,
		"participant_ids": tk.ParticipantIDs(),
	})
	return tool.Result{Output: string(out)}, nil
}

type appendToTicketTool struct {
	orch            *Orchestrator
	prj             *domain.Project
	convID          string
	inbound         channel.InboundMessage
	window          []channel.InboundMessage
	explicitTrigger bool
	silentFollowUp  bool
	linkedTicketID  string
	onClearPending  func(ctx context.Context, msgIDs []string)
	record          func(action, ticketID string)
	onWriteError    func(error)
}

func (t *appendToTicketTool) Name() string { return "append_to_ticket" }
func (t *appendToTicketTool) Description() string {
	return "将当前会话补充信息归入已有工单并关联发言人为相关讨论人；单聊不可跨人合并，人工接管模式仅静默存档"
}
func (t *appendToTicketTool) Permission() tool.Permission { return tool.PermTicketMutate }
func (t *appendToTicketTool) Yields() bool                { return true }
func (t *appendToTicketTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"ticket_id":{"type":"string"},"text":{"type":"string"},"context_message_ids":{"type":"array","maxItems":6,"items":{"type":"string"},"description":"本次一并归入的暂挂或前序附件消息 ID"},"participant_ids":{"type":"array","items":{"type":"string"},"description":"群聊中本次一并关联的其他讨论人 ID（单聊忽略）"}},"required":["ticket_id"]}`)
}
func (t *appendToTicketTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		TicketID       string   `json:"ticket_id"`
		Text           string   `json:"text"`
		ContextIDs     []string `json:"context_message_ids"`
		ParticipantIDs []string `json:"participant_ids"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if t.linkedTicketID != "" && in.TicketID != t.linkedTicketID {
		return tool.Result{Output: "当前消息已关联工单，请按原工单处理", IsError: true}, nil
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
	contextIDs := in.ContextIDs[:min(6, len(in.ContextIDs))]
	related := relatedMessages(t.inbound, t.window, contextIDs)
	seen := map[string]bool{t.inbound.PlatformMsgID: true}
	var linked []channel.InboundMessage
	var consumedIDs []string
	var events []*domain.TicketEvent
	for _, msg := range related {
		if seen[msg.PlatformMsgID] || (t.inbound.ConvType == channel.ConvDirect && msg.SenderID != t.inbound.SenderID) {
			continue
		}
		seen[msg.PlatformMsgID] = true
		linked = append(linked, msg)
		consumedIDs = append(consumedIDs, msg.PlatformMsgID)
	}
	linked = append(linked, t.inbound)

	if tk.HandlingMode == domain.HandlingModeHuman {
		for _, msg := range linked {
			summary := ""
			if msg.PlatformMsgID == t.inbound.PlatformMsgID {
				summary = in.Text
			}
			events = append(events, imMaterialEvent(tk.ID, t.convID, msg, summary, now))
		}
		for i, id := range domain.NewIDs("tevt", len(events)) {
			events[i].ID = id
		}
		if participantsChanged || len(events) > 1 {
			tk.LastActivityAt = now
			tk.UpdatedAt = now
			if err := t.orch.store.UpdateTicket(ctx, tk, events...); err != nil {
				if errors.Is(err, store.ErrDuplicate) {
					t.record("appended_silent", tk.ID)
					return tool.Result{Output: "材料已收到"}, nil
				}
				return tool.Result{Output: err.Error(), IsError: true}, nil
			}
		} else if err := t.orch.store.AppendTicketEvent(ctx, events[0]); err != nil {
			if errors.Is(err, store.ErrDuplicate) {
				t.record("appended_silent", tk.ID)
				return tool.Result{Output: "材料已收到"}, nil
			}
			return tool.Result{Output: err.Error(), IsError: true}, nil
		}
		if t.onClearPending != nil && len(consumedIDs) > 0 {
			t.onClearPending(ctx, consumedIDs)
		}
		t.record("appended_silent", tk.ID)
		return tool.Result{Output: "appended silently; ticket is in human handling mode (DO NOT reply)"}, nil
	}
	prevStatus := tk.Status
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
	for _, msg := range linked {
		summary := ""
		if msg.PlatformMsgID == t.inbound.PlatformMsgID {
			summary = in.Text
		}
		ev := imMaterialEvent(tk.ID, t.convID, msg, summary, now)
		if prevStatus != domain.TicketStatusInvestigating && prevStatus != tk.Status {
			ev = withPrevStatusPayload(ev, prevStatus)
		}
		if !keepAssist {
			ev.AgentTrigger = "ticket.message_appended"
		}
		events = append(events, ev)
	}
	for i, id := range domain.NewIDs("tevt", len(events)) {
		events[i].ID = id
	}
	if t.orch.OnTicketMessageLinked != nil {
		t.orch.OnTicketMessageLinked(ctx, t.prj, tk.ID, false, linked)
	}
	ackQueued := t.explicitTrigger && !t.silentFollowUp && tk.Status != domain.TicketStatusClosed && store.IMInboundContext(ctx).ID != ""
	if ackQueued {
		ctx = store.WithIMAppendAcknowledgement(ctx)
	}
	if err := t.orch.store.UpdateTicket(ctx, tk, events...); err != nil {
		if errors.Is(err, store.ErrDuplicate) {
			t.record("appended_silent", tk.ID)
			return tool.Result{Output: "材料已收到"}, nil
		}
		if t.onWriteError != nil {
			t.onWriteError(err)
		}
		return tool.Result{}, err
	}
	if t.onClearPending != nil && len(consumedIDs) > 0 {
		t.onClearPending(ctx, consumedIDs)
	}
	if !keepAssist && t.orch.OnHandoff != nil {
		t.orch.OnHandoff("dispatcher", tk.ID)
	}
	t.record("appended", tk.ID)
	return tool.Result{Output: "appended and dispatched to ticket agent"}, nil
}

func relatedMessages(inbound channel.InboundMessage, window []channel.InboundMessage, selected []string) []channel.InboundMessage {
	var messages []channel.InboundMessage
	for _, msg := range window {
		if msg.ConvPlatformID != inbound.ConvPlatformID || msg.PlatformMsgID == "" || msg.PlatformMsgID == inbound.PlatformMsgID {
			continue
		}
		if msg.PlatformMsgID == inbound.ReplyToMsgID || slices.Contains(selected, msg.PlatformMsgID) {
			messages = append(messages, msg)
		}
	}
	return messages
}

func sameInbound(a, b channel.InboundMessage) bool {
	return a.SenderID == b.SenderID && strings.TrimSpace(a.Text) == strings.TrimSpace(b.Text) && a.PlatformMsgID == b.PlatformMsgID
}

// materialTime is where a linked message belongs on the timeline: its send time, as long as
// the platform supplied one that is not in the future, otherwise the moment it was linked.
// Only conversation linked while the ticket is created is backdated this way. Later supplements
// keep the linking time, because the ticket agent reads what is new by position in the timeline.
func materialTime(msg channel.InboundMessage, now time.Time) time.Time {
	if msg.SentAt.IsZero() || msg.SentAt.After(now) {
		return now
	}
	return msg.SentAt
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
	if msg.ConvType == channel.ConvGroup && msg.ConversationTitle != "" {
		payload["conversation_title"] = msg.ConversationTitle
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

func isExplicitTrigger(convType channel.ConvType, mentionsBot bool, trigger string) bool {
	return convType == channel.ConvDirect || mentionsBot || (trigger != "" && trigger != "im.context")
}

type ticketProgress struct {
	Summary          string
	PendingQuestions []string
	UserAdvice       string
	FixedVersion     string
	PublicFinding    string
}

func buildTicketProgress(ctx context.Context, st store.Store, tk *domain.Ticket) ticketProgress {
	if tk.HandlingMode == domain.HandlingModeHuman ||
		tk.Status == domain.TicketStatusEscalated ||
		tk.Status == domain.TicketStatusHumanHandling {
		return ticketProgress{Summary: "已转人工处理，AI 保持静默"}
	}
	events, _ := st.ListTicketEvents(ctx, tk.ID)
	p := ticketProgress{PublicFinding: ticket.LatestPublicFinding(events)}
	switch tk.Status {
	case domain.TicketStatusInvestigating:
		p.Summary = "工单已受理，正在排队或持续排查处理中"
		runs, _ := st.ListAgentRuns(ctx, tk.ID)
		for _, run := range runs {
			if run.Role == domain.AgentRoleTicket && run.Status == "running" {
				p.Summary = "技术支持问题正在自动排查分析中，目前尚未得出最终结论"
				return p
			}
		}
		for i := len(events) - 1; i >= 0; i-- {
			switch events[i].Type {
			case "agent_budget_exhausted":
				p.Summary = "最近一次自动排查达到额度上限，尚未得出结论"
				return p
			case "agent_outcome_missing":
				p.Summary = "最近一次自动排查尚未得出结论，工单仍待排查"
				return p
			case "agent_run_unavailable":
				p.Summary = "当前正在等待排查处理（自动排查环境暂未就绪）"
				return p
			}
		}
	case domain.TicketStatusWaitingInfo:
		p.Summary = "当前正在等待提问人补充更多现象或报错信息，补充后将继续排查"
		for i := len(events) - 1; i >= 0; i-- {
			if events[i].Type != "agent_report" {
				continue
			}
			var payload struct {
				Questions []string `json:"questions"`
			}
			if json.Unmarshal(events[i].Payload, &payload) != nil || len(payload.Questions) == 0 {
				continue
			}
			for _, question := range payload.Questions {
				if trimmed := strings.TrimSpace(question); trimmed != "" {
					p.PendingQuestions = append(p.PendingQuestions, trimmed)
				}
			}
			if len(p.PendingQuestions) > 0 {
				p.Summary = "当前正在等待提问人补充所需信息，补充后将继续排查"
			}
			break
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
		switch tk.Resolution {
		case "reporter_confirmed", "resolved":
			p.Summary = "问题已确认解决"
		case "fixed":
			p.Summary = "问题已修复"
		default:
			p.Summary = "工单已关闭"
		}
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
	if prog.PublicFinding != "" && tk.Status != domain.TicketStatusClosed {
		fmt.Fprintf(&b, "\n阶段进展：%s", prog.PublicFinding)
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
	return "按工单 ID 或工单号查询当前进展，由系统回复已核对的工单状态、待补充问题或处理建议"
}
func (t *queryTicketTool) Permission() tool.Permission { return tool.PermReadOnly }
func (t *queryTicketTool) Yields() bool                { return true }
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
	return tool.Result{Output: "ticket progress selected"}, nil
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
func (t *escalateTicketTool) Yields() bool                { return true }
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
	senderID      string
	explicit      bool
	acceptsTicket func(*domain.Ticket) bool
	orch          *Orchestrator
	record        func(action, ticketID string)
}

func (t *closeTicketTool) Name() string { return "close_ticket" }
func (t *closeTicketTool) Description() string {
	return "提问人确认问题已解决后关闭工单并触发知识沉淀"
}
func (t *closeTicketTool) Permission() tool.Permission { return tool.PermTicketMutate }
func (t *closeTicketTool) Yields() bool                { return true }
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
		return tool.Result{Output: "无法唯一确认本次要解决的工单，请提问人提供工单号", IsError: true}, nil
	}
	if !t.explicit || t.senderID == "" || tk.ReporterID != t.senderID ||
		tk.Status != domain.TicketStatusAnswered || tk.HandlingMode == domain.HandlingModeHuman {
		return tool.Result{Output: "仅提问人可确认原会话中由 AI 处理的已答复工单", IsError: true}, nil
	}
	now := time.Now().UTC()
	if err := ticket.Transition(tk, domain.TicketStatusClosed, now); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	tk.Resolution = "reporter_confirmed"
	payload, _ := json.Marshal(map[string]any{"action": "reporter_confirmed", "from": domain.TicketStatusAnswered, "to": tk.Status, "resolution": tk.Resolution, "reason": in.Reason})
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
	canIgnoreForHuman func(context.Context, string) bool
	silentFollowUp    bool
}

func (t *ignoreMessageTool) Name() string { return "ignore_message" }
func (t *ignoreMessageTool) Description() string {
	return "仅限未 @ 机器人的群聊上下文监听，或关联已转人工（handling_mode=human）工单需保持静默时调用；私聊或群聊主动 @ 机器人遇到闲聊/打招呼/问进展时禁止调用本工具"
}
func (t *ignoreMessageTool) Permission() tool.Permission { return tool.PermReadOnly }
func (t *ignoreMessageTool) Yields() bool                { return true }
func (t *ignoreMessageTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"reason":{"type":"string","description":"简要说明忽略原因（仅内部日志记录，不对外发送）"},"ticket_id":{"type":"string","description":"人工处理中的关联工单 ID"}},"required":["reason"]}`)
}
func (t *ignoreMessageTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Reason   string `json:"reason"`
		TicketID string `json:"ticket_id"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if t.explicitTrigger && !t.silentFollowUp && !t.canIgnoreForHuman(ctx, in.TicketID) {
		return tool.Result{
			Output:  "当前为私聊或群聊主动 @ 触发，未确认关联人工工单，不可静默忽略。新业务诉求请建单，进度请查询，闲聊或询问职责请调用 reply_duty。",
			IsError: true,
		}, nil
	}
	if t.record != nil {
		t.record("ignored", "")
	}
	return tool.Result{Output: "ignored: " + strings.TrimSpace(in.Reason), Yields: true}, nil
}

type replyDutyTool struct {
	record func(action, ticketID string)
}

func (*replyDutyTool) Name() string { return "reply_duty" }
func (*replyDutyTool) Description() string {
	return "仅用于主动触发的寒暄、测试、纯致谢或询问机器人职责，由系统发送固定说明"
}
func (*replyDutyTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)
}
func (*replyDutyTool) Permission() tool.Permission { return tool.PermIMSend }
func (*replyDutyTool) Yields() bool                { return true }
func (t *replyDutyTool) Run(_ context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in map[string]json.RawMessage
	if json.Unmarshal(args, &in) != nil || in == nil || len(in) != 0 {
		return tool.Result{Output: "reply_duty 只接受空对象", IsError: true}, nil
	}
	t.record("duty", "")
	return tool.Result{Output: "duty reply selected"}, nil
}

type clarifyPendingMaterialTool struct {
	orch            *Orchestrator
	inbound         channel.InboundMessage
	window          []channel.InboundMessage
	explicitTrigger bool
	silentFollowUp  bool
	linkedTicketID  string
	onMarkPending   func(ctx context.Context, msgIDs []string)
	setReply        func(text string)
	record          func(action, ticketID string)
}

func (t *clarifyPendingMaterialTool) Name() string { return "clarify_pending_material" }
func (t *clarifyPendingMaterialTool) Description() string {
	return "当收到纯附件或归属不明消息且无法高置信确定属于已有工单时，暂挂材料（不写入任何工单）并简短反问用户确认归属或问题现象"
}
func (t *clarifyPendingMaterialTool) Permission() tool.Permission { return tool.PermIMSend }
func (t *clarifyPendingMaterialTool) Yields() bool                { return true }
func (t *clarifyPendingMaterialTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"message_ids":{"type":"array","items":{"type":"string"},"description":"本次需要暂挂的平台消息 ID（当前消息会自动包含）"},"question":{"type":"string","description":"给用户的简短澄清问题（非技术口径，列出候选工单号和标题，询问补充哪张单或新问题）"}},"required":["question"]}`)
}
func (t *clarifyPendingMaterialTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		MessageIDs []string `json:"message_ids"`
		Question   string   `json:"question"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if !t.explicitTrigger || t.silentFollowUp || t.linkedTicketID != "" {
		return tool.Result{Output: "当前场景不支持暂挂反问，请按归并或忽略规则处理", IsError: true}, nil
	}
	question := strings.TrimSpace(in.Question)
	if question == "" {
		return tool.Result{Output: "question is required", IsError: true}, nil
	}
	if err := t.orch.guard.Check(nil, question, false); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	seen := map[string]bool{}
	var pendingIDs []string
	addID := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		pendingIDs = append(pendingIDs, id)
	}
	addID(t.inbound.PlatformMsgID)
	for _, id := range in.MessageIDs {
		for _, m := range t.window {
			if m.PlatformMsgID == id && (t.inbound.ConvType != channel.ConvDirect || m.SenderID == t.inbound.SenderID) {
				addID(id)
			}
		}
	}
	if t.onMarkPending != nil && len(pendingIDs) > 0 {
		t.onMarkPending(ctx, pendingIDs)
	}
	t.setReply(question)
	t.record("clarify", "")
	return tool.Result{Output: "pending material held and clarification question queued"}, nil
}

type discardPendingMaterialTool struct {
	inbound         channel.InboundMessage
	hasPending      bool
	explicitTrigger bool
	onClearPending  func(ctx context.Context, msgIDs []string)
	setReply        func(text string)
	record          func(action, ticketID string)
}

func (t *discardPendingMaterialTool) Name() string { return "discard_pending_material" }
func (t *discardPendingMaterialTool) Description() string {
	return "当用户说明刚才发送的暂挂附件发错了或不需要处理时，清理暂挂记录且不改动任何工单"
}
func (t *discardPendingMaterialTool) Permission() tool.Permission { return tool.PermIMSend }
func (t *discardPendingMaterialTool) Yields() bool                { return true }
func (t *discardPendingMaterialTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"reason":{"type":"string"}},"required":["reason"]}`)
}
func (t *discardPendingMaterialTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if !t.explicitTrigger || !t.hasPending {
		return tool.Result{Output: "当前没有待清理的暂挂材料", IsError: true}, nil
	}
	if t.onClearPending != nil {
		t.onClearPending(ctx, nil)
	}
	t.setReply("好的，已忽略刚才发送的文件，不影响已有工单。")
	t.record("discarded", "")
	return tool.Result{Output: "pending material discarded: " + strings.TrimSpace(in.Reason)}, nil
}

type reassignTicketMessagesTool struct {
	orch                  *Orchestrator
	prj                   *domain.Project
	convID                string
	inbound               channel.InboundMessage
	acceptsTicket         func(*domain.Ticket) bool
	onReassignAttachments func(ctx context.Context, fromTicketID, toTicketID string, platformMsgIDs []string, rolledBack bool)
	setReply              func(tk *domain.Ticket, text string)
	record                func(action, ticketID string)
}

func (t *reassignTicketMessagesTool) Name() string { return "reassign_ticket_messages" }
func (t *reassignTicketMessagesTool) Description() string {
	return "当用户澄清之前的消息或附件关联错了工单时，从原工单撤回或迁移到目标工单，并在安全条件下恢复原工单状态"
}
func (t *reassignTicketMessagesTool) Permission() tool.Permission { return tool.PermTicketMutate }
func (t *reassignTicketMessagesTool) Yields() bool                { return true }
func (t *reassignTicketMessagesTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"from_ticket_id":{"type":"string","description":"误归并的原工单 ID"},"to_ticket_id":{"type":"string","description":"可选：要迁往的目标工单 ID；留空表示仅从原工单撤回"},"platform_msg_ids":{"type":"array","items":{"type":"string"},"description":"可选：需迁移或撤回的平台消息 ID；留空时自动匹配近期补充批次"},"reason":{"type":"string"}},"required":["from_ticket_id","reason"]}`)
}
func (t *reassignTicketMessagesTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		FromTicketID   string   `json:"from_ticket_id"`
		ToTicketID     string   `json:"to_ticket_id"`
		PlatformMsgIDs []string `json:"platform_msg_ids"`
		Reason         string   `json:"reason"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	res, err := reassignMessages(ctx, t.orch, t.prj, t.convID, t.inbound, t.acceptsTicket, t.onReassignAttachments, in.FromTicketID, in.ToTicketID, in.PlatformMsgIDs, in.Reason)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	if res.ToTicket != nil {
		t.setReply(res.ToTicket, fmt.Sprintf("已将相关补充材料从工单 %s 撤回，并关联至工单 %s。", res.FromTicket.Number, res.ToTicket.Number))
		t.record("reassigned", res.ToTicket.ID)
		return tool.Result{Output: fmt.Sprintf("reassigned %d message(s) from %s to %s (rolled_back=%v)", len(res.MovedMsgIDs), res.FromTicket.Number, res.ToTicket.Number, res.RolledBack)}, nil
	}
	t.setReply(nil, fmt.Sprintf("已从工单 %s 撤回相关误发材料。", res.FromTicket.Number))
	t.record("retracted", res.FromTicket.ID)
	return tool.Result{Output: fmt.Sprintf("retracted %d message(s) from %s (rolled_back=%v)", len(res.MovedMsgIDs), res.FromTicket.Number, res.RolledBack)}, nil
}

type reassignResult struct {
	FromTicket  *domain.Ticket
	ToTicket    *domain.Ticket
	MovedMsgIDs []string
	RolledBack  bool
}

func reassignMessages(
	ctx context.Context,
	orch *Orchestrator,
	prj *domain.Project,
	convID string,
	inbound channel.InboundMessage,
	acceptsTicket func(*domain.Ticket) bool,
	onReassignAttachments func(ctx context.Context, fromTicketID, toTicketID string, platformMsgIDs []string, rolledBack bool),
	fromTicketID, toTicketID string,
	platformMsgIDs []string,
	reason string,
) (*reassignResult, error) {
	fromTicketID = strings.TrimSpace(fromTicketID)
	toTicketID = strings.TrimSpace(toTicketID)
	if fromTicketID == "" {
		return nil, errors.New("from_ticket_id is required")
	}
	if toTicketID == fromTicketID {
		return nil, errors.New("目标工单与原工单不能相同")
	}
	fromTk, err := orch.store.GetTicket(ctx, fromTicketID)
	if err != nil {
		return nil, err
	}
	if acceptsTicket != nil && !acceptsTicket(fromTk) {
		return nil, errors.New("原工单不属于当前会话")
	}
	if prj != nil && fromTk.ProjectID != prj.ID {
		return nil, errors.New("from_ticket belongs to another project")
	}

	var toTk *domain.Ticket
	if toTicketID != "" {
		toTk, err = orch.store.GetTicket(ctx, toTicketID)
		if err != nil {
			return nil, err
		}
		if toTk.Status == domain.TicketStatusClosed {
			return nil, errors.New("目标工单已关闭")
		}
		if acceptsTicket != nil && !acceptsTicket(toTk) {
			return nil, errors.New("目标工单不属于当前会话")
		}
		if prj != nil && toTk.ProjectID != prj.ID {
			return nil, errors.New("to_ticket belongs to another project")
		}
		if (inbound.ConvType == channel.ConvDirect || toTk.ConversationType == string(channel.ConvDirect)) &&
			inbound.SenderID != "" && toTk.ReporterID != "" && toTk.ReporterID != inbound.SenderID {
			return nil, errors.New("cannot move direct chat messages into another user's ticket")
		}
	}

	fromEvents, err := orch.store.ListTicketEvents(ctx, fromTk.ID)
	if err != nil {
		return nil, err
	}
	ignored := ticket.IgnoredSupplementEventIDs(fromEvents)
	acceptedIdx := -1
	var acceptedAt time.Time
	for i, ev := range fromEvents {
		if ev != nil && ev.Type == "status_changed" {
			acceptedIdx = i
			acceptedAt = ev.CreatedAt.Truncate(time.Second)
			break
		}
	}

	wantMsgID := map[string]bool{}
	for _, id := range platformMsgIDs {
		if id = strings.TrimSpace(id); id != "" {
			wantMsgID[id] = true
		}
	}

	type candidateMsg struct {
		idx           int
		ev            *domain.TicketEvent
		platformMsgID string
		senderID      string
		prevStatus    domain.TicketStatus
	}
	var pool []candidateMsg
	for i, ev := range fromEvents {
		if ev == nil || ev.Type != "im_message" || ignored[ev.ID] {
			continue
		}
		if acceptedIdx >= 0 && (i <= acceptedIdx || !ev.CreatedAt.Truncate(time.Second).After(acceptedAt)) {
			continue
		}
		var payload struct {
			PlatformMsgID string `json:"platform_msg_id"`
			SenderID      string `json:"sender_id"`
			PrevStatus    string `json:"prev_status"`
		}
		if json.Unmarshal(ev.Payload, &payload) != nil || payload.PlatformMsgID == "" {
			continue
		}
		if len(wantMsgID) > 0 && !wantMsgID[payload.PlatformMsgID] {
			continue
		}
		pool = append(pool, candidateMsg{
			idx:           i,
			ev:            ev,
			platformMsgID: payload.PlatformMsgID,
			senderID:      payload.SenderID,
			prevStatus:    domain.TicketStatus(payload.PrevStatus),
		})
	}
	if len(wantMsgID) == 0 && len(pool) > 0 {
		now := time.Now().UTC()
		var latest *candidateMsg
		for i := len(pool) - 1; i >= 0; i-- {
			if inbound.SenderID != "" && pool[i].senderID != inbound.SenderID {
				continue
			}
			if now.Sub(pool[i].ev.CreatedAt) > 30*time.Minute {
				continue
			}
			latest = &pool[i]
			break
		}
		if latest == nil {
			pool = nil
		} else {
			var batch []candidateMsg
			for _, item := range pool {
				if item.senderID == latest.senderID && latest.ev.CreatedAt.Sub(item.ev.CreatedAt) <= 2*time.Minute && !item.ev.CreatedAt.After(latest.ev.CreatedAt) {
					batch = append(batch, item)
				}
			}
			pool = batch
		}
	}
	if len(pool) == 0 {
		return nil, errors.New("未找到可撤回或迁移的近期补充消息")
	}

	targetSet := map[string]bool{}
	var eventIDs, movedMsgIDs []string
	var restoreStatus domain.TicketStatus
	minIdx := pool[0].idx
	for _, item := range pool {
		targetSet[item.ev.ID] = true
		eventIDs = append(eventIDs, item.ev.ID)
		movedMsgIDs = append(movedMsgIDs, item.platformMsgID)
		if restoreStatus == "" && isRollbackTargetStatus(item.prevStatus) {
			restoreStatus = item.prevStatus
		}
	}

	canRollback := fromTk.HandlingMode == domain.HandlingModeAI &&
		fromTk.Status == domain.TicketStatusInvestigating &&
		restoreStatus != ""
	if canRollback {
		for i := minIdx + 1; i < len(fromEvents); i++ {
			ev := fromEvents[i]
			if ev == nil || targetSet[ev.ID] || ignored[ev.ID] {
				continue
			}
			switch ev.Type {
			case "im_message", "supplement_received", "tech_assist_replied", "agent_report", "conclusion_set", "status_changed":
				canRollback = false
			}
			if !canRollback {
				break
			}
		}
	}

	now := time.Now().UTC()
	retractType := "material_retracted"
	if toTk != nil {
		retractType = "material_reassigned"
	}
	retractPayloadMap := map[string]any{
		"event_ids":        eventIDs,
		"platform_msg_ids": movedMsgIDs,
		"reason":           strings.TrimSpace(reason),
	}
	if toTk != nil {
		retractPayloadMap["to_ticket_id"] = toTk.ID
	}
	if canRollback {
		retractPayloadMap["restored_status"] = string(restoreStatus)
	}
	retractPayload, _ := json.Marshal(retractPayloadMap)
	retractEv := &domain.TicketEvent{
		ID: domain.NewID("tevt"), TicketID: fromTk.ID, Type: retractType,
		Actor: "agent:dispatcher", Payload: retractPayload, CreatedAt: now,
	}

	if canRollback {
		prevAnsweredAt := fromTk.AnsweredAt
		if err := ticket.Transition(fromTk, restoreStatus, now); err != nil {
			canRollback = false
		} else if restoreStatus == domain.TicketStatusAnswered && prevAnsweredAt != nil {
			fromTk.AnsweredAt = prevAnsweredAt
		}
	}
	if fromTk.Status == domain.TicketStatusClosed || fromTk.HandlingMode == domain.HandlingModeHuman {
		if err := orch.store.AppendTicketEvent(ctx, retractEv); err != nil {
			return nil, err
		}
	} else {
		fromTk.UpdatedAt = now
		if err := orch.store.UpdateTicket(ctx, fromTk, retractEv); err != nil {
			return nil, err
		}
	}

	if toTk != nil {
		toPrevStatus := toTk.Status
		toKeepAssist := toTk.Status == domain.TicketStatusWaitingTechAssist
		if toTk.HandlingMode != domain.HandlingModeHuman {
			if !toKeepAssist && toTk.Status == domain.TicketStatusWaitingInfo {
				if err := ticket.Transition(toTk, domain.TicketStatusInvestigating, now); err != nil {
					return nil, err
				}
			} else if !toKeepAssist {
				toTk.LastActivityAt = now
				toTk.UpdatedAt = now
			} else {
				toTk.UpdatedAt = now
			}
		} else {
			toTk.LastActivityAt = now
			toTk.UpdatedAt = now
		}

		var copied []*domain.TicketEvent
		for _, item := range pool {
			var raw map[string]any
			if json.Unmarshal(item.ev.Payload, &raw) != nil {
				raw = map[string]any{}
			}
			delete(raw, "prev_status")
			if toTk.HandlingMode != domain.HandlingModeHuman && toPrevStatus != domain.TicketStatusInvestigating && toPrevStatus != toTk.Status {
				raw["prev_status"] = string(toPrevStatus)
			}
			raw["reassigned_from_ticket_id"] = fromTk.ID
			b, _ := json.Marshal(raw)
			ev := &domain.TicketEvent{
				TicketID: toTk.ID, Type: "im_message", Actor: item.ev.Actor,
				Payload: b, CreatedAt: now, SourceKey: item.ev.SourceKey,
			}
			if toTk.HandlingMode != domain.HandlingModeHuman && !toKeepAssist {
				ev.AgentTrigger = "ticket.message_appended"
			}
			copied = append(copied, ev)
		}
		for i, id := range domain.NewIDs("tevt", len(copied)) {
			copied[i].ID = id
		}
		if err := orch.store.UpdateTicket(ctx, toTk, copied...); err != nil && !errors.Is(err, store.ErrDuplicate) {
			return nil, err
		}
		if toTk.HandlingMode != domain.HandlingModeHuman && !toKeepAssist && orch.OnHandoff != nil {
			orch.OnHandoff("dispatcher", toTk.ID)
		}
	}

	if onReassignAttachments != nil {
		toID := ""
		if toTk != nil {
			toID = toTk.ID
		}
		onReassignAttachments(ctx, fromTk.ID, toID, movedMsgIDs, canRollback)
	}
	return &reassignResult{
		FromTicket:  fromTk,
		ToTicket:    toTk,
		MovedMsgIDs: movedMsgIDs,
		RolledBack:  canRollback,
	}, nil
}

func isRollbackTargetStatus(s domain.TicketStatus) bool {
	return s == domain.TicketStatusWaitingInfo || s == domain.TicketStatusAnswered || s == domain.TicketStatusConfirmedIssue
}

func withPrevStatusPayload(ev *domain.TicketEvent, prev domain.TicketStatus) *domain.TicketEvent {
	var raw map[string]any
	if json.Unmarshal(ev.Payload, &raw) != nil {
		raw = map[string]any{}
	}
	raw["prev_status"] = string(prev)
	ev.Payload, _ = json.Marshal(raw)
	return ev
}

func mergeWindowMessages(pending, window []channel.InboundMessage) []channel.InboundMessage {
	if len(pending) == 0 {
		return window
	}
	seen := make(map[string]bool, len(pending)+len(window))
	out := make([]channel.InboundMessage, 0, len(pending)+len(window))
	for _, m := range pending {
		if m.PlatformMsgID != "" {
			if seen[m.PlatformMsgID] {
				continue
			}
			seen[m.PlatformMsgID] = true
		}
		out = append(out, m)
	}
	for _, m := range window {
		if m.PlatformMsgID != "" && seen[m.PlatformMsgID] {
			continue
		}
		if m.PlatformMsgID != "" {
			seen[m.PlatformMsgID] = true
		}
		out = append(out, m)
	}
	return out
}

func (o *Orchestrator) replyToAction(ctx context.Context, convID string, inbound channel.InboundMessage, action, ticketID string, explicitTrigger bool, acceptsTicket func(*domain.Ticket) bool, dutyText string, overrideTicket *domain.Ticket) (bool, error) {
	if action == "duty" || action == "clarify" || action == "discarded" || action == "reassigned" || action == "retracted" {
		if !explicitTrigger {
			return false, nil
		}
		err := o.sendReply(ctx, convID, inbound, overrideTicket, dutyText)
		if errors.Is(err, channel.ErrHumanModeSilenced) {
			return false, nil
		}
		return err == nil, err
	}
	if action != "created" && !(explicitTrigger && (action == "appended" || action == "queried" || action == "closed")) {
		return false, nil
	}
	if (action == "created" || action == "appended") && inbound.AccountID != "" && store.IMInboundContext(ctx).ID != "" {
		// These acknowledgements were already queued with the ticket write.
		return false, nil
	}
	tk, err := o.store.GetTicket(ctx, ticketID)
	if err != nil {
		return false, err
	}
	if !acceptsTicket(tk) {
		return false, errors.New("reply ticket does not belong to the current conversation")
	}
	var text string
	switch action {
	case "created":
		text = fmt.Sprintf("问题已收到，已为您创建工单 %s，正在为您排查处理中。", tk.Number)
	case "appended":
		text = fmt.Sprintf("补充信息已收到，已关联至工单 %s。", tk.Number)
	case "queried", "closed":
		progress := buildTicketProgress(ctx, o.store, tk)
		text = formatTicketProgressReply(tk, progress)
		if errors.Is(o.guard.Check(tk, text, false), channel.ErrTechnicalLeakage) {
			text = fmt.Sprintf("工单 %s 当前进展：%s。", tk.Number, progress.Summary)
		}
	}
	err = o.sendReply(ctx, convID, inbound, tk, text)
	if errors.Is(err, channel.ErrHumanModeSilenced) {
		return false, nil
	}
	return err == nil, err
}

func (o *Orchestrator) sendReply(ctx context.Context, convID string, inbound channel.InboundMessage, tk *domain.Ticket, text string) error {
	if tk != nil && o.TicketURL != nil {
		if url := o.TicketURL(tk); url != "" && !strings.Contains(text, url) {
			text = strings.TrimRight(text, "\n") + "\n\n工单链接：" + url
		}
	}
	if err := o.guard.Check(tk, text, false); err != nil {
		return err
	}
	senderID := ""
	if inbound.MentionsBot {
		senderID = inbound.SenderID
	}
	mentions := mergeReplyMentions(inbound.ConvType, tk, senderID)
	if sender, ok := o.sender.(channel.TicketSender); ok && inbound.AccountID != "" {
		_, _, err := sender.SendTicketText(ctx, tk, convID, text, mentions)
		return err
	}
	_, err := o.sender.SendText(ctx, convID, text, mentions)
	return err
}

func mergeReplyMentions(convType channel.ConvType, tk *domain.Ticket, senderID string) []string {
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
	return out
}

func messageSourceKey(convID string, msg channel.InboundMessage) string {
	if msg.ConvPlatformID == "" {
		msg.ConvPlatformID = convID
	}
	return msg.TicketSourceKey()
}
