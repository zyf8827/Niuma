package dingtalk

import (
	"strings"
	"testing"
)

func TestRedactCallbackRaw_MasksSessionWebhook(t *testing.T) {
	raw := []byte(`{"text":{"content":"登录报 500"},"sessionWebhook":"https://oapi.dingtalk.com/robot/sendBySession?session=abcSECRET","createAt":1700000000000,"note":"see ?access_token=tok123&x=1"}`)
	out, truncated := RedactCallbackRaw(raw)
	if truncated {
		t.Fatal("short payload was truncated")
	}
	if strings.Contains(out, "abcSECRET") || strings.Contains(out, "tok123") || strings.Contains(out, "sendBySession") {
		t.Fatalf("credential leaked: %s", out)
	}
	if !strings.Contains(out, "登录报 500") || !strings.Contains(out, "1700000000000") || !strings.Contains(out, debugMask) {
		t.Fatalf("redacted payload lost the message: %s", out)
	}
}

func TestDebugLog_NewestFirstDuplicateAndClear(t *testing.T) {
	log := NewDebugLog(2)
	log.Add("prj", DebugEntry{MsgID: "m1", Text: "a", Source: "http"})
	log.Add("prj", DebugEntry{MsgID: "m1", Text: "a again", Source: "http"})
	log.Add("prj", DebugEntry{MsgID: "m2", Text: "b", Source: "stream"})
	log.Add("", DebugEntry{MsgID: "lost", Text: "unrouted", Source: "stream"})

	own := log.List("prj", false)
	if len(own) != 2 || own[0].MsgID != "m2" || own[1].MsgID != "m1" || !own[1].Duplicate {
		t.Fatalf("project ring: %+v", own)
	}
	if own[0].Text != "b" {
		t.Fatalf("oldest entry was kept: %+v", own)
	}
	withLost := log.List("prj", true)
	if len(withLost) != 3 || withLost[0].MsgID != "lost" || !withLost[0].Unrouted {
		t.Fatalf("unrouted merge: %+v", withLost)
	}
	if n := log.Clear("prj", false); n != 2 {
		t.Fatalf("cleared %d", n)
	}
	if left := log.List("prj", true); len(left) != 1 || left[0].MsgID != "lost" {
		t.Fatalf("unrouted should remain: %+v", left)
	}
	if n := log.Clear("prj", true); n != 1 {
		t.Fatalf("cleared unrouted %d", n)
	}
	if left := log.List("prj", true); len(left) != 0 {
		t.Fatalf("expected empty, got %+v", left)
	}
}
