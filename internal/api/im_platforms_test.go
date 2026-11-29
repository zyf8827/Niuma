package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"niuma/internal/auth"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/harness/memory"
	"niuma/internal/store"
	"niuma/internal/ticket"
)

type imTestTransport func(*http.Request) (*http.Response, error)

func (fn imTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestFeishuIM_CallbackToTicketAndPublicSource(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	p := &domain.Project{ID: "p-feishu-test", Key: "FEISHU", Name: "联调", Status: "active"}
	if err := st.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	for _, u := range []*domain.User{
		{ID: "admin", Username: "admin", Role: domain.RoleSuperAdmin, AuthSource: domain.AuthLocal, Active: true},
		{ID: "viewer", Username: "viewer", Role: domain.RoleEngineer, AuthSource: domain.AuthLocal, Active: true},
	} {
		if err := st.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
		if err := st.CreateSession(ctx, u.ID, u.ID, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	s := NewServer(cfg, st, auth.NewService(st), memory.NewManager(cfg.Storage.DataDir), nil, nil, slog.Default())
	handler := s.Router()
	request := func(method, path, body, login string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if login != "" {
			r.AddCookie(&http.Cookie{Name: auth.CookieName, Value: login})
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, r)
		return res
	}

	created := request(http.MethodPost, "/api/v1/projects/"+p.ID+"/im/accounts",
		`{"platform":"feishu","name":"现场支持","app_key":"cli_test","app_secret":"secret-test","callback_token":"verify-test","robot_code":"bot_id","enabled":true}`, "admin")
	var account imAccountView
	if created.Code != http.StatusCreated || json.Unmarshal(created.Body.Bytes(), &account) != nil || account.Platform != domain.IMFeishu ||
		!account.HasCallbackToken || strings.Contains(created.Body.String(), "secret-test") || strings.Contains(created.Body.String(), "verify-test") {
		t.Fatalf("create account code=%d body=%s", created.Code, created.Body)
	}
	messages := 0
	s.imHTTP.HTTP = &http.Client{Transport: imTestTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			return mockIMResponse(r, `{"code":0,"tenant_access_token":"token","expire":7200}`), nil
		case "/open-apis/im/v1/messages":
			messages++
			var body struct {
				ReceiveID string `json:"receive_id"`
				Content   string `json:"content"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if r.URL.Query().Get("receive_id_type") != "chat_id" || body.ReceiveID != "oc_test" || r.Header.Get("Authorization") != "Bearer token" ||
				!strings.Contains(body.Content, "查看工单") {
				t.Errorf("outbound type=%s body=%+v", r.URL.Query().Get("receive_id_type"), body)
			}
			return mockIMResponse(r, fmt.Sprintf(`{"code":0,"data":{"message_id":"om_out_%d"}}`, messages)), nil
		default:
			return nil, fmt.Errorf("unexpected test path: %s", r.URL.Path)
		}
	})}
	callback := "/api/v1/webhooks/feishu/accounts/" + account.ID
	challenge := request(http.MethodPost, callback, `{"type":"url_verification","token":"verify-test","challenge":"echo"}`, "")
	if challenge.Code != http.StatusOK || !strings.Contains(challenge.Body.String(), "echo") {
		t.Fatalf("challenge code=%d body=%s", challenge.Code, challenge.Body)
	}
	body := `{"header":{"token":"verify-test","app_id":"cli_test","event_type":"im.message.receive_v1"},"event":{"sender":{"sender_type":"user","sender_id":{"open_id":"ou_secret_user"}},"message":{"message_id":"om_msg","chat_id":"oc_test","chat_type":"group","message_type":"text","content":"{\"text\":\"@_user_1 无法登录\"}","mentions":[{"id":{"open_id":"bot_id"},"key":"@_user_1"}]}}}`
	if res := request(http.MethodPost, callback, strings.ReplaceAll(body, "verify-test", "wrong"), ""); res.Code != http.StatusUnauthorized {
		t.Fatalf("invalid callback code=%d", res.Code)
	}
	if res := request(http.MethodPost, "/api/v1/webhooks/dingtalk/"+p.ID, body, ""); res.Code != http.StatusNotFound {
		t.Fatalf("legacy project webhook still reachable: %d", res.Code)
	}
	if res := request(http.MethodPost, callback, body, ""); res.Code != http.StatusOK {
		t.Fatalf("valid callback: %d", res.Code)
	}
	if err := s.ProcessIMInbound(ctx); err != nil {
		t.Fatal(err)
	}
	debugPath := "/api/v1/projects/" + p.ID + "/im/accounts/" + account.ID + "/debug"
	if res := request(http.MethodGet, debugPath, "", "admin"); !bytes.Contains(res.Body.Bytes(), []byte(`"dispatcher_model_blocked":true`)) {
		t.Fatalf("debug should show suspended dispatch: %s", res.Body)
	}
	ready := config.Default()
	configureMockDispatcherLLM(t, ready)
	s.cfgMu.Lock()
	s.cfg.LLM = ready.LLM
	s.cfgMu.Unlock()
	// Advance through the configuration cooldown without sleeping.
	retryAt := time.Now().UTC().Add(time.Minute)
	in, err := st.ClaimIMInbound(ctx, retryAt, retryAt.Add(time.Minute), "test-clock")
	if err != nil || in.Result != "model_unconfigured" || in.Attempts != 1 {
		t.Fatalf("configuration block must preserve the retry allowance: %+v %v", in, err)
	}
	in.State, in.Result, in.NextAt = "pending", "", time.Now().UTC()
	if err := st.FinishIMInbound(ctx, in); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if res := request(http.MethodPost, callback, body, ""); res.Code != http.StatusOK {
			t.Fatalf("callback code=%d body=%s", res.Code, res.Body)
		}
		if err := s.ProcessIMInbound(ctx); err != nil {
			t.Fatal(err)
		}
		if err := s.ProcessIMDelivery(ctx); err != nil {
			t.Fatal(err)
		}
	}
	tickets, err := st.ListTickets(ctx, store.TicketFilter{ProjectID: p.ID})
	if err != nil || len(tickets) != 1 || tickets[0].SourceChannel != domain.IMFeishu || tickets[0].SourceAccountID != account.ID || messages != 1 {
		t.Fatalf("tickets=%+v messages=%d err=%v", tickets, messages, err)
	}
	tk := tickets[0]
	link, err := url.Parse(s.publicTicketURL(tk.ID))
	if err != nil || link.Path == "" {
		t.Fatalf("public URL error %v", err)
	}
	public := request(http.MethodGet, "/api/v1"+link.Path, "", "")
	checkSource := func(res *httptest.ResponseRecorder) {
		t.Helper()
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"source":{"platform":"feishu","conversation_type":"group","bot_name":"现场支持"}`) {
			t.Fatalf("source code=%d body=%s", res.Code, res.Body)
		}
	}
	checkSource(public)
	checkSource(request(http.MethodGet, "/api/v1/tickets/"+tk.ID, "", "viewer"))
	checkSource(request(http.MethodGet, "/api/v1/tickets?project_id="+p.ID, "", "viewer"))
	for _, value := range []string{account.ID, "cli_test", "secret-test", "verify-test", "ou_secret_user", "oc_test"} {
		if strings.Contains(public.Body.String(), value) {
			t.Fatalf("private value in public payload: %q", value)
		}
	}

	now := time.Now().UTC()
	if err := ticket.Transition(tk, domain.TicketStatusWaitingInfo, now); err != nil {
		t.Fatal(err)
	}
	requestInfo := newTicketEvent(tk.ID, "agent_report", "agent:ticket", map[string][]string{"questions": {"哪个版本有问题？"}})
	if err := st.UpdateTicket(ctx, tk, requestInfo); err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessIMDelivery(ctx); err != nil {
		t.Fatal(err)
	}
	events, err := st.ListTicketEvents(ctx, tk.ID)
	if err != nil || domain.IMStatusSentAt(tk, events).IsZero() || messages != 2 {
		t.Fatalf("question should have a recorded delivery: messages=%d err=%v", messages, err)
	}
	// A reply can arrive at multiple bots in the same group. Only the bot that sent the question may attach it.
	other := domain.IMAccount{ID: "other-bot", ProjectID: p.ID, Platform: domain.IMFeishu, Mode: "http", Enabled: true,
		Name: "测试 Bot", AppKey: "other-app", AppSecret: "test-secret", CallbackToken: "other-token", RobotCode: "other-open-id"}
	if err := st.SaveIMAccount(ctx, &other); err != nil {
		t.Fatal(err)
	}
	quoteBody := func(app, token, quote, messageID, text string) string {
		content, _ := json.Marshal(map[string]string{"text": text})
		return fmt.Sprintf(`{"header":{"token":%q,"app_id":%q,"event_type":"im.message.receive_v1"},"event":{"sender":{"sender_type":"user","sender_id":{"open_id":"ou_secret_user"}},"message":{"message_id":%q,"parent_id":%q,"chat_id":"oc_test","chat_type":"group","message_type":"text","content":%q}}}`, token, app, messageID, quote, string(content))
	}
	processQuote := func(path, payload string) {
		t.Helper()
		if res := request(http.MethodPost, path, payload, ""); res.Code != http.StatusOK {
			t.Fatalf("quote callback code=%d body=%s", res.Code, res.Body)
		}
		if err := s.ProcessIMInbound(ctx); err != nil {
			t.Fatal(err)
		}
	}
	processQuote("/api/v1/webhooks/feishu/accounts/"+other.ID, quoteBody(other.AppKey, other.CallbackToken, "om_out_2", "om_follow", "版本是 3.2.1"))
	untouched, err := st.GetTicket(ctx, tk.ID)
	if err != nil || untouched.Status != domain.TicketStatusWaitingInfo {
		t.Fatalf("different bot attached the quote: %v, %v", untouched, err)
	}
	processQuote(callback, quoteBody("cli_test", "verify-test", "om_out_2", "om_follow", "版本是 3.2.1"))
	updated, err := st.GetTicket(ctx, tk.ID)
	if err != nil || updated.Status != domain.TicketStatusInvestigating {
		t.Fatalf("quoted follow-up should resume investigation: %v, %v", updated, err)
	}
	events, err = st.ListTicketEvents(ctx, tk.ID)
	if err != nil || !bytes.Contains(events[len(events)-1].Payload, []byte("版本是 3.2.1")) {
		t.Fatalf("quoted follow-up missing from ticket: %v, %v", events, err)
	}
	if err := s.ProcessIMDelivery(ctx); err != nil || messages != 2 {
		t.Fatalf("unmentioned quote must stay quiet: messages=%d err=%v", messages, err)
	}

	explicitAppend := strings.ReplaceAll(strings.Replace(body, "om_msg", "om_append", 1), "无法登录", tk.Number+" 补充浏览器版本")
	if res := request(http.MethodPost, callback, explicitAppend, ""); res.Code != http.StatusOK {
		t.Fatalf("explicit append callback: %d %s", res.Code, res.Body)
	}
	if err := s.ProcessIMInbound(ctx); err != nil {
		t.Fatal(err)
	}
	deliveries, err := st.ListTicketIMDeliveries(ctx, tk.ID)
	if err != nil || len(deliveries) != 3 || deliveries[0].Kind != "append_ack" || deliveries[0].State != "pending" {
		t.Fatalf("explicit append acknowledgement: %+v, %v", deliveries, err)
	}

	qa := domain.QARecord{ID: "qa-test", ProjectID: p.ID, ConversationID: "oc_test", SenderID: "ou_secret_user",
		SourceAccountID: account.ID, SourceChannel: domain.IMFeishu, ConversationType: "group",
		Status: domain.QAAnswered, Question: "怎么清理缓存？", AnswerMessageID: "om_answer", Delivered: true, CreatedAt: now}
	if err := st.SaveQARecord(ctx, qa); err != nil {
		t.Fatal(err)
	}
	processQuote(callback, quoteBody("cli_test", "verify-test", "unrelated", "om_feedback_wrong", "还是不行"))
	processQuote(callback, quoteBody("cli_test", "verify-test", "om_answer", "om_feedback", "还是不行"))
	tickets, err = st.ListTickets(ctx, store.TicketFilter{ProjectID: p.ID})
	if err != nil || len(tickets) != 2 {
		t.Fatalf("only the quote of a delivered QA answer should create a ticket: %+v, %v", tickets, err)
	}
	for _, item := range tickets {
		if item.ID != tk.ID && item.Title != qa.Question {
			t.Fatalf("QA handoff lost the original question: %q", item.Title)
		}
	}

}

func mockIMResponse(r *http.Request, raw string) *http.Response {
	return &http.Response{Request: r, StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewBufferString(raw))}
}
