package dingtalk

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"niuma/internal/channel"
	"niuma/internal/domain"
)

type richSegment struct {
	Type                string `json:"type,omitempty"`
	Text                string `json:"text,omitempty"`
	DownloadCode        string `json:"downloadCode,omitempty"`
	PictureDownloadCode string `json:"pictureDownloadCode,omitempty"`
	AudioDownloadCode   string `json:"audioDownloadCode,omitempty"`
	FileName            string `json:"fileName,omitempty"`
}

type BotCallback struct {
	ConversationID    string `json:"conversationId"`
	ConversationType  string `json:"conversationType"` // 1=direct, 2=group
	ConversationTitle string `json:"conversationTitle"`
	RobotCode         string `json:"robotCode"`
	ChatbotUserID     string `json:"chatbotUserId"`
	MsgID             string `json:"msgId"`
	MsgType           string `json:"msgtype"`
	SenderID          string `json:"senderId"`
	SenderStaffID     string `json:"senderStaffId"`
	SenderNick        string `json:"senderNick"`
	CreateAt          int64  `json:"createAt"`
	IsInAtList        bool   `json:"isInAtList"`
	AtUsers           []struct {
		DingtalkID string `json:"dingtalkId"`
		StaffID    string `json:"staffId,omitempty"`
	} `json:"atUsers,omitempty"`
	SessionWebhook            string `json:"sessionWebhook"`
	SessionWebhookExpiredTime int64  `json:"sessionWebhookExpiredTime"`
	Text                      *struct {
		Content string `json:"content"`
	} `json:"text,omitempty"`
	Content *struct {
		RichText     json.RawMessage `json:"richText,omitempty"`
		DownloadCode string          `json:"downloadCode,omitempty"`
		FileName     string          `json:"fileName,omitempty"`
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
		// DingTalk may deliver "+" / "/" / "=" URL-encoded in HTTP headers.
		decoded, decErr := url.QueryUnescape(signRaw)
		if decErr != nil || !hmac.Equal([]byte(expected), []byte(decoded)) {
			return fmt.Errorf("invalid dingtalk callback signature")
		}
	}
	return nil
}

func parseRichTextSegments(raw json.RawMessage) []richSegment {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var flat []richSegment
	if json.Unmarshal(raw, &flat) == nil {
		return flat
	}
	var nested [][]richSegment
	if json.Unmarshal(raw, &nested) == nil {
		var out []richSegment
		for _, row := range nested {
			out = append(out, row...)
		}
		return out
	}
	return nil
}

func attachmentPlaceholder(kind, fileName string) string {
	if strings.TrimSpace(fileName) != "" {
		return "[文件:" + strings.TrimSpace(fileName) + "]"
	}
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "picture", "image":
		return "[图片]"
	case "audio", "voice":
		return "[语音]"
	case "video":
		return "[视频]"
	default:
		return "[文件]"
	}
}

func chatbotInAtUsers(chatbotUserID string, atUsers []struct {
	DingtalkID string `json:"dingtalkId"`
	StaffID    string `json:"staffId,omitempty"`
}) bool {
	botID := strings.TrimSpace(chatbotUserID)
	if botID == "" {
		return false
	}
	for _, u := range atUsers {
		if strings.TrimSpace(u.DingtalkID) == botID {
			return true
		}
	}
	return false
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
	var attachments []channel.InboundAttachment
	if cb.Text != nil && strings.TrimSpace(cb.Text.Content) != "" {
		textParts = append(textParts, strings.TrimSpace(cb.Text.Content))
	}
	if cb.Content != nil {
		hasRichAtt := false
		for _, seg := range parseRichTextSegments(cb.Content.RichText) {
			if strings.TrimSpace(seg.Text) != "" {
				textParts = append(textParts, strings.TrimSpace(seg.Text))
			}
			if seg.Type != "" && seg.Type != "text" {
				hasRichAtt = true
				textParts = append(textParts, attachmentPlaceholder(seg.Type, seg.FileName))
				if strings.TrimSpace(seg.DownloadCode) != "" {
					attachments = append(attachments, channel.InboundAttachment{
						Kind:         seg.Type,
						FileName:     strings.TrimSpace(seg.FileName),
						DownloadCode: strings.TrimSpace(seg.DownloadCode),
					})
				}
			}
		}
		if !hasRichAtt && (cb.Content.DownloadCode != "" || cb.Content.FileName != "") {
			textParts = append(textParts, attachmentPlaceholder(cb.MsgType, cb.Content.FileName))
			if strings.TrimSpace(cb.Content.DownloadCode) != "" {
				attachments = append(attachments, channel.InboundAttachment{
					Kind:         cb.MsgType,
					FileName:     strings.TrimSpace(cb.Content.FileName),
					DownloadCode: strings.TrimSpace(cb.Content.DownloadCode),
				})
			}
		}
	}
	replyTo := ""
	if cb.IsReplyMsg && cb.RepliedMsg != nil {
		replyTo = cb.RepliedMsg.MsgID
	}
	senderID := strings.TrimSpace(cb.SenderStaffID)
	if senderID == "" {
		senderID = strings.TrimSpace(cb.SenderID)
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
		Channel:           "dingtalk",
		ConvPlatformID:    cb.ConversationID,
		ConversationTitle: strings.TrimSpace(cb.ConversationTitle),
		ConvType:          convType,
		PlatformMsgID:     cb.MsgID,
		SenderID:          senderID,
		SenderName:        cb.SenderNick,
		SentAt:            sentAt,
		Kind:              cb.MsgType,
		Text:              strings.Join(textParts, "\n"),
		MentionsBot:       cb.IsInAtList || convType == channel.ConvDirect || chatbotInAtUsers(cb.ChatbotUserID, cb.AtUsers),
		ReplyToMsgID:      replyTo,
		Source:            channel.SourcePush,
		Attachments:       attachments,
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

// FilterMentionUserIDs keeps valid enterprise staffIds for Webhook @ mentions and drops
// temporary conversation IDs ($:LWCP_v1:... / openDingTalkId) that DingTalk cannot @.
func FilterMentionUserIDs(atUserIDs []string) []string {
	seen := make(map[string]bool, len(atUserIDs))
	var out []string
	for _, raw := range atUserIDs {
		id := strings.TrimSpace(raw)
		if id == "" || strings.HasPrefix(id, "$:") || isNonStaffDingTalkID(id) || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// isNonStaffDingTalkID filters out DingTalk unionId/openId tokens (e.g. from dws pull)
// that DingTalk's atUserIds cannot resolve and would render verbatim as "@<rawId>".
func isNonStaffDingTalkID(id string) bool {
	if strings.HasSuffix(id, "iEiE") {
		return true
	}
	if len(id) < 24 {
		return false
	}
	var hasUpper, hasLower, hasDigit bool
	for _, r := range id {
		switch {
		case r >= 'A' && r <= 'Z':
			hasUpper = true
		case r >= 'a' && r <= 'z':
			hasLower = true
		case r >= '0' && r <= '9':
			hasDigit = true
		default:
			return false
		}
	}
	return hasUpper && hasLower && hasDigit
}

func buildAtPayload(atUserIDs []string) map[string]any {
	if len(atUserIDs) == 0 {
		return nil
	}
	return map[string]any{
		"atUserIds": atUserIDs,
		"atMobiles": []string{},
		"isAtAll":   false,
	}
}

func appendMentionTokens(text string, atUserIDs []string) string {
	var tokens []string
	for _, uid := range FilterMentionUserIDs(atUserIDs) {
		if strings.Contains(text, "@"+uid) {
			continue
		}
		tokens = append(tokens, "@"+uid)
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
	title = domain.NormalizeModelText(title)
	md = domain.NormalizeModelText(md)
	if err := s.guard.Check(tk, md, isManualRelay); err != nil {
		return err
	}
	if strings.TrimSpace(title) == "" {
		title = "通知"
	}
	validAt := FilterMentionUserIDs(atUserIDs)
	text := appendMentionTokens(md, validAt)
	payload := map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]string{
			"title": title,
			"text":  text,
		},
	}
	if at := buildAtPayload(validAt); at != nil {
		payload["at"] = at
	}
	return s.postJSON(ctx, webhookURL, payload)
}

// SendConclusionCard sends a non-technical conclusion ActionCard with a link to the public ticket page.
func (s *BotSender) SendConclusionCard(ctx context.Context, webhookURL string, tk *domain.Ticket, pageURL string) error {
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
	if pageURL != "" {
		card["btnOrientation"] = "1"
		card["btns"] = []map[string]string{{"title": "查看工单", "actionURL": pageURL}}
	}
	var atIDs []string
	if tk.ConversationType != string(channel.ConvDirect) {
		atIDs = FilterMentionUserIDs(tk.ParticipantIDs())
	}
	payload := map[string]any{
		"msgtype":    "actionCard",
		"actionCard": card,
	}
	if at := buildAtPayload(atIDs); at != nil {
		payload["at"] = at
	}
	return s.postJSON(ctx, webhookURL, payload)
}

// ErrWebhookRejected means the provider reported it did not accept the message.
var ErrWebhookRejected = errors.New("dingtalk webhook rejected message")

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
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return err
	}
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone, http.StatusTooManyRequests:
		return fmt.Errorf("%w: status %d", ErrWebhookRejected, resp.StatusCode)
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("dingtalk webhook returned %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if len(raw) > 0 {
		var result struct {
			ErrCode int    `json:"errcode"`
			ErrMsg  string `json:"errmsg"`
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &result) == nil {
			if result.ErrCode != 0 {
				return fmt.Errorf("%w: %d", ErrWebhookRejected, result.ErrCode)
			}
			if result.Code != "" {
				return fmt.Errorf("%w: %s", ErrWebhookRejected, result.Code)
			}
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
	text = domain.NormalizeModelText(text)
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
	validAt := FilterMentionUserIDs(mentionIDs)
	payload := map[string]any{
		"msgtype": "text",
		"text": map[string]string{
			"content": appendMentionTokens(text, validAt),
		},
	}
	if at := buildAtPayload(validAt); at != nil {
		payload["at"] = at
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
