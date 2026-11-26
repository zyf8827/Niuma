package dingtalk

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"mendora/internal/channel"
	"mendora/internal/domain"
)

type BotCallback struct {
	ConversationID            string `json:"conversationId"`
	ConversationType          string `json:"conversationType"` // 1=direct, 2=group
	ConversationTitle         string `json:"conversationTitle"`
	RobotCode                 string `json:"robotCode"`
	MsgID                     string `json:"msgId"`
	MsgType                   string `json:"msgtype"`
	SenderID                  string `json:"senderId"`
	SenderStaffID             string `json:"senderStaffId"`
	SenderNick                string `json:"senderNick"`
	CreateAt                  int64  `json:"createAt"`
	IsInAtList                bool   `json:"isInAtList"`
	SessionWebhook            string `json:"sessionWebhook"`
	SessionWebhookExpiredTime int64  `json:"sessionWebhookExpiredTime"`
	Text                      *struct {
		Content string `json:"content"`
	} `json:"text,omitempty"`
	Content *struct {
		RichText []struct {
			Text         string `json:"text,omitempty"`
			DownloadCode string `json:"downloadCode,omitempty"`
		} `json:"richText,omitempty"`
		DownloadCode string `json:"downloadCode,omitempty"`
		FileName     string `json:"fileName,omitempty"`
	} `json:"content,omitempty"`
	IsReplyMsg bool `json:"isReplyMsg"`
	RepliedMsg *struct {
		MsgID string `json:"msgId"`
	} `json:"repliedMsg,omitempty"`
}

// ParsedCallback carries the normalized inbound message and enterprise bot callback metadata.
type ParsedCallback struct {
	Message                 channel.InboundMessage
	SessionWebhook          string
	SessionWebhookExpiresAt time.Time
	RobotCode               string
	ConversationTitle       string
}

// VerifyCallbackSignature verifies DingTalk enterprise internal app HTTP callback headers (`timestamp` + `sign`).
func VerifyCallbackSignature(appSecret, timestampHeader, signHeader string, now time.Time) error {
	secret := strings.TrimSpace(appSecret)
	if secret == "" {
		return fmt.Errorf("app secret required for signature verification")
	}
	tsRaw := strings.TrimSpace(timestampHeader)
	signRaw := strings.TrimSpace(signHeader)
	if tsRaw == "" || signRaw == "" {
		return fmt.Errorf("missing dingtalk timestamp or sign header")
	}
	tsMs, err := strconv.ParseInt(tsRaw, 10, 64)
	if err != nil || tsMs <= 0 {
		return fmt.Errorf("invalid dingtalk timestamp header")
	}
	diff := now.UnixMilli() - tsMs
	if diff < 0 {
		diff = -diff
	}
	if diff > int64(time.Hour/time.Millisecond) {
		return fmt.Errorf("dingtalk callback timestamp expired")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(tsRaw + "\n" + secret))
	expected := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expected), []byte(signRaw)) {
		return fmt.Errorf("invalid dingtalk callback signature")
	}
	return nil
}

// ParseBotCallbackFull normalizes a DingTalk enterprise internal app bot callback (HTTP or Stream).
func ParseBotCallbackFull(raw []byte) (ParsedCallback, error) {
	var cb BotCallback
	if err := json.Unmarshal(raw, &cb); err != nil {
		return ParsedCallback{}, err
	}
	convType := channel.ConvGroup
	if cb.ConversationType == "1" {
		convType = channel.ConvDirect
	}
	var textParts []string
	if cb.Text != nil && strings.TrimSpace(cb.Text.Content) != "" {
		textParts = append(textParts, strings.TrimSpace(cb.Text.Content))
	}
	if cb.Content != nil {
		for _, rt := range cb.Content.RichText {
			if strings.TrimSpace(rt.Text) != "" {
				textParts = append(textParts, strings.TrimSpace(rt.Text))
			}
		}
		if cb.Content.FileName != "" {
			textParts = append(textParts, "[文件:"+cb.Content.FileName+"]")
		}
	}
	replyTo := ""
	if cb.IsReplyMsg && cb.RepliedMsg != nil {
		replyTo = cb.RepliedMsg.MsgID
	}
	senderID := cb.SenderStaffID
	if senderID == "" {
		senderID = cb.SenderID
	}
	sentAt := time.Now().UTC()
	if cb.CreateAt > 0 {
		sentAt = time.UnixMilli(cb.CreateAt).UTC()
	}
	var expiresAt time.Time
	if cb.SessionWebhookExpiredTime > 0 {
		expiresAt = time.UnixMilli(cb.SessionWebhookExpiredTime).UTC()
	}
	msg := channel.InboundMessage{
		Channel:        "dingtalk",
		ConvPlatformID: cb.ConversationID,
		ConvType:       convType,
		PlatformMsgID:  cb.MsgID,
		SenderID:       senderID,
		SenderName:     cb.SenderNick,
		SentAt:         sentAt,
		Kind:           cb.MsgType,
		Text:           strings.Join(textParts, "\n"),
		MentionsBot:    cb.IsInAtList || convType == channel.ConvDirect,
		ReplyToMsgID:   replyTo,
		Source:         channel.SourcePush,
	}
	return ParsedCallback{
		Message:                 msg,
		SessionWebhook:          strings.TrimSpace(cb.SessionWebhook),
		SessionWebhookExpiresAt: expiresAt,
		RobotCode:               strings.TrimSpace(cb.RobotCode),
		ConversationTitle:       strings.TrimSpace(cb.ConversationTitle),
	}, nil
}

// ParseBotCallback normalizes a DingTalk Stream/HTTP bot callback into channel.InboundMessage.
func ParseBotCallback(raw []byte) (channel.InboundMessage, string, error) {
	parsed, err := ParseBotCallbackFull(raw)
	if err != nil {
		return channel.InboundMessage{}, "", err
	}
	return parsed.Message, parsed.SessionWebhook, nil
}

type BotSender struct {
	httpClient *http.Client
	guard      *channel.OutboundGuard
}

func NewBotSender() *BotSender {
	return &BotSender{
		httpClient: &http.Client{Timeout: 10 * time.Second},
		guard:      channel.NewOutboundGuard(),
	}
}

func appendMentionTokens(text string, atUserIDs []string) string {
	var tokens []string
	for _, uid := range atUserIDs {
		u := strings.TrimSpace(uid)
		if u == "" || strings.Contains(text, "@"+u) {
			continue
		}
		tokens = append(tokens, "@"+u)
	}
	if len(tokens) == 0 {
		return text
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return strings.Join(tokens, " ")
	}
	return trimmed + "\n\n" + strings.Join(tokens, " ")
}

func (s *BotSender) SendMarkdown(ctx context.Context, webhookURL string, tk *domain.Ticket, title, md string, atUserIDs []string, isManualRelay bool) error {
	if err := s.guard.Check(tk, md, isManualRelay); err != nil {
		return err
	}
	text := appendMentionTokens(md, atUserIDs)
	payload := map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]string{
			"title": title,
			"text":  text,
		},
		"at": map[string]any{
			"atUserIds": atUserIDs,
		},
	}
	return s.postJSON(ctx, webhookURL, payload)
}

// SendConclusionCard sends a non-technical conclusion ActionCard with confirm/unresolved/escalate buttons.
func (s *BotSender) SendConclusionCard(ctx context.Context, webhookURL string, tk *domain.Ticket, webBaseURL string) error {
	if tk == nil || tk.AIConclusion == nil {
		return fmt.Errorf("ticket conclusion required")
	}
	if err := s.guard.Check(tk, tk.AIConclusion.UserAdvice, false); err != nil {
		return err
	}
	text := fmt.Sprintf("### %s 处理建议\n\n%s", tk.Number, tk.AIConclusion.UserAdvice)
	card := map[string]any{
		"title": fmt.Sprintf("%s 处理建议", tk.Number),
		"text":  text,
	}
	base := strings.TrimRight(strings.TrimSpace(webBaseURL), "/")
	if base != "" && strings.TrimSpace(tk.ID) != "" {
		page := base + "/tickets/" + tk.ID
		card["text"] = text + "\n\n[查看工单](" + page + ")"
		card["btnOrientation"] = "1"
		card["btns"] = []map[string]string{
			{"title": "已解决", "actionURL": page + "?card_action=confirm_resolved"},
			{"title": "未解决", "actionURL": page + "?card_action=unresolved"},
			{"title": "转人工", "actionURL": page + "?card_action=request_human"},
		}
	}
	payload := map[string]any{
		"msgtype":    "actionCard",
		"actionCard": card,
	}
	return s.postJSON(ctx, webhookURL, payload)
}

func (s *BotSender) postJSON(ctx context.Context, url string, payload any) error {
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("dingtalk webhook returned %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if len(raw) > 0 {
		var result struct {
			ErrCode int    `json:"errcode"`
			ErrMsg  string `json:"errmsg"`
		}
		if json.Unmarshal(raw, &result) == nil && result.ErrCode != 0 {
			return fmt.Errorf("dingtalk webhook error %d: %s", result.ErrCode, result.ErrMsg)
		}
	}
	return nil
}

// WebhookSender implements channel.Sender on top of BotSender using per-conversation session webhooks.
type WebhookSender struct {
	bot            *BotSender
	resolveWebhook func(convID string) string
}

func NewWebhookSender(bot *BotSender, resolveWebhook func(convID string) string) *WebhookSender {
	if bot == nil {
		bot = NewBotSender()
	}
	return &WebhookSender{bot: bot, resolveWebhook: resolveWebhook}
}

func (s *WebhookSender) Capabilities() channel.Capabilities {
	return channel.Capabilities{
		SupportsCard:       true,
		SupportsCardUpdate: false,
		SupportsMention:    true,
		SupportsPullSync:   true,
	}
}

func (s *WebhookSender) SendText(ctx context.Context, convID, text string, mentionIDs []string) (string, error) {
	if s.resolveWebhook == nil {
		return "", fmt.Errorf("dingtalk session webhook resolver not configured")
	}
	webhookURL := strings.TrimSpace(s.resolveWebhook(convID))
	if webhookURL == "" {
		return "", fmt.Errorf("no dingtalk session webhook cached for conversation %s", convID)
	}
	if err := s.bot.guard.Check(nil, text, false); err != nil {
		return "", err
	}
	payload := map[string]any{
		"msgtype": "text",
		"text": map[string]string{
			"content": text,
		},
		"at": map[string]any{
			"atUserIds": mentionIDs,
		},
	}
	if err := s.bot.postJSON(ctx, webhookURL, payload); err != nil {
		return "", err
	}
	return domain.NewID("dtmsg"), nil
}

func (s *WebhookSender) SendMarkdown(ctx context.Context, convID, title, md string, mentionIDs []string) (string, error) {
	if s.resolveWebhook == nil {
		return "", fmt.Errorf("dingtalk session webhook resolver not configured")
	}
	webhookURL := strings.TrimSpace(s.resolveWebhook(convID))
	if webhookURL == "" {
		return "", fmt.Errorf("no dingtalk session webhook cached for conversation %s", convID)
	}
	if err := s.bot.SendMarkdown(ctx, webhookURL, nil, title, md, mentionIDs, false); err != nil {
		return "", err
	}
	return domain.NewID("dtmsg"), nil
}
