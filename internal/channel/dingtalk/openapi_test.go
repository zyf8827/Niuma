package dingtalk

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOpenAPIClient_TokenCacheAndSendGroupMessages(t *testing.T) {
	var tokenCalls atomic.Int32
	var sendBodies []map[string]string
	var lastAuthToken string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.0/oauth2/accessToken":
			tokenCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"accessToken": "tok_test_123",
				"expireIn":    7200,
			})
		case "/v1.0/robot/groupMessages/send":
			lastAuthToken = r.Header.Get("x-acs-dingtalk-access-token")
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sendBodies = append(sendBodies, body)
			_ = json.NewEncoder(w).Encode(map[string]any{"processQueryKey": "pq_999"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewOpenAPIClient(srv.URL, "app_key_1", "app_secret_1", "robot_code_1")
	if !c.Configured() {
		t.Fatal("expected OpenAPIClient to be configured")
	}

	id1, err := c.SendGroupText(context.Background(), "cid_1", "已受理", []string{"u_1"})
	if err != nil || id1 != "pq_999" {
		t.Fatalf("SendGroupText failed: id=%q err=%v", id1, err)
	}
	id2, err := c.SendGroupMarkdown(context.Background(), "cid_1", "结论", "建议重试", []string{"u_1"})
	if err != nil || id2 != "pq_999" {
		t.Fatalf("SendGroupMarkdown failed: id=%q err=%v", id2, err)
	}

	if got := tokenCalls.Load(); got != 1 {
		t.Fatalf("expected 1 cached accessToken fetch, got %d", got)
	}
	if lastAuthToken != "tok_test_123" {
		t.Fatalf("expected x-acs-dingtalk-access-token header, got %q", lastAuthToken)
	}
	if len(sendBodies) != 2 {
		t.Fatalf("expected 2 send requests, got %d", len(sendBodies))
	}
	if sendBodies[0]["robotCode"] != "robot_code_1" || sendBodies[0]["msgKey"] != "sampleText" || strings.Contains(sendBodies[0]["msgParam"], "@u_1") {
		t.Fatalf("unexpected sampleText body (OpenAPI must not inject literal @userId): %+v", sendBodies[0])
	}
	if sendBodies[1]["msgKey"] != "sampleMarkdown" || !strings.Contains(sendBodies[1]["msgParam"], "建议重试") || strings.Contains(sendBodies[1]["msgParam"], "@u_1") {
		t.Fatalf("unexpected sampleMarkdown body: %+v", sendBodies[1])
	}

	var dmBody map[string]any
	srvDM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.0/oauth2/accessToken":
			_ = json.NewEncoder(w).Encode(map[string]any{"accessToken": "tok_dm", "expireIn": 7200})
		case "/v1.0/robot/oToMessages/batchSend":
			_ = json.NewDecoder(r.Body).Decode(&dmBody)
			_ = json.NewEncoder(w).Encode(map[string]any{"processQueryKey": "pq_dm_1"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvDM.Close()

	cDM := NewOpenAPIClient(srvDM.URL, "app_dm", "sec_dm", "robot_dm")
	dmID, err := cDM.SendDirectMarkdown(context.Background(), "staff_dm_1", "进度更新", "单聊排查结果")
	if err != nil || dmID != "pq_dm_1" {
		t.Fatalf("SendDirectMarkdown failed: id=%q err=%v", dmID, err)
	}
	userIDs, _ := dmBody["userIds"].([]any)
	if len(userIDs) != 1 || userIDs[0] != "staff_dm_1" || dmBody["msgKey"] != "sampleMarkdown" {
		t.Fatalf("unexpected batchSend body: %+v", dmBody)
	}
	if strings.Contains(dmBody["msgParam"].(string), "@staff_dm_1") {
		t.Fatalf("DM must not append @staff_dm_1: %v", dmBody["msgParam"])
	}
}
