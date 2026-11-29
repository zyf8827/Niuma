package imhttp

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"niuma/internal/domain"
)

type mockTransport func(*http.Request) (*http.Response, error)

func (fn mockTransport) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestSendWeCom_DeliversToOriginalApplicationUser(t *testing.T) {
	requests := 0
	c := &Client{HTTP: &http.Client{Transport: mockTransport(func(req *http.Request) (*http.Response, error) {
		requests++
		if req.URL.Host != "qyapi.weixin.qq.com" {
			t.Fatalf("unexpected host %s", req.URL.Host)
		}
		var body string
		switch req.URL.Path {
		case "/cgi-bin/gettoken":
			if req.URL.Query().Get("corpid") != "corp" || req.URL.Query().Get("corpsecret") != "app-secret" {
				t.Fatal("incorrect application credentials")
			}
			body = `{"errcode":0,"access_token":"token","expires_in":7200}`
		case "/cgi-bin/message/send":
			var in struct {
				User  string `json:"touser"`
				Agent int    `json:"agentid"`
			}
			if json.NewDecoder(req.Body).Decode(&in) != nil || in.User != "alice" || in.Agent != 100001 || req.URL.Query().Get("access_token") != "token" {
				t.Fatal("incorrect message destination")
			}
			body = `{"errcode":0,"msgid":"receipt"}`
		default:
			t.Fatalf("unexpected path %s", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}}
	a := domain.IMAccount{ID: "app", Platform: domain.IMWeCom, RobotCode: "100001", AppKey: "corp", AppSecret: "app-secret"}
	for range 2 {
		result, err := c.Send(t.Context(), a, "direct", "alice", "alice", "处理完成")
		if err != nil || result.Receipt != "receipt" || result.MessageID != "" {
			t.Fatalf("result=%+v err=%v", result, err)
		}
	}
	if requests != 3 {
		t.Fatalf("expected one token request and two sends, got %d", requests)
	}
}
