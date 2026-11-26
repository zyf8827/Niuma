package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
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

	// 1. First @ callback creates ticket via Dispatcher and sends ack text back to sessionWebhook.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/dingtalk/"+prj.ID, bytes.NewReader(rawCB))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("webhook returned %d: %s", w.Code, w.Body)
	}
	var cbResp struct {
		Accepted bool   `json:"accepted"`
		Action   string `json:"action"`
		TicketID string `json:"ticket_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &cbResp); err != nil {
		t.Fatal(err)
	}
	if !cbResp.Accepted || cbResp.Action != "created" || cbResp.TicketID == "" || cbResp.TicketID != createdTicketID {
		t.Fatalf("unexpected callback response: %+v", cbResp)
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
	if err != nil || actionFollow != "attached_silent" || attachedID != cbResp.TicketID {
		t.Fatalf("expected silent attach, got action=%q id=%q err=%v", actionFollow, attachedID, err)
	}

	// 4. Ticket agent runs and sends conclusion ActionCard back to DingTalk sessionWebhook.
	if err := s.ProcessTicketAgentEvent(context.Background()); err != nil {
		t.Fatal(err)
	}

	// 5. Takeover to human mode -> AI outbound is silenced, but manual relay succeeds.
	takeoverReq := httptest.NewRequest(http.MethodPost, "/api/v1/tickets/"+cbResp.TicketID+"/actions", strings.NewReader(`{"action":"takeover"}`))
	takeoverReq.Header.Set("Content-Type", "application/json")
	takeoverReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	takeoverResp := httptest.NewRecorder()
	router.ServeHTTP(takeoverResp, takeoverReq)
	if takeoverResp.Code != http.StatusOK {
		t.Fatalf("takeover failed: %d %s", takeoverResp.Code, takeoverResp.Body)
	}

	tkHuman, err := st.GetTicket(ctx, cbResp.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.dingtalk.botSender.SendMarkdown(ctx, dtSessionSrv.URL, tkHuman, "AI回复", "测试", nil, false); err == nil {
		t.Fatal("expected AI outbound to be blocked in human mode")
	}

	relayReq := httptest.NewRequest(http.MethodPost, "/api/v1/tickets/"+cbResp.TicketID+"/relay-reply", strings.NewReader(`{"content":"工程师已介入，请稍候 5 分钟重试。"}`))
	relayReq.Header.Set("Content-Type", "application/json")
	relayReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	relayResp := httptest.NewRecorder()
	router.ServeHTTP(relayResp, relayReq)
	if relayResp.Code != http.StatusOK {
		t.Fatalf("relay-reply failed: %d %s", relayResp.Code, relayResp.Body)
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
}
