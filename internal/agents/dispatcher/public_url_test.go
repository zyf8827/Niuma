package dispatcher

import (
	"context"
	"strings"
	"testing"

	"niuma/internal/channel"
	"niuma/internal/domain"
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

func TestDispatcher_ReplyAppendsTicketLink(t *testing.T) {
	sender := &captureSender{}
	orch := NewOrchestrator(nil, nil, sender, nil, nil)
	tk := &domain.Ticket{ID: "tkt_1"}
	const page = "https://niuma.example.com/public/tickets/tkt_1/signature"
	const text = "已受理，正在排查。"
	orch.TicketURL = func(*domain.Ticket) string { return page }
	if err := orch.sendReply(t.Context(), "cid", channel.InboundMessage{}, tk, text); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sender.text, "工单链接："+page) {
		t.Fatalf("reply missing ticket link: %s", sender.text)
	}

	orch.TicketURL = nil
	if err := orch.sendReply(t.Context(), "cid", channel.InboundMessage{}, tk, text); err != nil {
		t.Fatal(err)
	}
	if sender.text != text {
		t.Fatalf("reply without a public URL = %q", sender.text)
	}
}
