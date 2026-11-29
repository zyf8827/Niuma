package imhttp

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"niuma/internal/channel"
	"niuma/internal/domain"
)

var ErrUnauthorized = errors.New("invalid IM callback authentication")

func equalCredential(got, want string) bool {
	return want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func recentTimestamp(timestamp string, now time.Time) bool {
	sec, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return false
	}
	diff := now.Sub(time.Unix(sec, 0))
	return diff >= -5*time.Minute && diff <= 5*time.Minute
}

// FeishuEvent verifies the app identity and returns the challenge or a supported message.
func FeishuEvent(a domain.IMAccount, h http.Header, raw []byte, now time.Time) (channel.InboundMessage, string, error) {
	var outer struct {
		Encrypt string `json:"encrypt"`
	}
	if err := json.Unmarshal(raw, &outer); err != nil {
		return channel.InboundMessage{}, "", err
	}
	authenticated := a.CallbackAESKey == ""
	if a.CallbackAESKey != "" {
		stamp, nonce := h.Get("X-Lark-Request-Timestamp"), h.Get("X-Lark-Request-Nonce")
		signature := sha256.Sum256(append([]byte(stamp+nonce+a.CallbackAESKey), raw...))
		authenticated = recentTimestamp(stamp, now) && nonce != "" &&
			equalCredential(h.Get("X-Lark-Signature"), hex.EncodeToString(signature[:]))
		if outer.Encrypt == "" {
			return channel.InboundMessage{}, "", ErrUnauthorized
		}
		var err error
		raw, err = decryptFeishu(outer.Encrypt, a.CallbackAESKey)
		if err != nil {
			return channel.InboundMessage{}, "", ErrUnauthorized
		}
	} else if outer.Encrypt != "" {
		return channel.InboundMessage{}, "", ErrUnauthorized
	}

	var e struct {
		Type      string `json:"type"`
		Token     string `json:"token"`
		Challenge string `json:"challenge"`
		Header    struct {
			Token     string `json:"token"`
			AppID     string `json:"app_id"`
			EventType string `json:"event_type"`
		} `json:"header"`
		Event struct {
			Sender struct {
				Type string `json:"sender_type"`
				ID   struct {
					OpenID string `json:"open_id"`
				} `json:"sender_id"`
			} `json:"sender"`
			Message struct {
				ID         string `json:"message_id"`
				ChatID     string `json:"chat_id"`
				ChatType   string `json:"chat_type"`
				Type       string `json:"message_type"`
				Content    string `json:"content"`
				ParentID   string `json:"parent_id"`
				CreateTime string `json:"create_time"`
				Mentions   []struct {
					Key string `json:"key"`
					ID  struct {
						OpenID string `json:"open_id"`
					} `json:"id"`
				} `json:"mentions"`
			} `json:"message"`
		} `json:"event"`
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		if !authenticated {
			return channel.InboundMessage{}, "", ErrUnauthorized
		}
		return channel.InboundMessage{}, "", err
	}
	if e.Type == "url_verification" {
		if !equalCredential(e.Token, a.CallbackToken) || e.Challenge == "" {
			return channel.InboundMessage{}, "", ErrUnauthorized
		}
		return channel.InboundMessage{}, e.Challenge, nil
	}
	if !authenticated || e.Header.AppID != a.AppKey || a.CallbackAESKey == "" && !equalCredential(e.Header.Token, a.CallbackToken) {
		return channel.InboundMessage{}, "", ErrUnauthorized
	}
	m := e.Event.Message
	if e.Header.EventType != "im.message.receive_v1" || e.Event.Sender.Type != "user" || m.Type != "text" {
		return channel.InboundMessage{}, "", nil
	}
	var content struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(m.Content), &content); err != nil {
		return channel.InboundMessage{}, "", err
	}
	chatType := channel.ConvGroup
	if m.ChatType == "p2p" {
		chatType = channel.ConvDirect
	} else if m.ChatType != "group" {
		return channel.InboundMessage{}, "", nil
	}
	mentioned := false
	for _, mention := range m.Mentions {
		if mention.ID.OpenID != "" && mention.ID.OpenID == a.RobotCode {
			mentioned = true
			if mention.Key != "" {
				content.Text = strings.ReplaceAll(content.Text, mention.Key, "")
			}
		}
	}
	if stamp, err := strconv.ParseInt(m.CreateTime, 10, 64); err == nil && stamp > 0 {
		now = time.UnixMilli(stamp).UTC()
	}
	return channel.InboundMessage{Channel: domain.IMFeishu, ConvPlatformID: m.ChatID, ConvType: chatType, PlatformMsgID: m.ID,
		SenderID: e.Event.Sender.ID.OpenID, SentAt: now, Kind: "text", Text: strings.TrimSpace(content.Text),
		MentionsBot: mentioned, ReplyToMsgID: m.ParentID, Source: channel.SourcePush}, "", nil
}
