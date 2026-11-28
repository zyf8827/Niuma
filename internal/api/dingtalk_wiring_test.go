package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"mendora/internal/auth"
	"mendora/internal/channel"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/harness/llm"
	"mendora/internal/harness/memory"
	"mendora/internal/knowledge/builtin"
	"mendora/internal/store"
)

func TestDingTalkWiring_CallbackDispatcherCorrelationSilenceAndRelay(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_dt", Key: "DT", Name: "钉钉测试", Status: "active"}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("testpass")
	if err != nil {
		t.Fatal(err)
	}
	user := &domain.User{ID: "admin", Username: "admin", DisplayName: "Admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var outbound []map[string]any
	dtSessionSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		outbound = append(outbound, p)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer dtSessionSrv.Close()

	kb := builtin.NewService(t.TempDir())
	const kbPath = "faq/login.md"
	const kbExcerpt = "请清除浏览器缓存后重新登录。"
	if _, err := kb.Write(prj.Key, kbPath, "# 登录异常\n\n"+kbExcerpt, "test", "fixture"); err != nil {
		t.Fatal(err)
	}

	var createdTicketID string
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []llm.Message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		sys := req.Messages[0].Content
		if strings.Contains(sys, "Dispatcher") {
			// Dispatcher loop: create_ticket -> reply
			last := req.Messages[len(req.Messages)-1]
			if last.Role == "user" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []any{map[string]any{
						"finish_reason": "tool_calls",
						"message": map[string]any{
							"role": "assistant",
							"tool_calls": []any{map[string]any{
								"id": "d_1", "type": "function",
								"function": map[string]string{
									"name":      "create_ticket",
									"arguments": `{"title":"登录页面报 500","summary":"用户反馈登录页报错"}`,
								},
							}},
						},
					}},
				})
				return
			}
			var created struct {
				TicketID     string `json:"ticket_id"`
				TicketNumber string `json:"ticket_number"`
			}
			_ = json.Unmarshal([]byte(last.Content), &created)
			createdTicketID = created.TicketID
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []any{map[string]any{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []any{map[string]any{
							"id": "d_2", "type": "function",
							"function": map[string]string{
								"name":      "reply",
								"arguments": `{"ticket_id":"` + created.TicketID + `","text":"已为您受理工单 ` + created.TicketNumber + `，正在排查中。"}`,
							},
						}},
					},
				}},
			})
			return
		}

		// Ticket agent loop: submit_conclusion with KB evidence
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []any{map[string]any{
						"id": "t_1", "type": "function",
						"function": map[string]string{
							"name":      "submit_conclusion",
							"arguments": `{"summary":"缓存导致登录失败","user_advice":"请清除浏览器缓存后重新登录。","confidence":"high","evidence":[{"type":"kb","path":"` + kbPath + `","excerpt":"` + kbExcerpt + `"}]}`,
						},
					}},
				},
			}},
		})
	}))
	defer modelSrv.Close()

	sysCfg := config.Default()
	sysCfg.Server.PublicBaseURL = "https://mendora.example.com"
	sysCfg.Storage.DataDir = t.TempDir()
	sysCfg.LLM.DefaultModelProfile = "test"
	sysCfg.LLM.RoleDefaultProfiles["dispatcher"] = "test"
	sysCfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	sysCfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: modelSrv.URL, APIKey: "secret-key"}

	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, user.Username, "testpass")
	if err != nil {
		t.Fatal(err)
	}
	mem := memory.NewManager(sysCfg.Storage.DataDir)
	s := NewServer(sysCfg, st, authSvc, mem, kb, nil, slog.Default())
	router := s.Router()

	cbBody := map[string]any{
		"conversationId":   "cid_dt_1",
		"conversationType": "2",
		"msgId":            "msg_1",
		"msgtype":          "text",
		"senderStaffId":    "staff_1",
		"senderNick":       "张三",
		"createAt":         time.Now().UnixMilli(),
		"isInAtList":       true,
		"sessionWebhook":   dtSessionSrv.URL,
		"text":             map[string]string{"content": "登录页面报 500"},
	}
	rawCB, _ := json.Marshal(cbBody)

	// 1. First @ callback creates ticket asynchronously via Dispatcher and sends ack text back to sessionWebhook.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/dingtalk/"+prj.ID, bytes.NewReader(rawCB))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("webhook returned %d: %s", w.Code, w.Body)
	}
	var cbResp struct {
		Accepted bool   `json:"accepted"`
		Async    bool   `json:"async"`
		MsgID    string `json:"msg_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &cbResp); err != nil {
		t.Fatal(err)
	}
	if !cbResp.Accepted || !cbResp.Async || cbResp.MsgID != "msg_1" {
		t.Fatalf("unexpected callback response: %+v", cbResp)
	}
	s.WaitDingTalkCallbacks()
	createdTickets, err := st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID})
	if err != nil || len(createdTickets) == 0 {
		t.Fatalf("expected async callback to create ticket, got %d err=%v", len(createdTickets), err)
	}
	createdTicketID = createdTickets[0].ID

	pageURL := s.publicTicketURL(createdTicketID)
	apiPath := "/api/v1" + strings.TrimPrefix(pageURL, sysCfg.Server.PublicBaseURL)
	publicGET := func(path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != status {
			t.Fatalf("ticket response got %d, want %d", response.Code, status)
		}
		return response
	}
	publicResponse := publicGET(apiPath, http.StatusOK)
	var publicFields map[string]json.RawMessage
	if err := json.Unmarshal(publicResponse.Body.Bytes(), &publicFields); err != nil {
		t.Fatal(err)
	}
	if len(publicFields) != 8 || publicFields["symptom_text"] == nil ||
		publicFields["milestones"] == nil || publicFields["summary"] != nil || publicFields["reporter_id"] != nil ||
		string(publicFields["title"]) != `"登录页面报 500"` ||
		string(publicFields["status"]) != `"investigating"` || publicResponse.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected public payload: %s", publicResponse.Body)
	}
	publicGET(apiPath[:strings.LastIndex(apiPath, "/")+1]+strings.Repeat("A", 43), http.StatusNotFound)
	publicGET("/api/v1/tickets/"+createdTicketID, http.StatusUnauthorized)
	key, err := loadTicketLinkKey(sysCfg.Storage.DataDir)
	if err != nil || !strings.HasSuffix(pageURL, "/"+ticketLinkSignature(key, createdTicketID)) {
		t.Fatal("ticket link signature did not survive a key reload")
	}

	// 2. Duplicate push/pull of the same msg_1 is deduplicated and creates no second ticket.
	actionDup, _, err := s.ProcessDingTalkMessage(ctx, prj.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_dt_1", ConvType: channel.ConvGroup,
		PlatformMsgID: "msg_1", SenderID: "staff_1", SenderName: "张三",
		SentAt: time.Now().UTC(), Kind: "text", Text: "登录页面报 500", Source: channel.SourcePull,
	}, "")
	if err != nil || actionDup != "deduped" {
		t.Fatalf("expected deduped action, got %q err=%v", actionDup, err)
	}

	// 3. Unmentioned follow-up reply message attaches silently to the ticket.
	actionFollow, attachedID, err := s.ProcessDingTalkMessage(ctx, prj.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_dt_1", ConvType: channel.ConvGroup,
		PlatformMsgID: "msg_2", SenderID: "staff_1", SenderName: "张三",
		SentAt: time.Now().UTC(), Kind: "text", Text: "补充一下截图报错 500",
		ReplyToMsgID: "msg_1", Source: channel.SourcePull,
	}, "")
	if err != nil || actionFollow != "attached_silent" || attachedID != createdTicketID {
		t.Fatalf("expected silent attach, got action=%q id=%q err=%v", actionFollow, attachedID, err)
	}

	// 4. Ticket agent runs and sends conclusion ActionCard back to DingTalk sessionWebhook.
	if err := s.ProcessTicketAgentEvent(context.Background()); err != nil {
		t.Fatal(err)
	}
	if body := publicGET(apiPath, http.StatusOK).Body.String(); !strings.Contains(body, `"status":"answered"`) ||
		!strings.Contains(body, `"user_advice":"请清除浏览器缓存后重新登录。"`) ||
		strings.Contains(body, "缓存导致登录失败") || strings.Contains(body, kbPath) {
		t.Fatalf("unexpected public conclusion: %s", body)
	}

	// 5. Takeover to human mode -> AI outbound is silenced, but manual relay succeeds.
	takeoverReq := httptest.NewRequest(http.MethodPost, "/api/v1/tickets/"+createdTicketID+"/actions", strings.NewReader(`{"action":"takeover"}`))
	takeoverReq.Header.Set("Content-Type", "application/json")
	takeoverReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	takeoverResp := httptest.NewRecorder()
	router.ServeHTTP(takeoverResp, takeoverReq)
	if takeoverResp.Code != http.StatusOK {
		t.Fatalf("takeover failed: %d %s", takeoverResp.Code, takeoverResp.Body)
	}

	tkHuman, err := st.GetTicket(ctx, createdTicketID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.dingtalk.botSender.SendMarkdown(ctx, dtSessionSrv.URL, tkHuman, "AI回复", "测试", nil, false); err == nil {
		t.Fatal("expected AI outbound to be blocked in human mode")
	}

	relayReq := httptest.NewRequest(http.MethodPost, "/api/v1/tickets/"+createdTicketID+"/relay-reply", strings.NewReader(`{"content":"工程师已介入，请稍候 5 分钟重试。"}`))
	relayReq.Header.Set("Content-Type", "application/json")
	relayReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	relayResp := httptest.NewRecorder()
	router.ServeHTTP(relayResp, relayReq)
	if relayResp.Code != http.StatusOK {
		t.Fatalf("relay-reply failed: %d %s", relayResp.Code, relayResp.Body)
	}

	conclusionReq := httptest.NewRequest(http.MethodPut, "/api/v1/tickets/"+createdTicketID+"/human-conclusion", strings.NewReader(`{"human_conclusion_md":"已确认，请重新连接设备。"}`))
	conclusionReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	conclusionResp := httptest.NewRecorder()
	router.ServeHTTP(conclusionResp, conclusionReq)
	if conclusionResp.Code != http.StatusOK {
		t.Fatalf("save human conclusion failed: %d %s", conclusionResp.Code, conclusionResp.Body)
	}
	var publicAfterRelay publicTicket
	if err := json.Unmarshal(publicGET(apiPath, http.StatusOK).Body.Bytes(), &publicAfterRelay); err != nil {
		t.Fatal(err)
	}
	if publicAfterRelay.HumanConclusionMD != "已确认，请重新连接设备。" || publicAfterRelay.Status != domain.TicketStatusHumanHandling {
		t.Fatalf("unexpected public human conclusion: %+v", publicAfterRelay)
	}
	if reply := publicAfterRelay.LatestReply; reply == nil || reply.Content != "工程师已介入，请稍候 5 分钟重试。" || reply.CreatedAt.IsZero() {
		t.Fatalf("unexpected public reply: %+v", reply)
	}

	mu.Lock()
	defer mu.Unlock()
	// Expected outbound messages: 1) Dispatcher text ack, 2) Ticket conclusion ActionCard, 3) Manual relay Markdown.
	if len(outbound) != 3 {
		t.Fatalf("expected 3 DingTalk outbound payloads, got %d: %+v", len(outbound), outbound)
	}
	if outbound[0]["msgtype"] != "text" || outbound[1]["msgtype"] != "actionCard" || outbound[2]["msgtype"] != "markdown" {
		t.Fatalf("unexpected outbound msgtypes: %v, %v, %v", outbound[0]["msgtype"], outbound[1]["msgtype"], outbound[2]["msgtype"])
	}
	if ack := outbound[0]["text"].(map[string]any)["content"].(string); !strings.Contains(ack, pageURL) {
		t.Fatal("DingTalk acknowledgment is missing the public ticket link")
	}
	cardButtons := outbound[1]["actionCard"].(map[string]any)["btns"].([]any)
	if len(cardButtons) != 1 || cardButtons[0].(map[string]any)["actionURL"] != pageURL {
		t.Fatal("DingTalk conclusion card must link to the public ticket page")
	}

}

func TestDingTalkWiring_GroupBindingColdStartAntiLoopAndFallback(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_dt_bind", Key: "DT", Name: "群绑定测试", Status: "active"}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("testpass")
	if err != nil {
		t.Fatal(err)
	}
	user := &domain.User{ID: "admin", Username: "admin", DisplayName: "Admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var openAPISent []map[string]string
	openAPISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.0/oauth2/accessToken":
			_ = json.NewEncoder(w).Encode(map[string]any{"accessToken": "tok_api_1", "expireIn": 7200})
		case "/v1.0/robot/groupMessages/send":
			var p map[string]string
			if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			openAPISent = append(openAPISent, p)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"processQueryKey": "pq_bind_1"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer openAPISrv.Close()

	tmp := t.TempDir()
	phaseFile := filepath.Join(tmp, "phase.txt")
	sendLog := filepath.Join(tmp, "send.log")
	if err := os.WriteFile(phaseFile, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeDws := filepath.Join(tmp, "dws")
	script := `#!/bin/sh
PHASE=$(cat ` + phaseFile + `)
case "$*" in
  "auth status --format json")
    echo '{"authenticated":true,"user_id":"bot_staff_1","user_name":"Mendora助手"}'
    ;;
  "chat +my-groups --format json")
    echo '{"groups":[{"openConversationId":"cid_bind_1","name":"客户反馈群1","memberCount":10,"type":"group"},{"openConversationId":"cid_bind_dws","name":"客户反馈群2","memberCount":5,"type":"group"}]}'
    ;;
  "chat message list --conversation-id cid_bind_dws"*)
    echo '{"messages":[]}'
    ;;
  "chat message list --conversation-id cid_bind_1"*)
    if [ "$PHASE" = "1" ]; then
      echo '{"messages":[{"messageId":"m_hist_1","text":"@Mendora助手 历史旧报错","senderStaffId":"u_old","senderNick":"王五","createTime":"2026-04-10T09:00:00Z","isInAtList":true}]}'
    elif [ "$PHASE" = "2" ]; then
      echo '{"messages":[{"messageId":"m_hist_1","text":"@Mendora助手 历史旧报错","senderStaffId":"u_old","senderNick":"王五","createTime":"2026-04-10T09:00:00Z","isInAtList":true},{"messageId":"m_new_1","text":"登录页紧急报错 502","senderStaffId":"u_cust","senderNick":"赵六","createTime":"2026-04-12T10:00:00Z"}]}'
    else
      echo '{"messages":[{"messageId":"m_hist_1","text":"@Mendora助手 历史旧报错","senderStaffId":"u_old","senderNick":"王五","createTime":"2026-04-10T09:00:00Z","isInAtList":true},{"messageId":"m_new_1","text":"登录页紧急报错 502","senderStaffId":"u_cust","senderNick":"赵六","createTime":"2026-04-12T10:00:00Z"},{"messageId":"m_echo_bot","text":"机器人自己的消息","senderStaffId":"bot_staff_1","senderNick":"Mendora助手","createTime":"2026-04-12T10:01:00Z"},{"messageId":"m_echo_fp","text":"已受理您的反馈，工单编号：**DT-1**，正在为您排查处理。","senderStaffId":"u_mirror","senderNick":"机器人镜像","createTime":"2026-04-12T10:02:00Z"}]}'
    fi
    ;;
  "chat message send "*)
    echo "$@" >> ` + sendLog + `
    echo '{"openMessageId":"msg_dws_sent_1"}'
    ;;
  *)
    echo "unexpected args: $@" >&2
    exit 1
    ;;
esac
`
	if err := os.WriteFile(fakeDws, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	sysCfg := config.Default()
	sysCfg.Storage.DataDir = tmp
	configureMockDispatcherLLM(t, sysCfg)
	sysCfg.Channel.DwsConfigDir = filepath.Join(tmp, "dws_cfg")
	sysCfg.Channel.DingTalkAppKey = "app_key_bind"
	sysCfg.Channel.DingTalkAppSecret = "app_secret_bind"
	sysCfg.Channel.DingTalkOpenAPIBase = openAPISrv.URL
	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, user.Username, "testpass")
	if err != nil {
		t.Fatal(err)
	}
	mem := memory.NewManager(tmp)
	kb := builtin.NewService(tmp)
	s := NewServer(sysCfg, st, authSvc, mem, kb, nil, slog.Default())
	s.dingtalk.dwsBinary = fakeDws
	if s.dingtalk.dwsClient != nil {
		s.dingtalk.dwsClient.Binary = fakeDws
	}
	router := s.Router()

	// 1. Fetch dws groups for admin binding UI.
	grpReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/dws/groups", nil)
	grpReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	grpResp := httptest.NewRecorder()
	router.ServeHTTP(grpResp, grpReq)
	if grpResp.Code != http.StatusOK || !strings.Contains(grpResp.Body.String(), "cid_bind_1") {
		t.Fatalf("GET /system/dws/groups failed: %d %s", grpResp.Code, grpResp.Body)
	}

	// 2. Bind groups to Project AgentConfig (Enterprise Internal App Bot model, no custom webhook fields).
	cfgPayload := `{
		"dingtalk_groups": [
			{"conversation_id":"cid_bind_1","name":"客户反馈群1","enabled":true,"trigger_keywords":["紧急"]},
			{"conversation_id":"cid_bind_dws","name":"客户反馈群2","enabled":true}
		]
	}`
	putReq := httptest.NewRequest(http.MethodPut, "/api/v1/projects/"+prj.ID+"/agent-config", strings.NewReader(cfgPayload))
	putReq.Header.Set("Content-Type", "application/json")
	putReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	putResp := httptest.NewRecorder()
	router.ServeHTTP(putResp, putReq)
	if putResp.Code != http.StatusOK {
		t.Fatalf("PUT agent-config failed: %d %s", putResp.Code, putResp.Body)
	}
	var updatedPrj domain.Project
	if err := json.Unmarshal(putResp.Body.Bytes(), &updatedPrj); err != nil {
		t.Fatal(err)
	}
	if len(updatedPrj.AgentConfig.DingTalkGroups) != 2 || updatedPrj.AgentConfig.DingTalkGroups[0].ConversationID != "cid_bind_1" {
		t.Fatalf("expected saved dingtalk_groups, got %+v", updatedPrj.AgentConfig.DingTalkGroups)
	}

	// 3. Initial poll (Phase 1): seeds cold-start watermark without creating tickets from old history.
	if err := s.PollDingTalkGroups(ctx); err != nil {
		t.Fatalf("initial PollDingTalkGroups failed: %v", err)
	}
	tks, err := st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID})
	if err != nil || len(tks) != 0 {
		t.Fatalf("expected 0 tickets on cold-start poll, got %d err=%v", len(tks), err)
	}

	flows, unsubscribe := s.live.Subscribe()
	defer unsubscribe()

	// 4. Second poll (Phase 2): new message matching trigger_keywords creates ticket & sends via Tier-2 Enterprise OpenAPI.
	if err := os.WriteFile(phaseFile, []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.PollDingTalkGroups(ctx); err != nil {
		t.Fatalf("second PollDingTalkGroups failed: %v", err)
	}
	tks, err = st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID})
	if err != nil || len(tks) != 1 || tks[0].ConversationID != "cid_bind_1" {
		t.Fatalf("expected 1 ticket for cid_bind_1, got %+v err=%v", tks, err)
	}
	mu.Lock()
	outCountAfterPhase2 := len(openAPISent)
	mu.Unlock()
	if outCountAfterPhase2 != 1 {
		t.Fatalf("expected 1 outbound reply via OpenAPI groupMessages/send, got %d", outCountAfterPhase2)
	}

	assertFlowDirections(t, flows, prj.ID, [][2]string{
		{"dingtalk", "dispatcher"}, {"dispatcher", tks[0].ID}, {"dispatcher", "dingtalk"},
	})

	// 5. Third poll (Phase 3): bot's own sender_id & self outbound fingerprint messages are ignored cleanly.
	if err := os.WriteFile(phaseFile, []byte("3"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.PollDingTalkGroups(ctx); err != nil {
		t.Fatalf("third PollDingTalkGroups failed: %v", err)
	}
	tks, err = st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID})
	if err != nil || len(tks) != 1 {
		t.Fatalf("expected anti-loop filter to prevent extra tickets, got %d err=%v", len(tks), err)
	}
	mu.Lock()
	outCountAfterPhase3 := len(openAPISent)
	mu.Unlock()
	if outCountAfterPhase3 != 1 {
		t.Fatalf("expected no extra outbound on anti-loop poll, got %d", outCountAfterPhase3)
	}

	// 6. Tier-3 fallback: clear OpenAPI credentials -> group without sessionWebhook falls back to dws chat message send.
	s.cfgMu.Lock()
	s.cfg.Channel.DingTalkAppKey = ""
	s.cfg.Channel.DingTalkAppSecret = ""
	s.cfgMu.Unlock()
	s.reconfigureDingTalk()

	prjStored, err := st.GetProject(ctx, prj.ID)
	if err != nil {
		t.Fatal(err)
	}
	sentID, err := s.sendToDingTalkConversation(ctx, prjStored, nil, "cid_bind_dws", "进度通知", "请查收处理进度", nil, false, false, channel.ConvGroup, "")
	if err != nil || sentID != "msg_dws_sent_1" {
		t.Fatalf("expected dws fallback send msg_dws_sent_1, got %q err=%v", sentID, err)
	}
	logged, err := os.ReadFile(sendLog)
	if err != nil || !strings.Contains(string(logged), "--conversation-id cid_bind_dws") {
		t.Fatalf("expected dws chat message send log for cid_bind_dws, got %q err=%v", string(logged), err)
	}
}

func TestDingTalkWiring_SignatureVerificationExpiryFallbackAndStreamMode(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	prj := &domain.Project{
		ID: "prj_stream", Key: "STR", Name: "Stream 测试项目", Status: "active",
		AgentConfig: domain.ProjectAgentConfig{
			DingTalkGroups: []domain.DingTalkGroupBinding{
				{ConversationID: "cid_stream_grp", Name: "Stream测试群", Enabled: true},
			},
		},
	}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("testpass")
	if err != nil {
		t.Fatal(err)
	}
	user := &domain.User{ID: "admin", Username: "admin", DisplayName: "Admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var openAPISent []map[string]string
	streamAckCh := make(chan map[string]any, 1)

	var gwSrv *httptest.Server
	gwSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.0/oauth2/accessToken":
			_ = json.NewEncoder(w).Encode(map[string]any{"accessToken": "tok_stream", "expireIn": 7200})
		case "/v1.0/robot/groupMessages/send":
			var p map[string]string
			_ = json.NewDecoder(r.Body).Decode(&p)
			mu.Lock()
			openAPISent = append(openAPISent, p)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"processQueryKey": "pq_stream_1"})
		case "/v1.0/gateway/connections/open":
			wsURL := "ws" + strings.TrimPrefix(gwSrv.URL, "http") + "/ws"
			_ = json.NewEncoder(w).Encode(map[string]string{"endpoint": wsURL, "ticket": "tkt_s1"})
		case "/ws":
			key := r.Header.Get("Sec-WebSocket-Key")
			h := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
			accept := base64.StdEncoding.EncodeToString(h[:])
			hj, ok := w.(http.Hijacker)
			if !ok {
				return
			}
			conn, brw, err := hj.Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + accept + "\r\n\r\n")
			_ = brw.Flush()

			cbPayload := `{"conversationId":"cid_stream_grp","conversationType":"2","msgId":"msg_ws_1","msgtype":"text","senderStaffId":"u_ws","senderNick":"流式用户","createAt":1700000000000,"isInAtList":true,"sessionWebhook":"https://expired.invalid/hook","sessionWebhookExpiredTime":1,"text":{"content":"Stream 通道报 500"}}`
			frameBytes, _ := json.Marshal(map[string]any{
				"type":    "CALLBACK",
				"headers": map[string]string{"messageId": "ws_msg_1", "topic": "/v1.0/im/bot/messages/get"},
				"data":    cbPayload,
			})
			var fh [10]byte
			fh[0] = 0x81
			n := len(frameBytes)
			idx := 2
			if n < 126 {
				fh[1] = byte(n)
			} else {
				fh[1] = 126
				binary.BigEndian.PutUint16(fh[2:4], uint16(n))
				idx = 4
			}
			_, _ = conn.Write(append(fh[:idx], frameBytes...))

			// Read masked client ACK frame.
			var rh [2]byte
			if _, err := io.ReadFull(brw.Reader, rh[:]); err == nil {
				ln := int(rh[1] & 0x7F)
				var mask [4]byte
				_, _ = io.ReadFull(brw.Reader, mask[:])
				buf := make([]byte, ln)
				_, _ = io.ReadFull(brw.Reader, buf)
				for i := range buf {
					buf[i] ^= mask[i%4]
				}
				var ackObj map[string]any
				_ = json.Unmarshal(buf, &ackObj)
				streamAckCh <- ackObj
			}
			<-ctx.Done()
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer gwSrv.Close()

	sysCfg := config.Default()
	sysCfg.Storage.DataDir = t.TempDir()
	configureMockDispatcherLLM(t, sysCfg)
	sysCfg.Channel.DingTalkBotMode = "http"
	sysCfg.Channel.DingTalkAppKey = "app_key_s"
	sysCfg.Channel.DingTalkAppSecret = "app_secret_s"
	sysCfg.Channel.DingTalkOpenAPIBase = gwSrv.URL

	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, user.Username, "testpass")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(sysCfg, st, authSvc, memory.NewManager(sysCfg.Storage.DataDir), builtin.NewService(sysCfg.Storage.DataDir), nil, slog.Default())
	router := s.Router()

	// 1. Invalid callback signature returns 401.
	badReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/dingtalk/"+prj.ID, strings.NewReader(`{}`))
	badReq.Header.Set("timestamp", fmt.Sprintf("%d", time.Now().UnixMilli()))
	badReq.Header.Set("sign", "bad-sign")
	badResp := httptest.NewRecorder()
	router.ServeHTTP(badResp, badReq)
	if badResp.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid callback signature, got %d", badResp.Code)
	}

	// 2. Valid signed callback with ALREADY-EXPIRED sessionWebhook falls back to OpenAPI send.
	tsHeader := fmt.Sprintf("%d", time.Now().UnixMilli())
	mac := hmac.New(sha256.New, []byte(sysCfg.Channel.DingTalkAppSecret))
	mac.Write([]byte(tsHeader + "\n" + sysCfg.Channel.DingTalkAppSecret))
	validSign := base64.StdEncoding.EncodeToString(mac.Sum(nil))

	expiredCB := `{"conversationId":"cid_stream_grp","conversationType":"2","msgId":"msg_http_1","msgtype":"text","senderStaffId":"u_h","senderNick":"王五","createAt":` + tsHeader + `,"isInAtList":true,"sessionWebhook":"http://127.0.0.1:1/never-called","sessionWebhookExpiredTime":1,"text":{"content":"HTTP 验签测试"}}`
	okReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/dingtalk/"+prj.ID, strings.NewReader(expiredCB))
	okReq.Header.Set("timestamp", tsHeader)
	okReq.Header.Set("sign", validSign)
	okResp := httptest.NewRecorder()
	router.ServeHTTP(okResp, okReq)
	if okResp.Code != http.StatusOK {
		t.Fatalf("expected 200 for signed callback, got %d %s", okResp.Code, okResp.Body)
	}
	s.WaitDingTalkCallbacks()
	mu.Lock()
	httpOutCount := len(openAPISent)
	mu.Unlock()
	if httpOutCount != 1 {
		t.Fatalf("expected expired sessionWebhook to fall back to OpenAPI send, got %d", httpOutCount)
	}

	// 3. Switch to Stream mode via System Config PUT and start Stream client.
	runCtx, cancelStream := context.WithCancel(ctx)
	defer cancelStream()
	s.StartDingTalkStream(runCtx)
	defer s.StopDingTalkStream()

	cfgUpdate := `{"channel":{"dingtalk_bot_mode":"stream","dingtalk_app_key":"app_key_s","dingtalk_poll_interval_sec":30}}`
	cfgReq := httptest.NewRequest(http.MethodPut, "/api/v1/system/config", strings.NewReader(cfgUpdate))
	cfgReq.Header.Set("Content-Type", "application/json")
	cfgReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	cfgResp := httptest.NewRecorder()
	router.ServeHTTP(cfgResp, cfgReq)
	if cfgResp.Code != http.StatusOK || !strings.Contains(cfgResp.Body.String(), `"has_dingtalk_app_secret":true`) {
		t.Fatalf("expected app secret preserved in system config, got %d %s", cfgResp.Code, cfgResp.Body)
	}

	select {
	case ack := <-streamAckCh:
		if hdr := ack["headers"].(map[string]any); hdr["messageId"] != "ws_msg_1" {
			t.Fatalf("unexpected stream ACK: %+v", ack)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for stream callback ACK")
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tks, _ := st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID})
		if len(tks) >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	tks, err := st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID})
	if err != nil || len(tks) != 2 {
		t.Fatalf("expected 2 tickets (1 HTTP + 1 Stream), got %d err=%v", len(tks), err)
	}

	// Verify /api/v1/system/dingtalk/status reflects stream mode.
	stReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/dingtalk/status", nil)
	stReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	stResp := httptest.NewRecorder()
	router.ServeHTTP(stResp, stReq)
	if stResp.Code != http.StatusOK || !strings.Contains(stResp.Body.String(), `"mode":"stream"`) {
		t.Fatalf("unexpected /system/dingtalk/status: %d %s", stResp.Code, stResp.Body)
	}
}

func TestDingTalkWiring_ProjectBotDirectAndGroupChannelIsolation(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	prjA := &domain.Project{ID: "prj_iso_a", Key: "ISOA", Name: "项目A", Status: "active"}
	prjB := &domain.Project{ID: "prj_iso_b", Key: "ISOB", Name: "项目B", Status: "active"}
	if err := st.CreateProject(ctx, prjA); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateProject(ctx, prjB); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("testpass")
	if err != nil {
		t.Fatal(err)
	}
	user := &domain.User{ID: "admin", Username: "admin", DisplayName: "Admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var groupOut []map[string]any
	var dmOut []map[string]any

	var gwSrv *httptest.Server
	gwSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.0/oauth2/accessToken":
			_ = json.NewEncoder(w).Encode(map[string]any{"accessToken": "tok_iso", "expireIn": 7200})
		case "/v1.0/robot/groupMessages/send":
			var p map[string]any
			_ = json.NewDecoder(r.Body).Decode(&p)
			mu.Lock()
			groupOut = append(groupOut, p)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"processQueryKey": fmt.Sprintf("pq_grp_%d", len(groupOut))})
		case "/v1.0/robot/oToMessages/batchSend":
			var p map[string]any
			_ = json.NewDecoder(r.Body).Decode(&p)
			mu.Lock()
			dmOut = append(dmOut, p)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"processQueryKey": fmt.Sprintf("pq_dm_%d", len(dmOut))})
		case "/v1.0/gateway/connections/open":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["clientId"] != "ak_prj_a" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			wsURL := "ws" + strings.TrimPrefix(gwSrv.URL, "http") + "/ws"
			_ = json.NewEncoder(w).Encode(map[string]string{"endpoint": wsURL, "ticket": "tkt_iso"})
		case "/ws":
			key := r.Header.Get("Sec-WebSocket-Key")
			h := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
			accept := base64.StdEncoding.EncodeToString(h[:])
			hj, ok := w.(http.Hijacker)
			if !ok {
				return
			}
			conn, brw, err := hj.Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + accept + "\r\n\r\n")
			_ = brw.Flush()

			writeFrame := func(msgID, cbPayload string) {
				frameBytes, _ := json.Marshal(map[string]any{
					"type":    "CALLBACK",
					"headers": map[string]string{"messageId": msgID, "topic": "/v1.0/im/bot/messages/get"},
					"data":    cbPayload,
				})
				var fh [10]byte
				fh[0] = 0x81
				n := len(frameBytes)
				idx := 2
				if n < 126 {
					fh[1] = byte(n)
				} else {
					fh[1] = 126
					binary.BigEndian.PutUint16(fh[2:4], uint16(n))
					idx = 4
				}
				_, _ = conn.Write(append(fh[:idx], frameBytes...))
				var rh [2]byte
				if _, err := io.ReadFull(brw.Reader, rh[:]); err == nil {
					ln := int(rh[1] & 0x7F)
					var mask [4]byte
					_, _ = io.ReadFull(brw.Reader, mask[:])
					buf := make([]byte, ln)
					_, _ = io.ReadFull(brw.Reader, buf)
				}
			}

			// Push 1 group message + 1 direct message over Project A's Stream bot.
			writeFrame("ws_grp_1", `{"conversationId":"cid_iso_grp","conversationType":"2","msgId":"m_iso_grp_1","msgtype":"text","senderStaffId":"u_grp","senderNick":"群成员甲","createAt":1700000000000,"isInAtList":true,"sessionWebhook":"http://127.0.0.1:1/expired","sessionWebhookExpiredTime":1,"text":{"content":"群聊订单异常"}}`)
			writeFrame("ws_dm_1", `{"conversationId":"cid_iso_dm","conversationType":"1","msgId":"m_iso_dm_1","msgtype":"text","senderStaffId":"u_dm","senderNick":"私聊用户乙","createAt":1700000001000,"sessionWebhook":"http://127.0.0.1:1/expired","sessionWebhookExpiredTime":1,"text":{"content":"单聊账户登录失败"}}`)
			<-ctx.Done()
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer gwSrv.Close()

	sysCfg := config.Default()
	sysCfg.Storage.DataDir = t.TempDir()
	configureMockDispatcherLLM(t, sysCfg)
	sysCfg.Channel.DingTalkOpenAPIBase = gwSrv.URL

	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, user.Username, "testpass")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(sysCfg, st, authSvc, memory.NewManager(sysCfg.Storage.DataDir), builtin.NewService(sysCfg.Storage.DataDir), nil, slog.Default())
	router := s.Router()

	runCtx, cancelStream := context.WithCancel(ctx)
	defer cancelStream()
	s.StartDingTalkStream(runCtx)
	defer s.StopDingTalkStream()

	// Bind Project-level Enterprise Internal App Bot on Project A (Stream mode, no group table needed!).
	botCfgPayload := `{
		"dingtalk_bot": {
			"enabled": true,
			"mode": "stream",
			"app_key": "ak_prj_a",
			"app_secret": "sec_prj_a",
			"robot_code": "rc_prj_a"
		}
	}`
	putReq := httptest.NewRequest(http.MethodPut, "/api/v1/projects/"+prjA.ID+"/agent-config", strings.NewReader(botCfgPayload))
	putReq.Header.Set("Content-Type", "application/json")
	putReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	putResp := httptest.NewRecorder()
	router.ServeHTTP(putResp, putReq)
	if putResp.Code != http.StatusOK {
		t.Fatalf("PUT agent-config failed: %d %s", putResp.Code, putResp.Body)
	}
	var updatedPrj domain.Project
	_ = json.Unmarshal(putResp.Body.Bytes(), &updatedPrj)
	if updatedPrj.AgentConfig.DingTalkBot == nil || !updatedPrj.AgentConfig.DingTalkBot.HasAppSecret || updatedPrj.AgentConfig.DingTalkBot.AppSecret != "" {
		t.Fatalf("expected redacted project dingtalk_bot, got %+v", updatedPrj.AgentConfig.DingTalkBot)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tks, _ := st.ListTickets(ctx, store.TicketFilter{ProjectID: prjA.ID})
		mu.Lock()
		gLen, dLen := len(groupOut), len(dmOut)
		mu.Unlock()
		if len(tks) == 2 && gLen == 1 && dLen == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	tksB, _ := st.ListTickets(ctx, store.TicketFilter{ProjectID: prjB.ID})
	if len(tksB) != 0 {
		t.Fatalf("expected 0 tickets in unrelated project B, got %d", len(tksB))
	}
	tksA, err := st.ListTickets(ctx, store.TicketFilter{ProjectID: prjA.ID})
	if err != nil || len(tksA) != 2 {
		t.Fatalf("expected 2 tickets in project A, got %d err=%v", len(tksA), err)
	}

	var grpTk, dmTk *domain.Ticket
	for _, tk := range tksA {
		switch tk.ConversationType {
		case "group":
			grpTk = tk
		case "direct":
			dmTk = tk
		}
	}
	if grpTk == nil || grpTk.SourceChannel != "dingtalk" || grpTk.ReporterID != "u_grp" || grpTk.ConversationID != "cid_iso_grp" {
		t.Fatalf("unexpected group ticket metadata: %+v", grpTk)
	}
	if dmTk == nil || dmTk.SourceChannel != "dingtalk" || dmTk.ReporterID != "u_dm" || dmTk.ConversationID != "cid_iso_dm" {
		t.Fatalf("unexpected direct ticket metadata: %+v", dmTk)
	}

	// Verify channel-isolated relay-reply for both Group and DM tickets.
	relayGrp := httptest.NewRequest(http.MethodPost, "/api/v1/tickets/"+grpTk.ID+"/relay-reply", strings.NewReader(`{"content":"群工单人工跟进中"}`))
	relayGrp.Header.Set("Content-Type", "application/json")
	relayGrp.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	rgResp := httptest.NewRecorder()
	router.ServeHTTP(rgResp, relayGrp)
	if rgResp.Code != http.StatusOK {
		t.Fatalf("group relay failed: %d %s", rgResp.Code, rgResp.Body)
	}

	relayDM := httptest.NewRequest(http.MethodPost, "/api/v1/tickets/"+dmTk.ID+"/relay-reply", strings.NewReader(`{"content":"单聊工单人工跟进中"}`))
	relayDM.Header.Set("Content-Type", "application/json")
	relayDM.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	rdResp := httptest.NewRecorder()
	router.ServeHTTP(rdResp, relayDM)
	if rdResp.Code != http.StatusOK {
		t.Fatalf("dm relay failed: %d %s", rdResp.Code, rdResp.Body)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(groupOut) != 2 || len(dmOut) != 2 {
		t.Fatalf("expected 2 group + 2 DM OpenAPI deliveries without cross-talk, got group=%d dm=%d", len(groupOut), len(dmOut))
	}
	if groupOut[1]["openConversationId"] != "cid_iso_grp" || strings.Contains(groupOut[1]["msgParam"].(string), "@u_grp") {
		t.Fatalf("unexpected group relay payload (OpenAPI fallback must not inject literal @userId): %+v", groupOut[1])
	}
	dmUsers, _ := dmOut[1]["userIds"].([]any)
	if len(dmUsers) != 1 || dmUsers[0] != "u_dm" || strings.Contains(dmOut[1]["msgParam"].(string), "@u_dm") {
		t.Fatalf("unexpected DM relay payload (must target u_dm without @): %+v", dmOut[1])
	}

	// Verify /api/v1/projects/{id}/dingtalk/status reflects project-scoped stream mode.
	pstReq := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+prjA.ID+"/dingtalk/status", nil)
	pstReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	pstResp := httptest.NewRecorder()
	router.ServeHTTP(pstResp, pstReq)
	if pstResp.Code != http.StatusOK || !strings.Contains(pstResp.Body.String(), `"project_scoped":true`) {
		t.Fatalf("unexpected project dingtalk status: %d %s", pstResp.Code, pstResp.Body)
	}
}

func TestDingTalkBot_UniqueAppKeyPerProject(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	pwHash, _ := auth.HashPassword("testpass")
	user := &domain.User{
		ID: domain.NewID("usr"), Username: "admin", DisplayName: "Admin",
		PasswordHash: pwHash, Role: domain.RoleSuperAdmin, Active: true,
	}
	_ = st.CreateUser(ctx, user)
	prjA := &domain.Project{ID: domain.NewID("prj"), Key: "PA", Name: "项目A", AgentConfig: domain.DefaultProjectAgentConfig(), Status: "active"}
	prjB := &domain.Project{ID: domain.NewID("prj"), Key: "PB", Name: "项目B", AgentConfig: domain.DefaultProjectAgentConfig(), Status: "active"}
	_ = st.CreateProject(ctx, prjA)
	_ = st.CreateProject(ctx, prjB)

	sysCfg := config.Default()
	sysCfg.Storage.DataDir = t.TempDir()
	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, user.Username, "testpass")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(sysCfg, st, authSvc, memory.NewManager(sysCfg.Storage.DataDir), builtin.NewService(sysCfg.Storage.DataDir), nil, slog.Default())
	router := s.Router()

	payload := `{"dingtalk_bot":{"enabled":true,"mode":"http","app_key":"ding_shared_key","app_secret":"sec_1"}}`
	reqA := httptest.NewRequest(http.MethodPut, "/api/v1/projects/"+prjA.ID+"/agent-config", strings.NewReader(payload))
	reqA.Header.Set("Content-Type", "application/json")
	reqA.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	respA := httptest.NewRecorder()
	router.ServeHTTP(respA, reqA)
	if respA.Code != http.StatusOK {
		t.Fatalf("expected project A bot bind to succeed, got %d %s", respA.Code, respA.Body)
	}

	reqB := httptest.NewRequest(http.MethodPut, "/api/v1/projects/"+prjB.ID+"/agent-config", strings.NewReader(payload))
	reqB.Header.Set("Content-Type", "application/json")
	reqB.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	respB := httptest.NewRecorder()
	router.ServeHTTP(respB, reqB)
	if respB.Code != http.StatusBadRequest {
		t.Fatalf("expected duplicate AppKey on project B to return 400, got %d %s", respB.Code, respB.Body)
	}
}

func TestDingTalkMultiSession_DirectIsolationAndGroupParticipantsReply(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{
		ID: domain.NewID("prj"), Key: "MS", Name: "MultiSession",
		AgentConfig: domain.DefaultProjectAgentConfig(), Status: "active",
	}
	prj.AgentConfig.Dispatcher.DebounceSeconds = 0
	_ = st.CreateProject(ctx, prj)

	var mu sync.Mutex
	var webhookPayloads []map[string]any
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		webhookPayloads = append(webhookPayloads, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer whSrv.Close()

	sysCfg := config.Default()
	sysCfg.Storage.DataDir = t.TempDir()
	configureMockDispatcherLLM(t, sysCfg)
	s := NewServer(sysCfg, st, auth.NewService(st), memory.NewManager(sysCfg.Storage.DataDir), builtin.NewService(sysCfg.Storage.DataDir), nil, slog.Default())

	// 1. Two different users send 1-on-1 direct messages to the same project bot -> must create 2 separate tickets.
	act1, dmTk1ID, err := s.ProcessDingTalkMessage(ctx, prj.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_dm_1", ConvType: channel.ConvDirect,
		PlatformMsgID: "m_dm_1", SenderID: "u_dm_1", SenderName: "甲",
		SentAt: time.Now().UTC(), Text: "登录报错 500", MentionsBot: true,
	}, whSrv.URL)
	if err != nil || act1 != "created" {
		t.Fatalf("dm1 failed: act=%s err=%v", act1, err)
	}
	act2, dmTk2ID, err := s.ProcessDingTalkMessage(ctx, prj.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_dm_2", ConvType: channel.ConvDirect,
		PlatformMsgID: "m_dm_2", SenderID: "u_dm_2", SenderName: "乙",
		SentAt: time.Now().UTC(), Text: "登录报错 500", MentionsBot: true,
	}, whSrv.URL)
	if err != nil || act2 != "created" || dmTk1ID == dmTk2ID {
		t.Fatalf("expected separate direct tickets for different users, got act2=%s id1=%s id2=%s err=%v", act2, dmTk1ID, dmTk2ID, err)
	}

	// 2. Group chat: User G1 opens a ticket, User G2 chimes in referencing the ticket number -> merged & both tracked.
	actG1, grpTkID, err := s.ProcessDingTalkMessage(ctx, prj.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_grp_1", ConvType: channel.ConvGroup,
		PlatformMsgID: "m_g_1", SenderID: "u_g1", SenderName: "张三",
		SentAt: time.Now().UTC(), Text: "订单导出失败", MentionsBot: true,
	}, whSrv.URL)
	if err != nil || actG1 != "created" {
		t.Fatalf("group create failed: act=%s err=%v", actG1, err)
	}
	grpTk, err := st.GetTicket(ctx, grpTkID)
	if err != nil {
		t.Fatal(err)
	}

	actG2, attachedID, err := s.ProcessDingTalkMessage(ctx, prj.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_grp_1", ConvType: channel.ConvGroup,
		PlatformMsgID: "m_g_2", SenderID: "u_g2", SenderName: "李四",
		SentAt: time.Now().UTC(), Text: grpTk.Number + " 我这边也有同样问题，附带报错截图", MentionsBot: true,
	}, whSrv.URL)
	if err != nil || actG2 != "appended" || attachedID != grpTkID {
		t.Fatalf("expected group follow-up from u_g2 to attach to %s, got act=%s id=%s err=%v", grpTkID, actG2, attachedID, err)
	}

	grpTk, err = st.GetTicket(ctx, grpTkID)
	if err != nil {
		t.Fatal(err)
	}
	gotIDs := grpTk.ParticipantIDs()
	if len(gotIDs) != 2 || gotIDs[0] != "u_g1" || gotIDs[1] != "u_g2" {
		t.Fatalf("expected group ticket participants [u_g1 u_g2], got %v", gotIDs)
	}

	// 3. Final conclusion reply to the group ticket must mention ALL related participants (u_g1 and u_g2).
	mu.Lock()
	beforeCount := len(webhookPayloads)
	mu.Unlock()
	flows, unsubscribe := s.live.Subscribe()
	defer unsubscribe()
	grpTk.Status = domain.TicketStatusAnswered
	grpTk.AIConclusion = &domain.Conclusion{UserAdvice: "请升级到最新版本后重试。"}
	s.dispatchTicketOutboundToDingTalk(ctx, prj, grpTk, domain.TicketStatusInvestigating)
	assertFlowDirections(t, flows, prj.ID, [][2]string{
		{grpTk.ID, "dispatcher"}, {"dispatcher", "dingtalk"},
	})

	mu.Lock()
	defer mu.Unlock()
	if len(webhookPayloads) <= beforeCount {
		t.Fatalf("expected outbound conclusion payload")
	}
	last := webhookPayloads[len(webhookPayloads)-1]
	raw, _ := json.Marshal(last)
	if !strings.Contains(string(raw), "u_g1") || !strings.Contains(string(raw), "u_g2") {
		t.Fatalf("expected conclusion reply to mention both u_g1 and u_g2, got %s", string(raw))
	}
}

func TestDingTalkContextTrigger_IgnoreChatterAndCorrelateMedia(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{
		ID: domain.NewID("prj"), Key: "CTX", Name: "ContextGroup",
		AgentConfig: domain.DefaultProjectAgentConfig(), Status: "active",
	}
	prj.AgentConfig.Dispatcher.DebounceSeconds = 0
	prj.AgentConfig.DingTalkGroups = []domain.DingTalkGroupBinding{
		{
			ConversationID: "cid_ctx_1",
			Name:           "智能上下文测试群",
			Enabled:        true,
			TriggerMode:    domain.DingTalkTriggerModeContext,
		},
	}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var outboundCount int
	var seenPrompts []string
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		outboundCount++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer whSrv.Close()

	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")

		var sysText, userText string
		hasToolResult := false
		for _, m := range req.Messages {
			s, _ := m.Content.(string)
			switch m.Role {
			case "system":
				sysText = s
			case "user":
				userText = s
			case "tool":
				hasToolResult = true
			}
		}
		mu.Lock()
		seenPrompts = append(seenPrompts, sysText+"\n---\n"+userText)
		mu.Unlock()

		if hasToolResult {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []any{map[string]any{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []any{map[string]any{
							"id": "c_reply", "type": "function",
							"function": map[string]string{
								"name":      "reply",
								"arguments": `{"text":"已受理您的截图与问题反馈，正在排查。"}`,
							},
						}},
					},
				}},
			})
			return
		}

		// Follow-up text after a standalone image: LLM sees [图片] in lookback window and creates ticket with both participants.
		if strings.Contains(userText, "点提交一直转圈") && strings.Contains(sysText, "[图片]") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []any{map[string]any{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []any{map[string]any{
							"id": "c_create", "type": "function",
							"function": map[string]string{
								"name":      "create_ticket",
								"arguments": `{"title":"订单提交一直转圈","summary":"张三先发了截图，李四补充点提交一直转圈","participant_ids":["u_a","u_b"]}`,
							},
						}},
					},
				}},
			})
			return
		}

		// Casual chatter or standalone image without explanation: ignore silently.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []any{map[string]any{
						"id": "c_ignore", "type": "function",
						"function": map[string]string{
							"name":      "ignore_message",
							"arguments": `{"reason":"闲聊或仅发图片等待后续说明"}`,
						},
					}},
				},
			}},
		})
	}))
	defer modelSrv.Close()

	sysCfg := config.Default()
	sysCfg.Storage.DataDir = t.TempDir()
	sysCfg.LLM.DefaultModelProfile = "test"
	sysCfg.LLM.RoleDefaultProfiles["dispatcher"] = "test"
	sysCfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	sysCfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: modelSrv.URL, APIKey: "secret-key"}
	s := NewServer(sysCfg, st, auth.NewService(st), memory.NewManager(sysCfg.Storage.DataDir), builtin.NewService(sysCfg.Storage.DataDir), nil, slog.Default())

	// 1. Casual chatter without @ -> ignored silently, 0 tickets, 0 outbound.
	act1, _, err := s.ProcessDingTalkMessage(ctx, prj.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_ctx_1", ConvType: channel.ConvGroup,
		PlatformMsgID: "m_ctx_1", SenderID: "u_a", SenderName: "张三",
		SentAt: time.Now().UTC(), Kind: "text", Text: "中午一起吃饭吗", MentionsBot: false,
	}, whSrv.URL)
	if err != nil || act1 != "ignored" {
		t.Fatalf("expected chatter to be ignored, got act=%q err=%v", act1, err)
	}

	// 2. Standalone image without @ or text -> ignored silently while kept in lookback window.
	act2, _, err := s.ProcessDingTalkMessage(ctx, prj.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_ctx_1", ConvType: channel.ConvGroup,
		PlatformMsgID: "m_ctx_2", SenderID: "u_a", SenderName: "张三",
		SentAt: time.Now().UTC(), Kind: "picture", Text: "", MentionsBot: false,
	}, whSrv.URL)
	if err != nil || act2 != "ignored" {
		t.Fatalf("expected standalone image to be ignored while waiting for context, got act=%q err=%v", act2, err)
	}

	mu.Lock()
	if outboundCount != 0 {
		t.Fatalf("expected 0 outbound replies after chatter & standalone image, got %d", outboundCount)
	}
	mu.Unlock()

	// 3. Another user follows up with text describing the issue without @ -> creates ticket with both participants.
	act3, tkID, err := s.ProcessDingTalkMessage(ctx, prj.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_ctx_1", ConvType: channel.ConvGroup,
		PlatformMsgID: "m_ctx_3", SenderID: "u_b", SenderName: "李四",
		SentAt: time.Now().UTC(), Kind: "text", Text: "刚这张图里点提交一直转圈", MentionsBot: false,
	}, whSrv.URL)
	if err != nil || act3 != "created" || tkID == "" {
		t.Fatalf("expected context-inferred ticket creation, got act=%q tkID=%q err=%v", act3, tkID, err)
	}

	tk, err := st.GetTicket(ctx, tkID)
	if err != nil {
		t.Fatal(err)
	}
	gotIDs := tk.ParticipantIDs()
	if len(gotIDs) != 2 {
		t.Fatalf("expected both u_a and u_b as participants, got %v", gotIDs)
	}
	mu.Lock()
	if outboundCount != 1 {
		t.Fatalf("expected 1 outbound reply after ticket creation, got %d", outboundCount)
	}
	mu.Unlock()
}

func TestDingTalkContextTrigger_SafeWithoutLLM(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{
		ID: domain.NewID("prj"), Key: "NOLLM", Name: "ContextNoLLM",
		AgentConfig: domain.DefaultProjectAgentConfig(), Status: "active",
	}
	prj.AgentConfig.Dispatcher.DebounceSeconds = 0
	prj.AgentConfig.DingTalkGroups = []domain.DingTalkGroupBinding{
		{
			ConversationID: "cid_ctx_nollm",
			Name:           "未配模型群",
			Enabled:        true,
			TriggerMode:    domain.DingTalkTriggerModeContext,
		},
	}
	_ = st.CreateProject(ctx, prj)

	sysCfg := config.Default()
	sysCfg.Storage.DataDir = t.TempDir()
	s := NewServer(sysCfg, st, auth.NewService(st), memory.NewManager(sysCfg.Storage.DataDir), builtin.NewService(sysCfg.Storage.DataDir), nil, slog.Default())

	act, tkID, err := s.ProcessDingTalkMessage(ctx, prj.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_ctx_nollm", ConvType: channel.ConvGroup,
		PlatformMsgID: "m_nollm_1", SenderID: "u_1", SenderName: "张三",
		SentAt: time.Now().UTC(), Kind: "text", Text: "随便聊聊", MentionsBot: false,
	}, "")
	if err != nil || act != "stored" || tkID != "" {
		t.Fatalf("expected unmentioned context message without LLM to be stored safely, got act=%q tkID=%q err=%v", act, tkID, err)
	}
	tks, err := st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID})
	if err != nil || len(tks) != 0 {
		t.Fatalf("expected 0 fallback tickets without LLM, got %d err=%v", len(tks), err)
	}

	// Explicit @ mention without LLM must also skip silently instead of creating a fallback ticket.
	actMention, tkID2, err := s.ProcessDingTalkMessage(ctx, prj.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_ctx_nollm", ConvType: channel.ConvGroup,
		PlatformMsgID: "m_nollm_2", SenderID: "u_1", SenderName: "张三",
		SentAt: time.Now().UTC(), Kind: "text", Text: "你好，这是一条测试消息", MentionsBot: true,
	}, "")
	if err != nil || actMention != "model_unconfigured" || tkID2 != "" {
		t.Fatalf("expected explicit mention without LLM to return model_unconfigured, got act=%q tkID=%q err=%v", actMention, tkID2, err)
	}
	tks, err = st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID})
	if err != nil || len(tks) != 0 {
		t.Fatalf("expected 0 tickets when model is unconfigured, got %d err=%v", len(tks), err)
	}
}

// configureMockDispatcherLLM wires a deterministic mock OpenAI server for dispatcher tests:
// if the user message mentions an open ticket number on the board it calls append_to_ticket,
// otherwise it calls create_ticket using the inbound text as title, followed by reply.
func configureMockDispatcherLLM(t *testing.T, sysCfg *config.Config) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")

		var sysText, userText, lastToolOut string
		hasTool := false
		for _, m := range req.Messages {
			s, _ := m.Content.(string)
			switch m.Role {
			case "system":
				sysText = s
			case "user":
				userText = s
			case "tool":
				hasTool = true
				lastToolOut = s
			}
		}
		if hasTool {
			var res struct {
				TicketID     string `json:"ticket_id"`
				TicketNumber string `json:"ticket_number"`
			}
			_ = json.Unmarshal([]byte(lastToolOut), &res)
			replyArgs, _ := json.Marshal(map[string]any{
				"ticket_id": res.TicketID,
				"text":      "已受理您的反馈，正在为您排查处理。",
			})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []any{map[string]any{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []any{map[string]any{
							"id": "mock_reply", "type": "function",
							"function": map[string]string{"name": "reply", "arguments": string(replyArgs)},
						}},
					},
				}},
			})
			return
		}

		// Extract the inbound message body after the "收到...消息（...）：\n" line in userText.
		title := strings.TrimSpace(userText)
		if marker := strings.Index(title, "消息（"); marker >= 0 {
			title = title[marker:]
		}
		if idx := strings.Index(title, "\n"); idx >= 0 {
			title = strings.TrimSpace(title[idx+1:])
		}
		if title == "" {
			title = "钉钉反馈"
		}

		// Check if the inbound message references any open ticket number listed on the workbench board ("- NUM (ID:tkt_...)").
		boardText := sysText + "\n" + userText
		for _, line := range strings.Split(boardText, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "- ") || !strings.Contains(line, "(ID:") {
				continue
			}
			rest := strings.TrimPrefix(line, "- ")
			sp := strings.Index(rest, " (ID:")
			if sp <= 0 {
				continue
			}
			num := strings.TrimSpace(rest[:sp])
			idPart := rest[sp+len(" (ID:"):]
			end := strings.Index(idPart, ")")
			if end <= 0 {
				continue
			}
			tkID := idPart[:end]
			if num != "" && strings.Contains(title, num) {
				appendArgs, _ := json.Marshal(map[string]any{"ticket_id": tkID, "text": title})
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []any{map[string]any{
						"finish_reason": "tool_calls",
						"message": map[string]any{
							"role": "assistant",
							"tool_calls": []any{map[string]any{
								"id": "mock_append", "type": "function",
								"function": map[string]string{"name": "append_to_ticket", "arguments": string(appendArgs)},
							}},
						},
					}},
				})
				return
			}
		}

		createArgs, _ := json.Marshal(map[string]any{"title": title, "summary": title})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []any{map[string]any{
						"id": "mock_create", "type": "function",
						"function": map[string]string{"name": "create_ticket", "arguments": string(createArgs)},
					}},
				},
			}},
		})
	}))
	t.Cleanup(srv.Close)

	sysCfg.LLM.DefaultModelProfile = "test"
	sysCfg.LLM.RoleDefaultProfiles["dispatcher"] = "test"
	sysCfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	sysCfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: srv.URL, APIKey: "secret-key"}
}

func TestDingTalkWiring_ExplicitGreetingAndProgressInquiryReply(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{
		ID: domain.NewID("prj"), Key: "OPT", Name: "OptTest",
		AgentConfig: domain.DefaultProjectAgentConfig(), Status: "active",
	}
	prj.AgentConfig.Dispatcher.DebounceSeconds = 0
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	existingTk := &domain.Ticket{
		ID:               "tkt_opt_1",
		ProjectID:        prj.ID,
		Number:           "OPT-1",
		Title:            "报表导出空白",
		Status:           domain.TicketStatusInvestigating,
		HandlingMode:     domain.HandlingModeAI,
		Priority:         "P2",
		ReporterID:       "u_grp_1",
		ReporterName:     "张三",
		Participants:     []domain.TicketParticipant{{ID: "u_grp_1", Name: "张三"}},
		ConversationID:   "cid_opt_grp",
		SourceChannel:    "dingtalk",
		ConversationType: string(channel.ConvGroup),
		LastActivityAt:   now,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := st.CreateTicket(ctx, existingTk); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var outboundTexts []string
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if textObj, ok := body["text"].(map[string]any); ok {
			if c, _ := textObj["content"].(string); c != "" {
				mu.Lock()
				outboundTexts = append(outboundTexts, c)
				mu.Unlock()
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer whSrv.Close()

	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")

		var userText, toolText string
		hasTool := false
		for _, m := range req.Messages {
			s, _ := m.Content.(string)
			switch m.Role {
			case "user":
				userText = s
			case "tool":
				hasTool = true
				toolText = s
			}
		}
		if hasTool {
			var qOut struct {
				TicketID        string `json:"ticket_id"`
				TicketNumber    string `json:"ticket_number"`
				ProgressSummary string `json:"progress_summary"`
			}
			_ = json.Unmarshal([]byte(toolText), &qOut)
			args, _ := json.Marshal(map[string]any{
				"ticket_id": qOut.TicketID,
				"text":      qOut.TicketNumber + " 当前进展：" + qOut.ProgressSummary,
			})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []any{map[string]any{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []any{map[string]any{
							"id": "r_prog", "type": "function",
							"function": map[string]string{"name": "reply", "arguments": string(args)},
						}},
					},
				}},
			})
			return
		}

		if strings.Contains(userText, "进展") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []any{map[string]any{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []any{map[string]any{
							"id": "q_prog", "type": "function",
							"function": map[string]string{"name": "query_ticket", "arguments": `{"ticket_id":"tkt_opt_1"}`},
						}},
					},
				}},
			})
			return
		}

		args, _ := json.Marshal(map[string]any{
			"text": "您好，我是 Mendora 技术支持调度助手，主要负责受理系统技术支持问题、建单排查及同步进度，如需处理问题请直接描述现象。",
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []any{map[string]any{
						"id": "r_duty", "type": "function",
						"function": map[string]string{"name": "reply", "arguments": string(args)},
					}},
				},
			}},
		})
	}))
	defer modelSrv.Close()

	sysCfg := config.Default()
	sysCfg.Storage.DataDir = t.TempDir()
	sysCfg.LLM.DefaultModelProfile = "test"
	sysCfg.LLM.RoleDefaultProfiles["dispatcher"] = "test"
	sysCfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	sysCfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: modelSrv.URL, APIKey: "secret-key"}
	s := NewServer(sysCfg, st, auth.NewService(st), memory.NewManager(sysCfg.Storage.DataDir), builtin.NewService(sysCfg.Storage.DataDir), nil, slog.Default())

	// 1. Direct chat greeting -> replies with own duty, 0 new tickets.
	actDM, _, err := s.ProcessDingTalkMessage(ctx, prj.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_opt_dm", ConvType: channel.ConvDirect,
		PlatformMsgID: "m_opt_dm", SenderID: "u_dm_1", SenderName: "王五",
		SentAt: time.Now().UTC(), Kind: "text", Text: "早上好，吃早饭了吗", MentionsBot: false,
	}, whSrv.URL)
	if err != nil || actDM != "replied" {
		t.Fatalf("expected direct greeting to reply, got act=%q err=%v", actDM, err)
	}

	// 2. Group @BOT chitchat -> replies with own duty, 0 new tickets.
	actGrp, _, err := s.ProcessDingTalkMessage(ctx, prj.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_opt_grp", ConvType: channel.ConvGroup,
		PlatformMsgID: "m_opt_g1", SenderID: "u_grp_2", SenderName: "赵六",
		SentAt: time.Now().UTC(), Kind: "text", Text: "哈哈周末去哪玩", MentionsBot: true,
	}, whSrv.URL)
	if err != nil || actGrp != "replied" {
		t.Fatalf("expected group @BOT chitchat to reply, got act=%q err=%v", actGrp, err)
	}

	// 3. Group @BOT asking progress on in-progress ticket without new clues -> replies progress without creating or mutating ticket.
	actProg, tkID, err := s.ProcessDingTalkMessage(ctx, prj.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_opt_grp", ConvType: channel.ConvGroup,
		PlatformMsgID: "m_opt_g2", SenderID: "u_grp_2", SenderName: "赵六",
		SentAt: time.Now().UTC(), Kind: "text", Text: "报表这个问题现在什么进展了", MentionsBot: true,
	}, whSrv.URL)
	if err != nil || actProg != "replied" || tkID != existingTk.ID {
		t.Fatalf("expected progress inquiry to reply for %s, got act=%q tkID=%q err=%v", existingTk.ID, actProg, tkID, err)
	}

	tks, err := st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID})
	if err != nil || len(tks) != 1 {
		t.Fatalf("expected no extra tickets created, got %d err=%v", len(tks), err)
	}
	if tks[0].Revision != existingTk.Revision {
		t.Fatalf("expected existing ticket revision unchanged (%d), got %d", existingTk.Revision, tks[0].Revision)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(outboundTexts) != 3 {
		t.Fatalf("expected 3 outbound replies, got %d: %v", len(outboundTexts), outboundTexts)
	}
	if !strings.Contains(outboundTexts[2], "OPT-1") || !strings.Contains(outboundTexts[2], "@u_grp_1") || !strings.Contains(outboundTexts[2], "@u_grp_2") {
		t.Fatalf("expected progress reply to include ticket number and @ both participant & asker, got %q", outboundTexts[2])
	}
}

func TestDingTalkWiring_PushDirectNotBlockedByDwsAccountAndRobotPullIgnored(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{
		ID: domain.NewID("prj"), Key: "SELF", Name: "SelfFilter",
		AgentConfig: domain.DefaultProjectAgentConfig(), Status: "active",
	}
	prj.AgentConfig.Dispatcher.DebounceSeconds = 0
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var outboundCount int
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		outboundCount++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer whSrv.Close()

	sysCfg := config.Default()
	sysCfg.Storage.DataDir = t.TempDir()
	configureMockDispatcherLLM(t, sysCfg)
	s := NewServer(sysCfg, st, auth.NewService(st), memory.NewManager(sysCfg.Storage.DataDir), builtin.NewService(sysCfg.Storage.DataDir), nil, slog.Default())

	// Simulate dws CLI logged in with the admin user's personal staffId ("u_admin_1").
	s.dingtalk.setDwsUserID("u_admin_1")

	// 1. Direct message pushed from Stream by u_admin_1 must NOT be treated as ignored_self.
	actDM, tkID, err := s.ProcessDingTalkMessage(ctx, prj.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_dm_self", ConvType: channel.ConvDirect,
		PlatformMsgID: "m_dm_self_1", SenderID: "u_admin_1", SenderName: "张云飞",
		SentAt: time.Now().UTC(), Kind: "text", Text: "单聊屏幕黑屏了", MentionsBot: true, Source: channel.SourcePush,
	}, whSrv.URL)
	if err != nil || actDM != "created" || tkID == "" {
		t.Fatalf("expected direct push from same staffId as dws user to create ticket, got act=%q tkID=%q err=%v", actDM, tkID, err)
	}

	// 2. Pulled robot message (sendType=robot -> IsBot=true) must be ignored as ignored_self to prevent echo loops.
	actRobot, _, err := s.ProcessDingTalkMessage(ctx, prj.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_grp_self", ConvType: channel.ConvGroup,
		PlatformMsgID: "m_bot_echo_1", SenderID: "DTwRobot1", SenderName: "听鉴答疑助手",
		SentAt: time.Now().UTC(), Kind: "text", Text: "您好，我是答疑助手\n\n@张云飞", MentionsBot: true, IsBot: true, Source: channel.SourcePull,
	}, whSrv.URL)
	if err != nil || actRobot != "ignored_self" {
		t.Fatalf("expected pulled robot message to be ignored_self, got act=%q err=%v", actRobot, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if outboundCount != 1 {
		t.Fatalf("expected 1 outbound reply (for direct push only), got %d", outboundCount)
	}

	// 3. Regardless of whether an enterprise bot is configured, @<dws_user_name> in a pulled group message
	// must NEVER be treated as MentionsBot=true.
	prjNoBot := &domain.Project{
		ID: domain.NewID("prj"), Key: "NOBOT", Name: "NoBot",
		AgentConfig: domain.DefaultProjectAgentConfig(), Status: "active",
	}
	prjNoBot.AgentConfig.DingTalkGroups = []domain.DingTalkGroupBinding{
		{ConversationID: "cid_nobot_1", Name: "群", Enabled: true, TriggerMode: domain.DingTalkTriggerModeMention},
	}
	if err := st.CreateProject(ctx, prjNoBot); err != nil {
		t.Fatal(err)
	}
	actHumanMention, _, err := s.ProcessDingTalkMessage(ctx, prjNoBot.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_nobot_1", ConvType: channel.ConvGroup,
		PlatformMsgID: "m_human_at_1", SenderID: "u_colleague", SenderName: "同事",
		SentAt: time.Now().UTC(), Kind: "text", Text: "@张云飞 午饭吃啥", MentionsBot: false, Source: channel.SourcePull,
	}, "")
	if err != nil || actHumanMention != "stored" {
		t.Fatalf("expected @dws_user_name never to trigger as bot mention, got act=%q err=%v", actHumanMention, err)
	}
}

func TestDingTalkWiring_CreateTicketImmediateReplyAndSilentRePullMerge(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{
		ID: domain.NewID("prj"), Key: "TJ", Name: "听鉴",
		AgentConfig: domain.DefaultProjectAgentConfig(), Status: "active",
	}
	prj.AgentConfig.Dispatcher.DebounceSeconds = 0
	prj.AgentConfig.DingTalkGroups = []domain.DingTalkGroupBinding{
		{ConversationID: "cid_repull_1", Name: "听鉴反馈群", Enabled: true, TriggerMode: domain.DingTalkTriggerModeContext},
	}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var outboundTexts []string
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if textObj, ok := body["text"].(map[string]any); ok {
			if c, _ := textObj["content"].(string); c != "" {
				mu.Lock()
				outboundTexts = append(outboundTexts, c)
				mu.Unlock()
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer whSrv.Close()

	now := time.Now().UTC()
	tmp := t.TempDir()
	fakeDws := filepath.Join(tmp, "dws")
	nowRFC := now.Format(time.RFC3339)
	script := `#!/bin/sh
case "$*" in
  "auth status --format json")
    echo '{"authenticated":true,"user_id":"bot_staff_repull","user_name":"听鉴答疑助手"}'
    ;;
  "chat message list --conversation-id cid_repull_1"*)
    echo '{"messages":[{"messageId":"m_file_extra","msgType":"file","text":"Desktop.zip","senderStaffId":"u_zyf","senderNick":"张云飞","createTime":"` + nowRFC + `"},{"messageId":"m_at_main","msgType":"text","text":"听鉴的麦克风经常连接不上，排查一下","senderStaffId":"u_zyf","senderNick":"张云飞","createTime":"` + nowRFC + `","isInAtList":true}]}'
    ;;
  *)
    echo "unexpected args: $@" >&2
    exit 1
    ;;
esac
`
	if err := os.WriteFile(fakeDws, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	llmCalls := 0
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls++
		w.Header().Set("Content-Type", "application/json")
		args, _ := json.Marshal(map[string]any{
			"title":   "听鉴麦克风经常连接不上",
			"summary": "用户反馈听鉴的麦克风经常连接不上",
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []any{map[string]any{
						"id": "c_repull", "type": "function",
						"function": map[string]string{"name": "create_ticket", "arguments": string(args)},
					}},
				},
			}},
		})
	}))
	defer modelSrv.Close()

	sysCfg := config.Default()
	sysCfg.Storage.DataDir = tmp
	sysCfg.Channel.DwsConfigDir = filepath.Join(tmp, "dws_cfg")
	sysCfg.LLM.DefaultModelProfile = "test"
	sysCfg.LLM.RoleDefaultProfiles["dispatcher"] = "test"
	sysCfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	sysCfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: modelSrv.URL, APIKey: "secret-key"}
	s := NewServer(sysCfg, st, auth.NewService(st), memory.NewManager(tmp), builtin.NewService(tmp), nil, slog.Default())
	s.dingtalk.dwsBinary = fakeDws
	if s.dingtalk.dwsClient != nil {
		s.dingtalk.dwsClient.Binary = fakeDws
	}

	act, tkID, err := s.ProcessDingTalkMessage(ctx, prj.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_repull_1", ConvType: channel.ConvGroup,
		PlatformMsgID: "m_at_main", SenderID: "u_zyf", SenderName: "张云飞",
		SentAt: now, Kind: "text", Text: "听鉴的麦克风经常连接不上，排查一下", MentionsBot: true, Source: channel.SourcePush,
	}, whSrv.URL)
	if err != nil || act != "created" || tkID == "" {
		t.Fatalf("expected created ticket, got act=%q tkID=%q err=%v", act, tkID, err)
	}

	if llmCalls != 1 {
		t.Fatalf("expected 1 LLM call (immediate reply + silent re-pull attach), got %d", llmCalls)
	}
	mu.Lock()
	outCount := len(outboundTexts)
	var firstReply string
	if outCount > 0 {
		firstReply = outboundTexts[0]
	}
	mu.Unlock()
	if outCount != 1 {
		t.Fatalf("expected exactly 1 outbound reply (no second silent-merge reply), got %d: %v", outCount, outboundTexts)
	}
	if !strings.Contains(firstReply, "TJ-1") {
		t.Fatalf("expected immediate reply to mention ticket TJ-1, got %q", firstReply)
	}

	events, err := st.ListTicketEvents(ctx, tkID)
	if err != nil {
		t.Fatal(err)
	}
	foundFile := false
	for _, ev := range events {
		if ev.Type == "im_message" && strings.Contains(string(ev.Payload), "m_file_extra") {
			foundFile = true
			break
		}
	}
	if !foundFile {
		t.Fatalf("expected unmentioned Desktop.zip from re-pull loop to be silently merged into ticket events, got %+v", events)
	}
}

func TestClaimDispatcher_QAFeedbackBypassesDebounce(t *testing.T) {
	srv := &Server{}
	sess := &dingtalkSession{}
	cfg := domain.DispatcherConfig{DebounceSeconds: 8, DebounceMaxSeconds: 45}
	msg := channel.InboundMessage{Text: "还是不行"}
	if !srv.claimDispatcherRun(sess, "project", msg, "dingtalk.qa_feedback", cfg) {
		t.Fatal("confirmed QA feedback should run without debounce")
	}
	if sess.burst.timer != nil {
		t.Fatal("confirmed QA feedback should not arm a debounce timer")
	}
}

func assertFlowDirections(t *testing.T, events <-chan store.Change, projectID string, want [][2]string) {
	t.Helper()
	var got [][2]string
	for len(events) > 0 {
		event := <-events
		if event.Kind != "flow" {
			continue
		}
		if event.ProjectID != projectID {
			t.Fatalf("flow project = %q, want %q", event.ProjectID, projectID)
		}
		got = append(got, [2]string{event.From, event.To})
	}
	if !slices.Equal(got, want) {
		t.Fatalf("flow directions = %v, want %v", got, want)
	}
}
