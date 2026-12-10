package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"niuma/internal/channel"
	"niuma/internal/channel/dingtalk"
	"niuma/internal/channel/imhttp"
	"niuma/internal/domain"
	"niuma/internal/store"
)

type imAccountView struct {
	domain.IMAccount
	HasCallbackToken  bool   `json:"has_callback_token"`
	HasCallbackAESKey bool   `json:"has_callback_aes_key"`
	HasAppSecret      bool   `json:"has_app_secret"`
	WebhookURL        string `json:"webhook_url"`
	Online            bool   `json:"online"`
}

func (s *Server) imAccountView(a domain.IMAccount) imAccountView {
	a.DwsGroupIDs = append([]string{}, a.DwsGroupIDs...)
	view := imAccountView{IMAccount: a, HasAppSecret: a.AppSecret != "", HasCallbackToken: a.CallbackToken != "", HasCallbackAESKey: a.CallbackAESKey != "",
		WebhookURL: s.publicBaseURL() + "/api/v1/webhooks/" + a.Platform + "/accounts/" + a.ID}
	s.dingtalk.mu.Lock()
	runner := s.dingtalk.projectStreams[a.ID]
	s.dingtalk.mu.Unlock()
	if runner != nil {
		view.Online = runner.client.Status().State == "connected"
	}
	return view
}

func (s *Server) handleListIMAccounts(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "id")
	if _, err := s.store.GetProject(r.Context(), projectID); err != nil {
		writeErr(w, http.StatusNotFound, "项目不存在")
		return
	}
	accounts, err := s.store.ListIMAccounts(r.Context(), projectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取接入账号")
		return
	}
	items := make([]imAccountView, 0, len(accounts))
	for _, a := range accounts {
		items = append(items, s.imAccountView(a))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleSaveIMAccount(w http.ResponseWriter, r *http.Request) {
	s.imConfigMu.Lock()
	defer s.imConfigMu.Unlock()
	ctx := r.Context()
	projectID := chi.URLParam(r, "id")
	if _, err := s.store.GetProject(ctx, projectID); err != nil {
		writeErr(w, http.StatusNotFound, "项目不存在")
		return
	}
	var in struct {
		Platform       string    `json:"platform"`
		CallbackToken  string    `json:"callback_token"`
		CallbackAESKey *string   `json:"callback_aes_key"`
		Name           *string   `json:"name"`
		Mode           *string   `json:"mode"`
		AppKey         string    `json:"app_key"`
		AppSecret      string    `json:"app_secret"`
		RobotCode      *string   `json:"robot_code"`
		Enabled        *bool     `json:"enabled"`
		PullContext    *bool     `json:"pull_context"`
		DwsGroupIDs    *[]string `json:"dws_group_ids"`
		Revision       int64     `json:"revision"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		writeErr(w, http.StatusBadRequest, "接入账号格式不正确")
		return
	}
	id := chi.URLParam(r, "account_id")
	a := domain.IMAccount{Platform: strings.TrimSpace(in.Platform), ID: domain.NewID("ima"), ProjectID: projectID, AppKey: strings.TrimSpace(in.AppKey), Mode: "http"}
	status := http.StatusCreated
	if id != "" {
		account, err := s.imAccount(ctx, projectID, id)
		if err != nil {
			writeErr(w, http.StatusNotFound, "接入账号不存在")
			return
		}
		a = account
		if a.Revision != in.Revision || in.AppKey != "" && in.AppKey != a.AppKey || in.Platform != "" && in.Platform != a.Platform || a.Platform == domain.IMWeCom && in.RobotCode != nil && strings.TrimSpace(*in.RobotCode) != a.RobotCode {
			writeErr(w, http.StatusConflict, "接入账号已变更或 AppKey 不可修改")
			return
		}
		status = http.StatusOK
	}
	if in.Name != nil {
		a.Name = strings.TrimSpace(*in.Name)
	}
	if in.Mode != nil {
		a.Mode = strings.TrimSpace(*in.Mode)
	}
	if secret := strings.TrimSpace(in.AppSecret); secret != "" {
		a.AppSecret = secret
	}
	if in.RobotCode != nil {
		a.RobotCode = strings.TrimSpace(*in.RobotCode)
	}
	if token := strings.TrimSpace(in.CallbackToken); token != "" {
		a.CallbackToken = token
	}
	if in.CallbackAESKey != nil {
		a.CallbackAESKey = strings.TrimSpace(*in.CallbackAESKey)
	}
	if in.Enabled != nil {
		a.Enabled = *in.Enabled
	}
	if in.PullContext != nil {
		a.PullContext = *in.PullContext
	}
	if in.DwsGroupIDs != nil {
		a.DwsGroupIDs = nil
		for _, raw := range *in.DwsGroupIDs {
			if len(raw) > 512 {
				writeErr(w, http.StatusBadRequest, "dws 拉取群的会话 ID 过长")
				return
			}
			if group := strings.TrimSpace(raw); group != "" && !slices.Contains(a.DwsGroupIDs, group) {
				a.DwsGroupIDs = append(a.DwsGroupIDs, group)
			}
		}
	}
	if a.Name == "" || a.AppKey == "" || a.AppSecret == "" || a.Mode != "http" && a.Mode != "stream" {
		writeErr(w, http.StatusBadRequest, "请提供名称、AppKey、AppSecret 和有效的连接模式")
		return
	}
	switch a.Platform {
	case domain.IMDingTalk:
		if a.PullContext && len(a.DwsGroupIDs) == 0 {
			writeErr(w, http.StatusBadRequest, "启用 dws 拉取时请至少添加一个群")
			return
		}
	case domain.IMFeishu:
		if a.Mode != "http" || a.CallbackToken == "" || a.RobotCode == "" {
			writeErr(w, http.StatusBadRequest, "飞书需要 HTTP 回调、Verification Token 和用于识别群聊 @ 的机器人 Open ID")
			return
		}
	case domain.IMWeCom:
		agentID, err := strconv.ParseInt(a.RobotCode, 10, 32)
		if a.Mode != "http" || a.CallbackToken == "" || !imhttp.ValidWeComAESKey(a.CallbackAESKey) ||
			err != nil || agentID <= 0 || a.RobotCode != strconv.FormatInt(agentID, 10) {
			writeErr(w, http.StatusBadRequest, "企业微信自建应用需要 AgentId、Token 和有效的 EncodingAESKey，支持应用单聊")
			return
		}
	default:
		writeErr(w, http.StatusBadRequest, "不支持的机器人类型")
		return
	}
	if a.Platform != domain.IMDingTalk && (a.PullContext || len(a.DwsGroupIDs) > 0) {
		writeErr(w, http.StatusBadRequest, "dws 群上下文仅支持钉钉")
		return
	}
	if err := s.store.SaveIMAccount(ctx, &a); err != nil {
		switch {
		case errors.Is(err, store.ErrDwsGroupConflict):
			writeErr(w, http.StatusConflict, "所选 dws 拉取群已由其他账号启用，请调整群清单")
		case errors.Is(err, store.ErrConflict):
			writeErr(w, http.StatusConflict, "账号版本冲突或应用标识已使用")
		default:
			writeErr(w, http.StatusInternalServerError, "无法保存接入账号")
		}
		return
	}
	if a.Platform == domain.IMDingTalk {
		s.reconfigureDingTalk()
	}
	writeJSON(w, status, s.imAccountView(a))
}

func (s *Server) imAccount(ctx context.Context, projectID, accountID string) (domain.IMAccount, error) {
	accounts, err := s.store.ListIMAccounts(ctx, projectID)
	if err != nil {
		return domain.IMAccount{}, err
	}
	for _, a := range accounts {
		if a.ID == accountID {
			return a, nil
		}
	}
	return domain.IMAccount{}, store.ErrNotFound
}

func (s *Server) handleIMAccountWebhook(w http.ResponseWriter, r *http.Request) {
	a, err := s.imAccount(r.Context(), "", chi.URLParam(r, "account_id"))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusServiceUnavailable, "暂时无法读取接入账号")
		return
	}
	if err != nil || !a.Enabled || a.Mode != "http" || a.Platform != domain.IMDingTalk {
		writeErr(w, http.StatusNotFound, "接入账号不可用")
		return
	}
	record := func(raw []byte, parsed dingtalk.ParsedCallback, cause error) {
		parsed.Message.AccountID = a.ID
		s.recordDingTalkInbound(a.ProjectID, "http", raw, parsed, cause)
	}
	fail := func(status int, msg string) {
		record(nil, dingtalk.ParsedCallback{}, errors.New(msg))
		writeErr(w, status, msg)
	}
	if dingtalk.VerifyCallbackSignature(a.AppSecret, r.Header.Get("timestamp"), r.Header.Get("sign"), time.Now().UTC()) != nil {
		fail(http.StatusUnauthorized, "钉钉签名无效")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	if err != nil {
		fail(http.StatusBadRequest, "钉钉消息格式不正确")
		return
	}
	parsed, err := dingtalk.ParseBotCallbackFull(raw)
	if err != nil || !validIMCallback(a, parsed) {
		fail(http.StatusBadRequest, "钉钉消息与接入账号不匹配")
		return
	}
	if err := s.acceptAccountCallback(r.Context(), a, parsed); err != nil {
		record(raw, parsed, errors.New("暂时无法受理消息"))
		writeErr(w, http.StatusServiceUnavailable, "暂时无法受理消息")
		return
	}
	record(raw, parsed, nil)
	writeJSON(w, http.StatusOK, map[string]any{"accepted": true, "async": true, "msg_id": parsed.Message.PlatformMsgID})
}

func validIMCallback(a domain.IMAccount, p dingtalk.ParsedCallback) bool {
	return strings.TrimSpace(p.Message.ConvPlatformID) != "" && strings.TrimSpace(p.Message.PlatformMsgID) != "" &&
		len(p.Message.ConvPlatformID) <= 512 && len(p.Message.PlatformMsgID) <= 512 && len(p.Message.SenderID) <= 512 &&
		(a.RobotCode == "" || p.RobotCode == "" || a.RobotCode == p.RobotCode) &&
		(p.Message.ConvType != channel.ConvDirect || p.Message.SenderID != "")
}

func (s *Server) acceptAccountCallback(ctx context.Context, a domain.IMAccount, p dingtalk.ParsedCallback) error {
	msg := p.Message
	msg.ProjectID, msg.AccountID, msg.Channel = a.ProjectID, a.ID, a.Platform
	if !imAccountAllows(a, msg) {
		return nil
	}
	if p.SessionWebhook != "" && !p.SessionWebhookExpiresAt.IsZero() && p.SessionWebhookExpiresAt.After(time.Now().UTC()) {
		s.dingtalk.rememberWebhook(msg.ConversationRef(), p.SessionWebhook, p.SessionWebhookExpiresAt)
	}
	return s.acceptIMMessage(ctx, a, msg)
}

const imBareAttachmentDebounce = 12 * time.Second

func isBareAttachmentMessage(msg channel.InboundMessage) bool {
	if strings.TrimSpace(msg.Text) != "" || strings.TrimSpace(msg.ReplyToMsgID) != "" {
		return false
	}
	return len(msg.Attachments) > 0 || (msg.Kind != "" && msg.Kind != "text")
}

func (s *Server) acceptIMMessage(ctx context.Context, a domain.IMAccount, msg channel.InboundMessage) error {
	msg.ProjectID, msg.AccountID, msg.Channel = a.ProjectID, a.ID, a.Platform
	if !imAccountAllows(a, msg) {
		return nil
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	nextAt := now
	if (msg.ConvType == channel.ConvDirect || msg.MentionsBot) && isBareAttachmentMessage(msg) && !s.dingtalk.isSelfMessage(msg) {
		nextAt = now.Add(imBareAttachmentDebounce)
	}
	in := domain.IMInbound{ID: domain.NewID("imi"), DedupeKey: msg.DedupeKey(), SessionKey: msg.ConversationRef().Key(),
		Payload: payload, NextAt: nextAt}
	if msg.ConvType == channel.ConvGroup && msg.MentionsBot && !s.dingtalk.isSelfMessage(msg) {
		in.GroupClaim = [4]string{a.ProjectID, imClaimConversation(msg), msg.PlatformMsgID, a.ID}
	}
	return s.store.AcceptIMInbound(ctx, in)
}

func (h *dingtalkHub) clearAccountWebhooksLocked(accountID string) {
	for ref := range h.sessions {
		if ref.AccountID == accountID {
			delete(h.sessions, ref)
		}
	}
}

func imAccountAllows(a domain.IMAccount, msg channel.InboundMessage) bool {
	if !a.Enabled || msg.ProjectID != a.ProjectID || msg.Channel != a.Platform {
		return false
	}
	if msg.ConvType == channel.ConvDirect {
		if a.Platform == domain.IMWeCom {
			return msg.SenderID != "" && msg.SenderID != "@all" && !strings.Contains(msg.SenderID, "|") && msg.ConvPlatformID == msg.SenderID
		}
		return msg.SenderID != ""
	}
	return (a.Platform == domain.IMDingTalk || a.Platform == domain.IMFeishu) && msg.ConvType == channel.ConvGroup
}

func imClaimConversation(msg channel.InboundMessage) string {
	if msg.Channel == domain.IMDingTalk {
		return msg.ConvPlatformID
	}
	return domain.EventKey(msg.Channel, msg.ConvPlatformID)
}
