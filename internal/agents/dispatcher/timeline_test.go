package dispatcher

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"niuma/internal/channel"
	"niuma/internal/domain"
	"niuma/internal/store"
)

// Listed events are ordered by created_at then id, as PostgreSQL does.
func listedByTime(events []*domain.TicketEvent) []*domain.TicketEvent {
	ordered := slices.Clone(events)
	slices.SortStableFunc(ordered, func(a, b *domain.TicketEvent) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return ordered
}

func createFromConversation(t *testing.T, st store.Store, window []channel.InboundMessage, contextIDs ...string) []*domain.TicketEvent {
	t.Helper()
	prj := &domain.Project{ID: "prj_1", Key: "ERP", Name: "ERP"}
	if err := st.CreateProject(context.Background(), prj); err != nil {
		t.Fatal(err)
	}
	createTool := &createTicketTool{
		orch: NewOrchestrator(st, nil, nil, channel.NewOutboundGuard(), nil), prj: prj, convID: "cid_1",
		inbound: window[len(window)-1], window: window, record: func(string, string) {},
	}
	args, _ := json.Marshal(map[string]any{"title": "登录激活扫码异常", "context_message_ids": contextIDs})
	res, err := createTool.Run(context.Background(), args, nil)
	if err != nil || res.IsError {
		t.Fatalf("create_ticket failed: %+v err=%v", res, err)
	}
	var created struct {
		TicketID string `json:"ticket_id"`
	}
	if json.Unmarshal([]byte(res.Output), &created) != nil || created.TicketID == "" {
		t.Fatalf("create_ticket output = %s", res.Output)
	}
	events, err := st.ListTicketEvents(context.Background(), created.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// A ticket raised from a conversation opens in the order the conversation happened, with each
// linked message at its own send time instead of the moment the ticket was created.
func TestCreateTicketTool_LinkedConversationKeepsSendOrder(t *testing.T) {
	first := time.Now().UTC().Add(-8 * time.Minute).Truncate(time.Second)
	window := []channel.InboundMessage{
		{ConvPlatformID: "cid_1", ConvType: channel.ConvDirect, PlatformMsgID: "m_1", SenderID: "u_a", SenderName: "张云飞", SentAt: first, Text: "[图片]\n[图片]"},
		{ConvPlatformID: "cid_1", ConvType: channel.ConvDirect, PlatformMsgID: "m_2", SenderID: "u_a", SenderName: "张云飞", SentAt: first.Add(4 * time.Minute), Text: "登录激活扫码的地方"},
		{ConvPlatformID: "cid_1", ConvType: channel.ConvDirect, PlatformMsgID: "m_3", SenderID: "u_a", SenderName: "张云飞", SentAt: first.Add(6 * time.Minute), Text: "升级到工单排查"},
	}
	events := createFromConversation(t, store.NewMemoryStore(), window, "m_1", "m_2")
	if len(events) != 4 {
		t.Fatalf("expected 4 events, got %d", len(events))
	}
	for i, msg := range window {
		if events[i].Type != "im_message" || domain.EventMaterialText(events[i]) != msg.Text || !events[i].CreatedAt.Equal(msg.SentAt) {
			t.Fatalf("event %d = %s %s @%s, want the message %q sent at %s", i, events[i].Type, events[i].Payload, events[i].CreatedAt, msg.Text, msg.SentAt)
		}
	}
	if events[3].Type != "status_changed" || !events[3].CreatedAt.After(window[2].SentAt) {
		t.Fatalf("acceptance = %s @%s, want it after the message that raised the ticket", events[3].Type, events[3].CreatedAt)
	}
	if !slices.Equal(listedByTime(events), events) {
		t.Fatalf("timeline reorders when listed by time: %+v", events)
	}
}

// A message without a send time shares the ticket's instant. Same-instant events must keep
// the order context, raising message, ticket rather than fall back to whichever id sorts first.
func TestCreateTicketTool_SameInstantEventsKeepCreationOrder(t *testing.T) {
	window := []channel.InboundMessage{
		{ConvPlatformID: "cid_1", ConvType: channel.ConvDirect, PlatformMsgID: "m_1", SenderID: "u_a", SenderName: "张云飞", Text: "导出报错"},
		{ConvPlatformID: "cid_1", ConvType: channel.ConvDirect, PlatformMsgID: "m_2", SenderID: "u_a", SenderName: "张云飞", Text: "升级到工单排查"},
	}
	events := createFromConversation(t, store.NewMemoryStore(), window, "m_1")
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d", len(events))
	}
	wantTexts := []string{"导出报错", "升级到工单排查"}
	for i, want := range wantTexts {
		if events[i].Type != "im_message" || domain.EventMaterialText(events[i]) != want {
			t.Fatalf("event %d = %s %s, want the message %q", i, events[i].Type, events[i].Payload, want)
		}
	}
	if events[2].Type != "status_changed" {
		t.Fatalf("last event = %s, want the acceptance", events[2].Type)
	}
	for i := 1; i < len(events); i++ {
		if !events[i].CreatedAt.Equal(events[0].CreatedAt) || events[i].ID <= events[i-1].ID {
			t.Fatalf("same-instant events %d and %d do not sort in creation order: %s/%s %s/%s",
				i-1, i, events[i-1].ID, events[i-1].CreatedAt, events[i].ID, events[i].CreatedAt)
		}
	}
	if !slices.Equal(listedByTime(events), events) {
		t.Fatalf("timeline reorders when listed by time: %+v", events)
	}
}
