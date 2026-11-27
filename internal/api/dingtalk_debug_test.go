package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mendora/internal/auth"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/store"
)

func TestDingTalkDebug_WebhookAppearsRedacted(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	hash, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUser(ctx, &domain.User{
		ID: "viewer", Username: "viewer", PasswordHash: hash, Role: domain.RoleViewer, Active: true,
	}); err != nil {
		t.Fatal(err)
	}
	cfg := domain.DefaultProjectAgentConfig()
	prj := &domain.Project{ID: "prj_dbg", Key: "DBG", Name: "调试", AgentConfig: cfg}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, "viewer", "test")
	if err != nil {
		t.Fatal(err)
	}
	sys := config.Default()
	sys.Storage.DataDir = t.TempDir()
	srv := NewServer(sys, st, authSvc, nil, nil, nil, slog.Default())
	body := `{"conversationId":"cid_dbg","conversationType":"2","conversationTitle":"现场群","msgId":"msg_dbg","msgtype":"text","senderStaffId":"staff_9","senderNick":"李四","createAt":1700000000000,"isInAtList":false,"sessionWebhook":"https://oapi.dingtalk.com/robot/sendBySession?session=super-secret","text":{"content":"调试原文"}}`
	post := func(payload string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/dingtalk/prj_dbg", strings.NewReader(payload))
		resp := httptest.NewRecorder()
		srv.Router().ServeHTTP(resp, req)
		return resp
	}
	if resp := post(body); resp.Code != http.StatusOK {
		t.Fatalf("webhook: %d %s", resp.Code, resp.Body)
	}
	if resp := post(body); resp.Code != http.StatusOK {
		t.Fatalf("second webhook: %d %s", resp.Code, resp.Body)
	}
	srv.WaitDingTalkCallbacks()

	get := func(cookie bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/prj_dbg/dingtalk/debug", nil)
		if cookie {
			req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		}
		resp := httptest.NewRecorder()
		srv.Router().ServeHTTP(resp, req)
		return resp
	}
	if resp := get(false); resp.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated debug: %d %s", resp.Code, resp.Body)
	}
	resp := get(true)
	if resp.Code != http.StatusOK {
		t.Fatalf("debug list: %d %s", resp.Code, resp.Body)
	}
	if strings.Contains(resp.Body.String(), "super-secret") || strings.Contains(resp.Body.String(), "sendBySession") {
		t.Fatalf("debug response leaked sessionWebhook: %s", resp.Body)
	}
	var listed struct {
		Items []struct {
			OK         bool   `json:"ok"`
			Duplicate  bool   `json:"duplicate"`
			Text       string `json:"text"`
			SenderName string `json:"sender_name"`
			Source     string `json:"source"`
			Raw        string `json:"raw"`
		} `json:"items"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Items) != 2 || !listed.Items[0].Duplicate || listed.Items[0].Text != "调试原文" || listed.Items[0].SenderName != "李四" || listed.Items[0].Source != "http" {
		t.Fatalf("debug items: %+v", listed.Items)
	}
	if !strings.Contains(listed.Items[0].Raw, "调试原文") || !strings.Contains(listed.Items[0].Raw, "1700000000000") {
		t.Fatalf("raw lost the message: %s", listed.Items[0].Raw)
	}

	stored, err := st.GetProject(ctx, prj.ID)
	if err != nil {
		t.Fatal(err)
	}
	stored.AgentConfig.DingTalkBot = &domain.DingTalkBotConfig{Enabled: true, AppSecret: "app-secret"}
	if err := st.UpdateProject(ctx, stored); err != nil {
		t.Fatal(err)
	}
	rejected := `{"conversationId":"cid_dbg","conversationType":"1","msgId":"msg_bad","msgtype":"text","senderNick":"王五","text":{"content":"验签失败也要看见"},"sessionWebhook":"https://oapi.dingtalk.com/robot/sendBySession?session=other-secret"}`
	bad := post(rejected)
	if bad.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature: %d %s", bad.Code, bad.Body)
	}
	resp = get(true)
	if strings.Contains(resp.Body.String(), "other-secret") || strings.Contains(resp.Body.String(), "app-secret") {
		t.Fatalf("rejected callback leaked a secret: %s", resp.Body)
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Items) != 3 || listed.Items[0].OK || listed.Items[0].Text != "验签失败也要看见" {
		t.Fatalf("rejected item: %+v", listed.Items)
	}

	del := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/prj_dbg/dingtalk/debug", nil)
	del.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	delResp := httptest.NewRecorder()
	srv.Router().ServeHTTP(delResp, del)
	if delResp.Code != http.StatusOK || !strings.Contains(delResp.Body.String(), `"cleared":3`) {
		t.Fatalf("clear: %d %s", delResp.Code, delResp.Body)
	}
	if resp = get(true); strings.Contains(resp.Body.String(), "调试原文") {
		t.Fatalf("clear did not empty the log: %s", resp.Body)
	}
}
