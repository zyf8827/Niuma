package dingtalk

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"mendora/internal/channel"
	"mendora/internal/domain"
)

func TestParseBotCallback_RichTextAndReply(t *testing.T) {
	raw := []byte(`{
		"conversationId": "cid_abc",
		"conversationType": "2",
		"msgId": "msg_99",
		"msgtype": "richText",
		"senderStaffId": "staff_1",
		"senderNick": "张三",
		"createAt": 1708327204136,
		"isInAtList": true,
		"sessionWebhook": "https://oapi.dingtalk.com/robot/sendBySession?session=xyz",
		"content": {"richText": [{"text": "页面打不开"}]},
		"isReplyMsg": true,
		"repliedMsg": {"msgId": "msg_88"}
	}`)
	msg, webhook, err := ParseBotCallback(raw)
	if err != nil {
		t.Fatalf("ParseBotCallback failed: %v", err)
	}
	if msg.ConvPlatformID != "cid_abc" || msg.Text != "页面打不开" || msg.ReplyToMsgID != "msg_88" || !msg.MentionsBot || webhook == "" {
		t.Fatalf("unexpected parsed callback: msg=%+v webhook=%q", msg, webhook)
	}
}

func TestBotSender_EnforcesGuards(t *testing.T) {
	var sent int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sent++
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	sender := NewBotSender()

	// Silenced for human_handling ticket
	tkHuman := &domain.Ticket{Number: "ERP-3", Status: domain.TicketStatusHumanHandling, HandlingMode: domain.HandlingModeHuman}
	if err := sender.SendMarkdown(context.Background(), ts.URL, tkHuman, "进展", "测试", nil, false); !errors.Is(err, channel.ErrHumanModeSilenced) {
		t.Fatalf("expected ErrHumanModeSilenced, got %v", err)
	}

	// Non-technical conclusion card succeeds
	tkAI := &domain.Ticket{
		ID: "t1", Number: "ERP-2", Status: domain.TicketStatusAnswered, HandlingMode: domain.HandlingModeAI,
		AIConclusion: &domain.Conclusion{UserAdvice: "建议每次筛选 3 天以内分批导出。"},
	}
	if err := sender.SendConclusionCard(context.Background(), ts.URL, tkAI, "http://localhost:8080"); err != nil || sent != 1 {
		t.Fatalf("expected conclusion card sent, err=%v sent=%d", err, sent)
	}
}
