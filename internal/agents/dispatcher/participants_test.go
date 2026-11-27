package dispatcher

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"mendora/internal/channel"
	"mendora/internal/domain"
	"mendora/internal/store"
)

type captureMentionsSender struct {
	text     string
	mentions []string
}

func (c *captureMentionsSender) Capabilities() channel.Capabilities { return channel.Capabilities{} }
func (c *captureMentionsSender) SendText(_ context.Context, _, text string, mentionIDs []string) (string, error) {
	c.text = text
	c.mentions = append([]string(nil), mentionIDs...)
	return "msg_1", nil
}
func (c *captureMentionsSender) SendMarkdown(context.Context, string, string, string, []string) (string, error) {
	return "", nil
}

func TestBuildWorkbenchContextForConversation_DirectVsGroup(t *testing.T) {
	prj := &domain.Project{Key: "ERP"}
	tickets := []*domain.Ticket{{
		ID:               "tkt_1",
		Number:           "ERP-1",
		Status:           domain.TicketStatusInvestigating,
		HandlingMode:     domain.HandlingModeAI,
		ReporterID:       "u_a",
		ReporterName:     "张三",
		ConversationType: string(channel.ConvGroup),
		Participants: []domain.TicketParticipant{
			{ID: "u_a", Name: "张三"},
			{ID: "u_b", Name: "李四"},
		},
		Title: "导出失败",
	}}
	win := []channel.InboundMessage{{
		ConvType:   channel.ConvGroup,
		SenderID:   "u_b",
		SenderName: "李四",
		SentAt:     time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC),
		Text:       "我也遇到同样的问题",
	}}

	grpPrompt := BuildWorkbenchContextForConversation(prj, nil, tickets, win, "", channel.ConvGroup)
	if !strings.Contains(grpPrompt, "当前会话类型：群聊") {
		t.Fatalf("expected group session type in prompt: %s", grpPrompt)
	}
	if !strings.Contains(grpPrompt, "相关人:张三(u_a), 李四(u_b)") {
		t.Fatalf("expected participants on workbench board: %s", grpPrompt)
	}
	if !strings.Contains(grpPrompt, "李四(ID:u_b)") {
		t.Fatalf("expected sender ID in lookback window: %s", grpPrompt)
	}

	dmPrompt := BuildWorkbenchContextForConversation(prj, nil, nil, nil, "", channel.ConvDirect)
	if !strings.Contains(dmPrompt, "当前会话类型：1 对 1 单聊") || !strings.Contains(dmPrompt, "近期单聊回溯窗口") {
		t.Fatalf("expected direct chat prompt semantics: %s", dmPrompt)
	}
}

func TestDispatcher_GroupMergeAssociatesParticipantsAndMentionsAll(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_1", Key: "ERP", Name: "ERP"}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	orch := NewOrchestrator(st, nil, nil, channel.NewOutboundGuard(), nil)

	win := []channel.InboundMessage{
		{ConvPlatformID: "cid_g1", ConvType: channel.ConvGroup, SenderID: "u_a", SenderName: "张三", Text: "导出报错"},
		{ConvPlatformID: "cid_g1", ConvType: channel.ConvGroup, SenderID: "u_c", SenderName: "王五", Text: "我这边导出也卡住了"},
	}
	createTool := &createTicketTool{
		orch:    orch,
		prj:     prj,
		convID:  "cid_g1",
		inbound: win[0],
		window:  win,
		record:  func(string, string) {},
	}
	createArgs, _ := json.Marshal(map[string]any{
		"title":           "导出报错",
		"summary":         "张三和王五反馈导出异常",
		"participant_ids": []string{"u_c"},
	})
	res, err := createTool.Run(ctx, createArgs, nil)
	if err != nil || res.IsError {
		t.Fatalf("create_ticket failed: %+v err=%v", res, err)
	}
	var created struct {
		TicketID string `json:"ticket_id"`
	}
	_ = json.Unmarshal([]byte(res.Output), &created)

	// Another group member (u_b / 李四) adds feedback to the same ticket.
	appendTool := &appendToTicketTool{
		orch:   orch,
		prj:    prj,
		convID: "cid_g1",
		inbound: channel.InboundMessage{
			ConvPlatformID: "cid_g1",
			ConvType:       channel.ConvGroup,
			PlatformMsgID:  "m_2",
			SenderID:       "u_b",
			SenderName:     "李四",
			Text:           "补充一下，我这里也是 500",
		},
		window: win,
		record: func(string, string) {},
	}
	appendArgs, _ := json.Marshal(map[string]any{"ticket_id": created.TicketID})
	res, err = appendTool.Run(ctx, appendArgs, nil)
	if err != nil || res.IsError {
		t.Fatalf("append_to_ticket failed: %+v err=%v", res, err)
	}

	tk, err := st.GetTicket(ctx, created.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := []string{"u_a", "u_c", "u_b"}
	if !reflect.DeepEqual(tk.ParticipantIDs(), wantIDs) {
		t.Fatalf("expected participants %v, got %v", wantIDs, tk.ParticipantIDs())
	}

	// Replying to the group ticket automatically mentions all associated participants.
	sender := &captureMentionsSender{}
	replyTool := &GuardedReplyTool{
		Store:    st,
		Sender:   sender,
		Guard:    channel.NewOutboundGuard(),
		ConvID:   "cid_g1",
		ConvType: channel.ConvGroup,
	}
	replyArgs, _ := json.Marshal(map[string]any{"ticket_id": created.TicketID, "text": "已定位原因，请稍后重试。"})
	res, err = replyTool.Run(ctx, replyArgs, nil)
	if err != nil || res.IsError {
		t.Fatalf("reply failed: %+v err=%v", res, err)
	}
	if !reflect.DeepEqual(sender.mentions, wantIDs) {
		t.Fatalf("expected group reply mentions %v, got %v", wantIDs, sender.mentions)
	}
}

func TestDispatcher_DirectChatRejectsCrossUserMergeAndOmitsMentions(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_1", Key: "ERP", Name: "ERP"}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	orch := NewOrchestrator(st, nil, nil, channel.NewOutboundGuard(), nil)

	dmTicket := &domain.Ticket{
		ID:               "tkt_dm_a",
		ProjectID:        prj.ID,
		Number:           "ERP-1",
		Title:            "单聊问题",
		Status:           domain.TicketStatusInvestigating,
		HandlingMode:     domain.HandlingModeAI,
		ReporterID:       "u_a",
		ReporterName:     "张三",
		Participants:     []domain.TicketParticipant{{ID: "u_a", Name: "张三"}},
		ConversationID:   "cid_dm_a",
		SourceChannel:    "dingtalk",
		ConversationType: string(channel.ConvDirect),
	}
	if err := st.CreateTicket(ctx, dmTicket); err != nil {
		t.Fatal(err)
	}

	// Different user attempting to merge into User A's direct ticket must be rejected.
	appendTool := &appendToTicketTool{
		orch:   orch,
		prj:    prj,
		convID: "cid_dm_a",
		inbound: channel.InboundMessage{
			ConvPlatformID: "cid_dm_a",
			ConvType:       channel.ConvDirect,
			PlatformMsgID:  "m_dm_b",
			SenderID:       "u_b",
			SenderName:     "李四",
			Text:           "我也问一下",
		},
		record: func(string, string) {},
	}
	appendArgs, _ := json.Marshal(map[string]any{"ticket_id": dmTicket.ID})
	res, err := appendTool.Run(ctx, appendArgs, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected cross-user direct chat merge to be rejected, got: %+v", res)
	}

	// Direct chat reply must never include @ mentions.
	sender := &captureMentionsSender{}
	replyTool := &GuardedReplyTool{
		Store:    st,
		Sender:   sender,
		Guard:    channel.NewOutboundGuard(),
		ConvID:   "cid_dm_a",
		ConvType: channel.ConvDirect,
	}
	replyArgs, _ := json.Marshal(map[string]any{
		"ticket_id":   dmTicket.ID,
		"text":        "已受理。",
		"mention_ids": []string{"u_a"},
	})
	res, err = replyTool.Run(ctx, replyArgs, nil)
	if err != nil || res.IsError {
		t.Fatalf("direct reply failed: %+v err=%v", res, err)
	}
	if len(sender.mentions) != 0 {
		t.Fatalf("expected no mentions in direct chat, got %v", sender.mentions)
	}
}
