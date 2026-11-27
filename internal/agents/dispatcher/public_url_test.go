package dispatcher

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"mendora/internal/channel"
	"mendora/internal/domain"
	"mendora/internal/store"
)

type captureSender struct {
	text string
}

func (c *captureSender) Capabilities() channel.Capabilities { return channel.Capabilities{} }
func (c *captureSender) SendText(_ context.Context, _, text string, _ []string) (string, error) {
	c.text = text
	return "msg_1", nil
}
func (c *captureSender) SendMarkdown(context.Context, string, string, string, []string) (string, error) {
	return "", nil
}

func TestGuardedReplyTool_AppendsTicketLink(t *testing.T) {
	sender := &captureSender{}
	st := store.NewMemoryStore()
	if err := st.CreateTicket(context.Background(), &domain.Ticket{ID: "tkt_1"}); err != nil {
		t.Fatal(err)
	}
	const page = "https://mendora.example.com/public/tickets/tkt_1/signature"
	reply := &GuardedReplyTool{
		Sender:    sender,
		Guard:     channel.NewOutboundGuard(),
		ConvID:    "cid",
		Store:     st,
		TicketURL: func(*domain.Ticket) string { return page },
	}
	args, _ := json.Marshal(map[string]string{"ticket_id": "tkt_1", "text": "已受理，正在排查。"})
	res, err := reply.Run(context.Background(), args, nil)
	if err != nil || res.IsError {
		t.Fatalf("reply failed: %+v err=%v", res, err)
	}
	if !strings.Contains(sender.text, "工单链接："+page) {
		t.Fatalf("reply missing ticket link: %s", sender.text)
	}

	sender.text = ""
	reply.TicketURL = nil
	res, err = reply.Run(context.Background(), args, nil)
	if err != nil || res.IsError {
		t.Fatalf("reply without base failed: %+v err=%v", res, err)
	}
	if strings.Contains(sender.text, "工单链接") || strings.Contains(sender.text, "http") {
		t.Fatalf("empty public url should leave the reply unchanged: %s", sender.text)
	}
}
