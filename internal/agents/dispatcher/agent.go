package dispatcher

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"mendora/internal/channel"
	"mendora/internal/domain"
	"mendora/internal/harness/memory"
	"mendora/internal/harness/tool"
	"mendora/internal/store"
)

// BuildWorkbenchContext assembles a bounded per-event context for the Dispatcher Agent (02-architecture §4.2)
// instead of maintaining an unbounded conversation history.
func BuildWorkbenchContext(prj *domain.Project, mem *memory.Manager, activeTickets []*domain.Ticket, windowMessages []channel.InboundMessage) string {
	var b strings.Builder
	b.WriteString("你是 Mendora 的调度管理 Agent（Dispatcher），是唯一允许在 IM 中对外发言的 Agent。\n")
	b.WriteString("硬约束：\n")
	b.WriteString("1. 对外回复严禁出现代码路径、SQL、堆栈等技术术语，只给清晰易懂的业务建议。\n")
	b.WriteString("2. 凡 handling_mode=human 的工单（已转人工/人工接管），严禁发送任何回复消息。\n\n")
	if prj.ProfileMD != "" {
		b.WriteString("## Project 档案\n" + prj.ProfileMD + "\n\n")
	}
	if mem != nil {
		if m, err := mem.Read(prj.Key, domain.AgentRoleDispatcher); err == nil {
			b.WriteString("## 调度 Agent 私有记忆\n" + m + "\n\n")
		}
	}
	b.WriteString("## 当前进行中的工单看板\n")
	if len(activeTickets) == 0 {
		b.WriteString("- 暂无进行中工单\n")
	} else {
		for _, t := range activeTickets {
			fmt.Fprintf(&b, "- %s | 状态:%s | 模式:%s | 上报人:%s | %s\n", t.Number, t.Status, t.HandlingMode, t.ReporterName, t.Title)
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

// GuardedReplyTool wraps channel.Sender with OutboundGuard to enforce human-mode silence and non-tech replies.
type GuardedReplyTool struct {
	Store  store.Store
	Sender channel.Sender
	Guard  *channel.OutboundGuard
	ConvID string
}

func (t *GuardedReplyTool) Name() string                { return "reply" }
func (t *GuardedReplyTool) Description() string         { return "向当前群聊发送非技术视角的回复消息（受 OutboundGuard 保护）" }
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
	if err := t.Guard.Check(tk, in.Text, false); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	msgID, err := t.Sender.SendText(ctx, t.ConvID, in.Text, in.MentionIDs)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	return tool.Result{Output: "sent:" + msgID, Yields: true}, nil
}
