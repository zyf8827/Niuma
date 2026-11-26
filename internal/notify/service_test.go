package notify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNotify_OmitsEmptyWebLink(t *testing.T) {
	msg := Message{TicketNumber: "ERP-1", Title: "导出失败", Priority: "P2", Summary: "请缩短时间范围", Reason: "技术协助"}
	md := dingTalkMarkdown(msg)
	if strings.Contains(md, "点击前往") || strings.Contains(md, "](") {
		t.Fatalf("empty web url should omit the link: %s", md)
	}
	mail := emailBody("mendora@corp.com", []string{"a@corp.com"}, msg)
	if strings.Contains(mail, "链接:") {
		t.Fatalf("empty web url should omit the email link: %s", mail)
	}

	msg.WebURL = "https://mendora.example.com/tickets/tkt_1"
	md = dingTalkMarkdown(msg)
	if !strings.Contains(md, "[点击前往 Web 处理](https://mendora.example.com/tickets/tkt_1)") {
		t.Fatalf("expected ticket link, got %s", md)
	}
	mail = emailBody("mendora@corp.com", []string{"a@corp.com"}, msg)
	if !strings.Contains(mail, "链接: https://mendora.example.com/tickets/tkt_1\n") {
		t.Fatalf("expected email link, got %s", mail)
	}
}

func TestNotify_WebhookSignatureAndDedupe(t *testing.T) {
	var gotSig string
	var hits int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		gotSig = r.Header.Get("X-Mendora-Signature")
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	svc := NewService(SMTPConfig{}, 5*time.Minute)
	targets := []Target{{Type: TargetWebhook, URL: ts.URL, Secret: "top-secret"}}
	msg := Message{
		Kind:         KindTechAssist,
		TicketID:     "tkt_1",
		TicketNumber: "ERP-1",
		Title:        "调拨单同步卡住",
		Summary:      "需要 WMS 网关日志",
	}

	sent, skipped, errs := svc.Send(context.Background(), "L1", targets, msg)
	if len(errs) > 0 || sent != 1 || skipped {
		t.Fatalf("expected 1 sent, got sent=%d skipped=%v errs=%v", sent, skipped, errs)
	}
	if !strings.HasPrefix(gotSig, "sha256=") {
		t.Fatalf("expected sha256 HMAC signature, got %q", gotSig)
	}

	// Second send within dedupe window is skipped
	sent, skipped, _ = svc.Send(context.Background(), "L1", targets, msg)
	if !skipped || sent != 0 || hits != 1 {
		t.Fatalf("expected deduplicated second send, sent=%d skipped=%v hits=%d", sent, skipped, hits)
	}
}
