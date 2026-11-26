package dingtalk

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"mendora/internal/channel"
	"mendora/internal/domain"
)

type BotCallback struct {
	ConversationID   string `json:"conversationId"`
	ConversationType string `json:"conversationType"` // 1=direct, 2=group
	MsgID            string `json:"msgId"`
	MsgType          string `json:"msgtype"`
	SenderID         string `json:"senderId"`
	SenderStaffID    string `json:"senderStaffId"`
	SenderNick       string `json:"senderNick"`
	CreateAt         int64  `json:"createAt"`
	IsInAtList       bool   `json:"isInAtList"`
	SessionWebhook   string `json:"sessionWebhook"`
	Text             *struct {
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

// ParseBotCallback normalizes a DingTalk Stream/HTTP bot callback into channel.InboundMessage.
func ParseBotCallback(raw []byte) (channel.InboundMessage, string, error) {
	var cb BotCallback
	if err := json.Unmarshal(raw, &cb); err != nil {
		return channel.InboundMessage{}, "", err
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
	msg := channel.InboundMessage{
		Channel:        "dingtalk",
		ConvPlatformID: cb.ConversationID,
		ConvType:       convType,
		PlatformMsgID:  cb.MsgID,
		SenderID:       senderID,
		SenderName:     cb.SenderNick,
		SentAt:         time.UnixMilli(cb.CreateAt).UTC(),
		Kind:           cb.MsgType,
		Text:           strings.Join(textParts, "\n"),
		MentionsBot:    cb.IsInAtList || convType == channel.ConvDirect,
		ReplyToMsgID:   replyTo,
		Source:         channel.SourcePush,
	}
	return msg, cb.SessionWebhook, nil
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

func (s *BotSender) SendMarkdown(ctx context.Context, webhookURL string, tk *domain.Ticket, title, md string, atUserIDs []string, isManualRelay bool) error {
	if err := s.guard.Check(tk, md, isManualRelay); err != nil {
		return err
	}
	payload := map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]string{
			"title": title,
			"text":  md,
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
	payload := map[string]any{
		"msgtype": "actionCard",
		"actionCard": map[string]any{
			"title":          fmt.Sprintf("%s 处理建议", tk.Number),
			"text":           fmt.Sprintf("### %s 处理建议\n\n%s", tk.Number, tk.AIConclusion.UserAdvice),
			"btnOrientation": "1",
			"btns": []map[string]string{
				{"title": "已解决", "actionURL": fmt.Sprintf("%s/tickets/%s?card_action=confirm_resolved", webBaseURL, tk.ID)},
				{"title": "未解决", "actionURL": fmt.Sprintf("%s/tickets/%s?card_action=unresolved", webBaseURL, tk.ID)},
				{"title": "转人工", "actionURL": fmt.Sprintf("%s/tickets/%s?card_action=request_human", webBaseURL, tk.ID)},
			},
		},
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
	if resp.StatusCode >= 300 {
		return fmt.Errorf("dingtalk webhook returned %d", resp.StatusCode)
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
