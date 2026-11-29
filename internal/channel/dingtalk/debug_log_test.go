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
	log.Add("prj", DebugEntry{AccountID: "a", MsgID: "m1", Text: "a", Source: "http"})
	log.Add("prj", DebugEntry{AccountID: "a", MsgID: "m1", Text: "a again", Source: "http"})
	log.Add("prj", DebugEntry{AccountID: "a", MsgID: "m2", Text: "b", Source: "stream"})
	log.Add("prj", DebugEntry{AccountID: "b", MsgID: "m1", Source: "stream"})

	own := log.ListAccount("prj", "a")
	if len(own) != 2 || own[0].MsgID != "m2" || own[1].MsgID != "m1" || !own[1].Duplicate || own[0].Text != "b" {
		t.Fatalf("account ring: %+v", own)
	}
	if n := log.ClearAccount("prj", "a"); n != 2 || len(log.ListAccount("prj", "a")) != 0 {
		t.Fatalf("cleared %d", n)
	}
	if left := log.ListAccount("prj", "b"); len(left) != 1 || left[0].MsgID != "m1" || left[0].Duplicate {
		t.Fatalf("second account should remain isolated: %+v", left)
	}
}
