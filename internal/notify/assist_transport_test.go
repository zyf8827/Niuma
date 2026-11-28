package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSendAssistUserAndEmail(t *testing.T) {
	svc := NewService(SMTPConfig{}, time.Minute)
	msg := Message{Kind: KindTechAssist, TicketNumber: "ERP-9", Title: "协助", Priority: "P1", Summary: "看日志"}

	var gotID, gotTitle, gotMD string
	state, code := svc.SendAssist(context.Background(), Target{Type: TargetDingTalkUser, UserIDs: []string{"u-1"}}, "KW", msg,
		func(_ context.Context, id, title, md string) error {
			gotID, gotTitle, gotMD = id, title, md
			return nil
		})
	if state != assistAccepted || code != "" || gotID != "u-1" || gotTitle != FormatTitle(msg) || !strings.Contains(gotMD, "看日志") {
		t.Fatalf("user assist: state=%s code=%s id=%s title=%s md=%s", state, code, gotID, gotTitle, gotMD)
	}

	state, code = svc.SendAssist(context.Background(), Target{Type: TargetDingTalkUser, UserIDs: []string{"u-1"}}, "KW", msg,
		func(context.Context, string, string, string) error {
			return errors.New("raw secret failure")
		})
	if state != assistFailed || code != "direct" || strings.Contains(code, "secret") {
		t.Fatalf("direct error leaked or wrong state: %s %s", state, code)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	time.Sleep(time.Millisecond)
	state, code = svc.SendAssist(ctx, Target{Type: TargetDingTalkUser, UserIDs: []string{"u-1"}}, "KW", msg,
		func(ctx context.Context, _, _, _ string) error { return ctx.Err() })
	if state != assistUnknown || code != "timeout" {
		t.Fatalf("timeout: state=%s code=%s", state, code)
	}

	state, code = svc.SendAssist(context.Background(), Target{Type: TargetEmail, Emails: []string{"a@corp.com", "b@corp.com"}}, "", msg, nil)
	if state != assistFailed || code != "invalid_target" {
		t.Fatalf("email count: state=%s code=%s", state, code)
	}
}

func TestSendAssistDingTalkGroup(t *testing.T) {
	msg := Message{Kind: KindTechAssist, TicketNumber: "ERP-9", Title: "协助", Priority: "P1", Summary: "看日志"}
	secret := "SEC-test"
	var sawRedirect bool
	svc := NewService(SMTPConfig{}, time.Minute)
	svc.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "oapi.dingtalk.com" || r.URL.Path != "/robot/send" {
			t.Errorf("url %s", r.URL)
		}
		if r.URL.Query().Get("access_token") != "tok" {
			t.Errorf("token %s", r.URL.RawQuery)
		}
		ts, err := strconv.ParseInt(r.URL.Query().Get("timestamp"), 10, 64)
		if err != nil {
			t.Errorf("timestamp: %v", err)
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(strconv.FormatInt(ts, 10) + "\n" + secret))
		want := base64.StdEncoding.EncodeToString(mac.Sum(nil))
		if r.URL.Query().Get("sign") != want {
			t.Errorf("sign got %q", r.URL.Query().Get("sign"))
		}
		b, _ := io.ReadAll(r.Body)
		var payload struct {
			MsgType  string `json:"msgtype"`
			Markdown struct {
				Text string `json:"text"`
			} `json:"markdown"`
		}
		_ = json.Unmarshal(b, &payload)
		if payload.MsgType != "markdown" || !strings.Contains(payload.Markdown.Text, "KW-9") {
			t.Errorf("body %s", b)
		}
		if r.Header.Get("X-Test-Hop") == "2" {
			sawRedirect = true
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"errcode":0,"errmsg":"ok"}`)),
			Header:     make(http.Header),
			Request:    r,
		}, nil
	})

	state, code := svc.SendAssist(context.Background(), Target{
		Type: TargetDingTalkGroup, Secret: secret, URL: "https://oapi.dingtalk.com/robot/send?access_token=tok",
	}, "KW-9", msg, nil)
	if state != assistAccepted || code != "" || sawRedirect {
		t.Fatalf("group: state=%s code=%s redirect=%v", state, code, sawRedirect)
	}

	svc.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"errcode":310000,"errmsg":"keyword secret"}`)),
			Header:     make(http.Header),
			Request:    r,
		}, nil
	})
	state, code = svc.SendAssist(context.Background(), Target{
		Type: TargetDingTalkGroup, Secret: secret, URL: "http://oapi.dingtalk.com/robot/send",
	}, "KW-9", msg, nil)
	if state != assistFailed || code != "invalid_webhook" {
		t.Fatalf("http webhook: %s %s", state, code)
	}
	state, code = svc.SendAssist(context.Background(), Target{
		Type: TargetDingTalkGroup, Secret: secret, URL: "https://oapi.dingtalk.com/robot/send?access_token=tok",
	}, "KW-9", msg, nil)
	if state != assistFailed || code != "errcode_310000" || strings.Contains(code, "keyword") {
		t.Fatalf("errcode: %s %s", state, code)
	}

	svc.httpClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, timeoutNetError{}
	})
	state, code = svc.SendAssist(context.Background(), Target{
		Type: TargetDingTalkGroup, Secret: secret, URL: "https://oapi.dingtalk.com/robot/send?access_token=tok",
	}, "KW-9", msg, nil)
	if state != assistUnknown || code != "timeout" || strings.Contains(code, "boom") {
		t.Fatalf("transport timeout: %s %s", state, code)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type timeoutNetError struct{}

func (timeoutNetError) Error() string   { return "boom raw timeout" }
func (timeoutNetError) Timeout() bool   { return true }
func (timeoutNetError) Temporary() bool { return true }
