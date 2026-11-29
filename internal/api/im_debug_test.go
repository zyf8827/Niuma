package api

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"niuma/internal/auth"
	"niuma/internal/channel/dingtalk"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/store"
)

func TestIMAccountDebug_IsolatesCallbackHistory(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	for _, id := range []string{"support", "unrelated"} {
		if err := st.CreateProject(ctx, &domain.Project{ID: id, Key: id, Name: id}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.CreateUser(ctx, &domain.User{ID: "admin", Username: "admin", Role: domain.RoleSuperAdmin, Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(ctx, "admin-session", "admin", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	key := []byte(strings.Repeat("x", 32))
	accounts := []domain.IMAccount{
		{ID: "ding", ProjectID: "support", Name: "钉钉客服", Platform: domain.IMDingTalk, Mode: "http", Enabled: true, AppKey: "dingkey", AppSecret: "ding-debug-secret"},
		{ID: "feishu", ProjectID: "support", Name: "飞书客服", Platform: domain.IMFeishu, Mode: "http", Enabled: true, AppKey: "f-app", AppSecret: "feishu-secret", CallbackToken: "verify-token"},
		{ID: "wecom", ProjectID: "support", Name: "企微客服", Platform: domain.IMWeCom, Mode: "http", Enabled: true, AppKey: "corp", RobotCode: "100001", AppSecret: "wecom-secret",
			CallbackToken: "wecom-token", CallbackAESKey: base64.RawStdEncoding.EncodeToString(key)},
	}
	for _, a := range accounts {
		if err := st.SaveIMAccount(ctx, &a); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	s := NewServer(cfg, st, auth.NewService(st), nil, nil, nil, slog.Default())
	router := s.Router()
	send := func(req *http.Request, status int) *httptest.ResponseRecorder {
		t.Helper()
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("%s %s returned %d: %s", req.Method, req.URL.Path, res.Code, res.Body)
		}
		return res
	}
	dt := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/dingtalk/accounts/ding", strings.NewReader(
		`{"conversationId":"direct","conversationType":"1","msgId":"d1","msgtype":"text","senderStaffId":"user","sessionWebhook":"https://ignored.invalid/?token=private","text":{"content":"ding message"}}`))
	stamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	sig := hmac.New(sha256.New, []byte(accounts[0].AppSecret))
	_, _ = sig.Write([]byte(stamp + "\n" + accounts[0].AppSecret))
	dt.Header.Set("timestamp", stamp)
	dt.Header.Set("sign", base64.StdEncoding.EncodeToString(sig.Sum(nil)))
	send(dt, 200)

	fs := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/feishu/accounts/feishu", strings.NewReader(
		`{"header":{"app_id":"f-app","token":"verify-token","event_type":"im.message.receive_v1"},"event":{"sender":{"sender_type":"user","sender_id":{"open_id":"user"}},"message":{"message_id":"f1","chat_id":"fs","chat_type":"p2p","message_type":"text","content":"{\"text\":\"feishu message\"}"}}}`))
	send(fs, 200)

	xml := `<xml><ToUserName>corp</ToUserName><AgentID>100001</AgentID><FromUserName>alice</FromUserName><MsgId>123</MsgId><MsgType>text</MsgType><Content>wecom message</Content></xml>`
	clear := make([]byte, 20)
	binary.BigEndian.PutUint32(clear[16:], uint32(len(xml)))
	clear = append(clear, []byte(xml+"corp")...)
	padding := 32 - len(clear)%32
	for range padding {
		clear = append(clear, byte(padding))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	cipher.NewCBCEncrypter(block, key[:16]).CryptBlocks(clear, clear)
	encrypted := base64.StdEncoding.EncodeToString(clear)
	stamp = strconv.FormatInt(time.Now().Unix(), 10)
	parts := []string{accounts[2].CallbackToken, stamp, "nonce", encrypted}
	sort.Strings(parts)
	digest := sha1.Sum([]byte(strings.Join(parts, "")))
	q := url.Values{"timestamp": {stamp}, "nonce": {"nonce"}, "msg_signature": {hex.EncodeToString(digest[:])}}
	send(httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/wecom/accounts/wecom?"+q.Encode(), strings.NewReader("<xml><Encrypt>"+encrypted+"</Encrypt></xml>")), 200)

	debug := func(method, project, bot string, status int) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v1/projects/"+project+"/im/accounts/"+bot+"/debug", nil)
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: "admin-session"})
		return send(req, status)
	}
	for _, a := range accounts {
		res := debug(http.MethodGet, "support", a.ID, 200)
		var out struct {
			Items []dingtalk.DebugEntry `json:"items"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || len(out.Items) != 1 || out.Items[0].AccountID != a.ID || out.Items[0].Text != a.ID+" message" || !out.Items[0].OK {
			t.Fatalf("unexpected debug response for %s: %s %v", a.ID, res.Body, err)
		}
		for _, secret := range []string{"private", "verify-token", "wecom-token", encrypted, accounts[0].AppSecret} {
			if strings.Contains(res.Body.String(), secret) {
				t.Fatalf("debug returned callback credentials for %s", a.ID)
			}
		}
	}
	debug(http.MethodDelete, "unrelated", "feishu", 404)
	debug(http.MethodDelete, "support", "feishu", 200)
	if res := debug(http.MethodGet, "support", "feishu", 200); !strings.Contains(res.Body.String(), `"items":[]`) {
		t.Fatalf("account debug was not cleared: %s", res.Body)
	}
	if res := debug(http.MethodGet, "support", "ding", 200); !strings.Contains(res.Body.String(), "ding message") {
		t.Fatalf("clearing one robot removed another: %s", res.Body)
	}
}
