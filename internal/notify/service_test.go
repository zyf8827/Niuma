package notify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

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
