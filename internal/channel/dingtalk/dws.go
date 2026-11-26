package dingtalk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"mendora/internal/channel"
)

var ErrAuthExpired = errors.New("dws assistant auth expired or unauthenticated")

// DwsClient invokes the official DingTalk Workspace CLI (`dws`) with an isolated assistant config dir
// to pull full group chat history (D08) and read DingTalk docs.
type DwsClient struct {
	Binary    string
	ConfigDir string
	Timeout   time.Duration
}

func NewDwsClient(configDir string) *DwsClient {
	return &DwsClient{
		Binary:    "dws",
		ConfigDir: configDir,
		Timeout:   20 * time.Second,
	}
}

type DwsMessage struct {
	MsgID        string `json:"msgId"`
	SenderID     string `json:"senderId"`
	SenderNick   string `json:"senderNick"`
	MsgType      string `json:"msgType"`
	Content      string `json:"content"`
	CreatedAtMs  int64  `json:"createdAt"`
	ReplyToMsgID string `json:"replyToMsgId,omitempty"`
}

func (c *DwsClient) CheckAuthStatus(ctx context.Context) error {
	out, err := c.run(ctx, "auth", "status", "--format", "json")
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "auth") || strings.Contains(strings.ToLower(err.Error()), "login") {
			return fmt.Errorf("%w: %v", ErrAuthExpired, err)
		}
		return err
	}
	if strings.Contains(strings.ToLower(string(out)), `"authenticated":false`) {
		return ErrAuthExpired
	}
	return nil
}

func (c *DwsClient) ListGroupMessages(ctx context.Context, groupID string, limit int) ([]channel.InboundMessage, error) {
	if limit <= 0 {
		limit = 50
	}
	out, err := c.run(ctx, "chat", "message", "list", "--group", groupID, "--limit", fmt.Sprintf("%d", limit), "--format", "json")
	if err != nil {
		return nil, err
	}
	var rawMsgs []DwsMessage
	if err := json.Unmarshal(out, &rawMsgs); err != nil {
		// Some dws versions wrap in {"items": [...]}
		var wrapped struct {
			Items []DwsMessage `json:"items"`
		}
		if err2 := json.Unmarshal(out, &wrapped); err2 != nil {
			return nil, fmt.Errorf("parse dws messages: %w", err)
		}
		rawMsgs = wrapped.Items
	}
	msgs := make([]channel.InboundMessage, 0, len(rawMsgs))
	for _, m := range rawMsgs {
		msgs = append(msgs, channel.InboundMessage{
			Channel:        "dingtalk",
			ConvPlatformID: groupID,
			ConvType:       channel.ConvGroup,
			PlatformMsgID:  m.MsgID,
			SenderID:       m.SenderID,
			SenderName:     m.SenderNick,
			SentAt:         time.UnixMilli(m.CreatedAtMs).UTC(),
			Kind:           m.MsgType,
			Text:           m.Content,
			ReplyToMsgID:   m.ReplyToMsgID,
			Source:         channel.SourcePull,
		})
	}
	return msgs, nil
}

func (c *DwsClient) run(ctx context.Context, args ...string) ([]byte, error) {
	tctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	cmd := exec.CommandContext(tctx, c.Binary, args...)
	if c.ConfigDir != "" {
		cmd.Env = append(cmd.Environ(), "DWS_CONFIG_DIR="+c.ConfigDir)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("dws %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// DedupeIngester merges messages from Push (Stream bot @callback) and Pull (dws poll) by (conv, msgID).
type DedupeIngester struct {
	mu   sync.Mutex
	seen map[string]channel.InboundMessage
}

func NewDedupeIngester() *DedupeIngester {
	return &DedupeIngester{seen: make(map[string]channel.InboundMessage)}
}

// Ingest returns true if this is a newly seen message; if already seen from the other source, merges MentionsBot and returns false.
func (d *DedupeIngester) Ingest(msg channel.InboundMessage) (isNew bool, merged channel.InboundMessage) {
	d.mu.Lock()
	defer d.mu.Unlock()
	key := msg.ConvPlatformID + "::" + msg.PlatformMsgID
	if prev, exists := d.seen[key]; exists {
		if msg.MentionsBot {
			prev.MentionsBot = true
		}
		if prev.Text == "" && msg.Text != "" {
			prev.Text = msg.Text
		}
		if prev.ReplyToMsgID == "" && msg.ReplyToMsgID != "" {
			prev.ReplyToMsgID = msg.ReplyToMsgID
		}
		d.seen[key] = prev
		return false, prev
	}
	d.seen[key] = msg
	return true, msg
}
