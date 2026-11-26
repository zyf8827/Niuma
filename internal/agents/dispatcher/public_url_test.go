package dispatcher

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"mendora/internal/channel"
	"mendora/internal/domain"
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

func TestBuildWorkbenchContext_IncludesPublicTicketLink(t *testing.T) {
	prj := &domain.Project{Key: "ERP"}
	tickets := []*domain.Ticket{{
		ID: "tkt_1", Number: "ERP-1", Status: domain.TicketStatusInvestigating,
		HandlingMode: domain.HandlingModeAI, Title: "导出失败",
	}}
	got := BuildWorkbenchContext(prj, nil, tickets, nil, "https://mendora.example.com")
	if !strings.Contains(got, "链接:https://mendora.example.com/tickets/tkt_1") {
		t.Fatalf("workbench missing ticket link: %s", got)
	}
	if !strings.Contains(got, "不要编造其它网址") {
		t.Fatalf("workbench missing link instruction: %s", got)
	}
	without := BuildWorkbenchContext(prj, nil, tickets, nil, "")
	if strings.Contains(without, "http") || strings.Contains(without, "/tickets/") {
		t.Fatalf("empty public url should not invent a link: %s", without)
	}
}

func TestGuardedReplyTool_AppendsTicketLink(t *testing.T) {
	sender := &captureSender{}
	reply := &GuardedReplyTool{
		Sender:        sender,
		Guard:         channel.NewOutboundGuard(),
		ConvID:        "cid",
		PublicBaseURL: "https://mendora.example.com",
	}
	args, _ := json.Marshal(map[string]string{"ticket_id": "tkt_1", "text": "已受理，正在排查。"})
	res, err := reply.Run(context.Background(), args, nil)
	if err != nil || res.IsError {
		t.Fatalf("reply failed: %+v err=%v", res, err)
	}
	if !strings.Contains(sender.text, "工单链接：https://mendora.example.com/tickets/tkt_1") {
		t.Fatalf("reply missing ticket link: %s", sender.text)
	}

	sender.text = ""
	reply.PublicBaseURL = ""
	res, err = reply.Run(context.Background(), args, nil)
	if err != nil || res.IsError {
		t.Fatalf("reply without base failed: %+v err=%v", res, err)
	}
	if strings.Contains(sender.text, "工单链接") || strings.Contains(sender.text, "http") {
		t.Fatalf("empty public url should leave the reply unchanged: %s", sender.text)
	}
}
