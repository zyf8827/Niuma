package dingtalk

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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

func TestBotSender_ConclusionCardUsesPublicURL(t *testing.T) {
	var raw []byte
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()
	sender := NewBotSender()
	tk := &domain.Ticket{
		ID: "tkt_1", Number: "ERP-2", Status: domain.TicketStatusAnswered, HandlingMode: domain.HandlingModeAI,
		AIConclusion: &domain.Conclusion{UserAdvice: "请缩短导出时间范围。"},
	}

	if err := sender.SendConclusionCard(context.Background(), ts.URL, tk, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "actionURL") || strings.Contains(string(raw), "/tickets/") {
		t.Fatalf("empty public url must not emit a ticket link: %s", raw)
	}

	if err := sender.SendConclusionCard(context.Background(), ts.URL, tk, "https://mendora.example.com/"); err != nil {
		t.Fatal(err)
	}
	var payload struct {
		ActionCard struct {
			Text string              `json:"text"`
			Btns []map[string]string `json:"btns"`
		} `json:"actionCard"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	page := "https://mendora.example.com/tickets/tkt_1"
	if !strings.Contains(payload.ActionCard.Text, "[查看工单]("+page+")") {
		t.Fatalf("card text missing ticket link: %s", payload.ActionCard.Text)
	}
	if len(payload.ActionCard.Btns) != 3 || payload.ActionCard.Btns[0]["actionURL"] != page+"?card_action=confirm_resolved" {
		t.Fatalf("unexpected buttons: %+v", payload.ActionCard.Btns)
	}
}

func TestVerifyCallbackSignature_ExpiryErrcodeAndMarkdownMention(t *testing.T) {
	now := time.UnixMilli(1700000000000).UTC()
	tsHeader := fmt.Sprintf("%d", now.UnixMilli())
	secret := "sec_test_123"
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(tsHeader + "\n" + secret))
	validSign := base64.StdEncoding.EncodeToString(mac.Sum(nil))

	if err := VerifyCallbackSignature(secret, tsHeader, validSign, now.Add(5*time.Minute)); err != nil {
		t.Fatalf("expected valid signature, got %v", err)
	}
	if err := VerifyCallbackSignature(secret, tsHeader, "wrong", now); err == nil {
		t.Fatal("expected error for invalid signature")
	}
	if err := VerifyCallbackSignature(secret, tsHeader, validSign, now.Add(2*time.Hour)); err == nil {
		t.Fatal("expected error for expired timestamp")
	}

	raw := []byte(`{
		"conversationId":"cid_full",
		"conversationType":"2",
		"conversationTitle":"售后群",
		"robotCode":"ding_bot_1",
		"msgId":"m_full",
		"msgtype":"text",
		"senderStaffId":"u_1",
		"senderNick":"张三",
		"createAt":1700000000000,
		"isInAtList":true,
		"sessionWebhook":"https://oapi.dingtalk.com/robot/sendBySession?session=abc",
		"sessionWebhookExpiredTime":1700007200000,
		"text":{"content":"报错了"}
	}`)
	parsed, err := ParseBotCallbackFull(raw)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.ConversationTitle != "售后群" || parsed.RobotCode != "ding_bot_1" || parsed.SessionWebhookExpiresAt.UnixMilli() != 1700007200000 {
		t.Fatalf("unexpected parsed metadata: %+v", parsed)
	}

	// HTTP 200 with non-zero errcode must return error; SendMarkdown appends @staff_1.
	var capturedMD map[string]any
	var returnErrCode bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if returnErrCode {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"errcode":310000,"errmsg":"session expired"}`))
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&capturedMD)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer ts.Close()

	sender := NewBotSender()
	if err := sender.SendMarkdown(context.Background(), ts.URL, nil, "通知", "排查完成", []string{"staff_1"}, false); err != nil {
		t.Fatalf("SendMarkdown failed: %v", err)
	}
	mdObj := capturedMD["markdown"].(map[string]any)
	if !strings.Contains(mdObj["text"].(string), "@staff_1") {
		t.Fatalf("expected @staff_1 appended in markdown text, got %q", mdObj["text"])
	}

	returnErrCode = true
	if err := sender.SendMarkdown(context.Background(), ts.URL, nil, "通知", "重试", nil, false); err == nil || !strings.Contains(err.Error(), "310000") {
		t.Fatalf("expected errcode 310000 failure, got %v", err)
	}
}
