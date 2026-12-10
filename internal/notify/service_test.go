package notify

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"slices"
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
	mail := emailBody("niuma@corp.com", []string{"a@corp.com"}, msg)
	if strings.Contains(mail, "链接:") {
		t.Fatalf("empty web url should omit the email link: %s", mail)
	}

	msg.WebURL = "https://niuma.example.com/tickets/tkt_1"
	md = dingTalkMarkdown(msg)
	if !strings.Contains(md, "[点击前往 Web 处理](https://niuma.example.com/tickets/tkt_1)") {
		t.Fatalf("expected ticket link, got %s", md)
	}
	mail = emailBody("niuma@corp.com", []string{"a@corp.com"}, msg)
	if !strings.Contains(mail, "链接: https://niuma.example.com/tickets/tkt_1\n") {
		t.Fatalf("expected email link, got %s", mail)
	}
}

func TestNotify_WebhookSignatureAndDedupe(t *testing.T) {
	var gotSig string
	var hits int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		gotSig = r.Header.Get("X-NiuMa-Signature")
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

func TestSend_ProjectTicketChannels(t *testing.T) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	type mailResult struct {
		commands []string
		body     string
		err      error
	}
	mail := make(chan mailResult, 1)
	go func() {
		result := mailResult{}
		defer func() { mail <- result }()
		conn, err := listener.AcceptTCP()
		if err != nil {
			result.err = err
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		smtp := textproto.NewConn(conn)
		result.err = smtp.PrintfLine("220 test SMTP")
		for result.err == nil {
			var command string
			command, result.err = smtp.ReadLine()
			if result.err != nil {
				return
			}
			result.commands = append(result.commands, command)
			if command == "DATA" {
				if result.err = smtp.PrintfLine("354 send data"); result.err != nil {
					return
				}
				var body []byte
				body, result.err = smtp.ReadDotBytes()
				result.body = string(body)
				if result.err == nil {
					result.err = smtp.PrintfLine("250 accepted")
				}
				return
			}
			result.err = smtp.PrintfLine("250 OK")
		}
	}()

	svc := NewService(SMTPConfig{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, From: "niuma@corp.com"}, time.Minute)
	msg := Message{
		Kind:         KindTicketCreated,
		TicketID:     "tkt_1",
		TicketNumber: "ERP-1",
		Title:        "导出报表超时",
		Priority:     "P2",
		Source:       "钉钉群聊",
		Reporter:     "张云飞",
		WebURL:       "https://niuma.example.com/tickets/tkt_1",
	}
	svc.httpClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var payload struct {
			Markdown struct{ Title, Text string }
		}
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if payload.Markdown.Title != "[新建工单] ERP-1 · 导出报表超时" || !strings.Contains(payload.Markdown.Text, "钉钉群聊（张云飞）") ||
			!strings.Contains(payload.Markdown.Text, msg.WebURL) || !strings.HasPrefix(payload.Markdown.Text, "工单通知") || req.URL.Query().Get("sign") == "" {
			t.Fatalf("unexpected DingTalk notification: %+v", payload)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"errcode":0}`))}, nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	sent, skipped, errs := svc.Send(ctx, "project", []Target{
		{Type: TargetEmail, Emails: []string{"ops@corp.com", "lead@corp.com"}},
		{Type: TargetDingTalkGroup, URL: "https://oapi.dingtalk.com/robot/send?access_token=test", Secret: "test", Keyword: "工单通知"},
	}, msg)
	if sent != 2 || skipped || len(errs) != 0 {
		t.Fatalf("expected both channels to accept the notification: sent=%d skipped=%v errs=%v", sent, skipped, errs)
	}
	result := <-mail
	if result.err != nil || !slices.Contains(result.commands, "RCPT TO:<ops@corp.com>") ||
		!slices.Contains(result.commands, "RCPT TO:<lead@corp.com>") || !strings.Contains(result.body, msg.WebURL) {
		t.Fatalf("unexpected SMTP delivery: %+v", result)
	}
}

func TestNotify_FormatTitleAndMarkdown(t *testing.T) {
	withTitle := Message{
		Kind:         KindTicketCreated,
		TicketNumber: "TJ-8",
		Title:        "导出报表\n超时",
		Priority:     "P1",
		Source:       "钉钉群聊",
		Reporter:     "张云飞",
		Summary:      "导出报表\n超时",
		WebURL:       "https://niuma.example.com/tickets/tkt_8",
	}
	if got := FormatTitle(withTitle); got != "[新建工单] TJ-8 · 导出报表 超时" {
		t.Fatalf("unexpected title with subject: %q", got)
	}
	withoutTitle := Message{Kind: KindTicketCreated, TicketNumber: "TJ-8"}
	if got := FormatTitle(withoutTitle); got != "[新建工单] TJ-8" {
		t.Fatalf("unexpected title without subject: %q", got)
	}

	md := dingTalkMarkdown(withTitle)
	if !strings.Contains(md, "### [新建工单] TJ-8 · 导出报表 超时") ||
		!strings.Contains(md, "\n- **来源**：钉钉群聊（张云飞）") ||
		!strings.Contains(md, "\n- **优先级**：P1") ||
		!strings.Contains(md, "\n- [点击前往 Web 处理](https://niuma.example.com/tickets/tkt_8)") {
		t.Fatalf("unexpected markdown for full message: %s", md)
	}
	if strings.Contains(md, "**摘要**") {
		t.Fatalf("markdown should omit summary when identical to title: %s", md)
	}

	withTitle.Summary = "点击导出按钮 30 秒后报 504"
	if got := dingTalkMarkdown(withTitle); !strings.Contains(got, "\n- **摘要**：点击导出按钮 30 秒后报 504") {
		t.Fatalf("markdown should include distinct summary: %s", got)
	}

	sourceOnly := dingTalkMarkdown(Message{Kind: KindTicketCreated, TicketNumber: "TJ-9", Title: "登录异常", Source: "Web"})
	if !strings.Contains(sourceOnly, "\n- **来源**：Web") {
		t.Fatalf("expected source-only label, got %s", sourceOnly)
	}

	reporterOnly := dingTalkMarkdown(Message{Kind: KindTicketCreated, TicketNumber: "TJ-10", Title: "登录异常", Reporter: "张三"})
	if !strings.Contains(reporterOnly, "\n- **来源**：张三") {
		t.Fatalf("expected reporter-only label, got %s", reporterOnly)
	}
}
