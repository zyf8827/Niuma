package dingtalk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"niuma/internal/channel"
	"niuma/internal/domain"
)

var ErrAuthExpired = errors.New("dws assistant auth expired or unauthenticated")

var ErrDwsRateLimited = errors.New("dws group polling rate limited")

// DwsClient invokes the official DingTalk Workspace CLI (`dws`) with an isolated assistant config dir
// to pull full group chat history (D08), list joined groups, send fallback messages, and read DingTalk docs.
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

type DwsGroup struct {
	ConversationID string `json:"conversation_id"`
	Name           string `json:"name"`
	Owner          string `json:"owner,omitempty"`
	MemberCount    int    `json:"member_count,omitempty"`
	Type           string `json:"type,omitempty"`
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
	var parsed struct {
		Authenticated *bool `json:"authenticated"`
	}
	if json.Unmarshal(out, &parsed) == nil && parsed.Authenticated != nil {
		if !*parsed.Authenticated {
			return ErrAuthExpired
		}
		return nil
	}
	if strings.Contains(strings.ToLower(string(out)), `"authenticated":false`) {
		return ErrAuthExpired
	}
	return nil
}

// ListGroups returns DingTalk groups joined by the currently authenticated dws assistant account.
func (c *DwsClient) ListGroups(ctx context.Context) ([]DwsGroup, error) {
	out, err := c.run(ctx, "chat", "+my-groups", "--format", "json", "--page-all", "--page-delay", "100")
	if err != nil {
		return nil, err
	}
	rawList := extractJSONObjectList(out, "groups", "items", "conversations", "data")
	if rawList == nil {
		return nil, errors.New("unexpected dws group list response")
	}
	groups := make([]DwsGroup, 0, len(rawList))
	for _, m := range rawList {
		convID := firstStringField(m, "openConversationId", "open_conversation_id", "conversationId", "conversation_id", "id")
		if convID == "" {
			continue
		}
		name := firstStringField(m, "name", "title", "groupName", "group_name")
		if name == "" {
			name = convID
		}
		groups = append(groups, DwsGroup{
			ConversationID: convID,
			Name:           name,
			Owner:          firstStringField(m, "owner", "ownerName", "owner_name"),
			MemberCount:    intField(m, "memberCount", "member_count"),
			Type:           firstStringField(m, "type", "groupType", "group_type", "conversationType"),
		})
	}
	return groups, nil
}

// SendGroupMessage sends a message into a DingTalk group via `dws chat message send`.
func (c *DwsClient) SendGroupMessage(ctx context.Context, convID, title, content string) (string, error) {
	args := []string{"chat", "message", "send", "--conversation-id", convID, "--content", content, "--format", "json"}
	if strings.TrimSpace(title) != "" {
		args = append(args, "--title", strings.TrimSpace(title))
	}
	out, err := c.run(ctx, args...)
	if err != nil {
		return "", err
	}
	var parsed map[string]any
	if json.Unmarshal(out, &parsed) == nil {
		if id := firstStringField(parsed, "openMessageId", "messageId", "openTaskId", "id"); id != "" {
			return id, nil
		}
	}
	return domain.NewID("dwsmsg"), nil
}

func (c *DwsClient) ListGroupMessages(ctx context.Context, groupID string, limit int) ([]channel.InboundMessage, error) {
	if limit <= 0 {
		limit = 50
	}
	out, err := c.run(ctx, "chat", "message", "list", "--conversation-id", groupID, "--limit", fmt.Sprintf("%d", limit), "--format", "json")
	if err != nil {
		return nil, err
	}
	if dwsRateLimited(out) {
		return nil, ErrDwsRateLimited
	}
	rawList := extractJSONObjectList(out, "messages", "items", "data")
	if rawList == nil {
		return nil, fmt.Errorf("parse dws messages: unexpected payload")
	}

	msgs := make([]channel.InboundMessage, 0, len(rawList))
	for _, m := range rawList {
		msgID := firstStringField(m, "messageId", "openMessageId", "msgId", "msg_id", "id")
		if msgID == "" {
			continue
		}
		senderID := firstStringField(m, "senderStaffId", "senderId", "senderOpenDingTalkId", "sender_id")
		senderName := firstStringField(m, "senderNick", "senderName", "sender_name", "sender")
		if sender, ok := m["sender"].(map[string]any); ok {
			if senderID == "" {
				senderID = firstStringField(sender, "staffId", "userId", "openDingTalkId", "id")
			}
			if senderName == "" {
				senderName = firstStringField(sender, "nick", "name", "displayName")
			}
		}

		replyTo := firstStringField(m, "replyToMsgId", "reply_to_msg_id")
		if replyTo == "" {
			if quoted, ok := m["quotedMessage"].(map[string]any); ok {
				replyTo = firstStringField(quoted, "messageId", "openMessageId", "msgId")
			}
		}

		kind := firstStringField(m, "msgType", "msg_type", "type")
		if kind == "" {
			kind = "text"
		}
		text := firstStringField(m, "text", "content")
		if text == "" {
			if contentMap, ok := m["content"].(map[string]any); ok {
				text = firstStringField(contentMap, "text", "content")
			}
		}

		sentAt := parseDwsTimestamp(m, "createTime", "createdAt", "created_at", "sentAt")
		mentionsBot := boolField(m, "mentionsBot", "isInAtList")
		isBot := strings.EqualFold(firstStringField(m, "sendType", "send_type"), "robot")
		atts := parseDwsResourceRefs(m, kind)
		if (kind == "" || kind == "text") && len(atts) > 0 {
			kind = atts[0].Kind
		}

		msgs = append(msgs, channel.InboundMessage{
			Channel:        "dingtalk",
			ConvPlatformID: groupID,
			ConvType:       channel.ConvGroup,
			PlatformMsgID:  msgID,
			SenderID:       senderID,
			SenderName:     senderName,
			SentAt:         sentAt,
			Kind:           kind,
			Text:           text,
			MentionsBot:    mentionsBot,
			IsBot:          isBot,
			ReplyToMsgID:   replyTo,
			Source:         channel.SourcePull,
			Attachments:    atts,
		})
	}
	return msgs, nil
}

func parseDwsResourceRefs(m map[string]any, defaultKind string) []channel.InboundAttachment {
	rawRefs, ok := m["resourceRefs"].([]any)
	if !ok || len(rawRefs) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []channel.InboundAttachment
	for _, item := range rawRefs {
		ref, ok := item.(map[string]any)
		if !ok {
			continue
		}
		resID := firstStringField(ref, "resourceId", "mediaId", "fileId")
		if resID == "" || seen[resID] {
			continue
		}
		seen[resID] = true
		resType := firstStringField(ref, "resourceIdType", "type")
		if resType == "" {
			resType = "mediaId"
		}
		kind := strings.ToLower(firstStringField(ref, "contentType", "kind"))
		if kind == "" || kind == "mediaid" {
			kind = strings.ToLower(defaultKind)
		}
		if kind == "" || kind == "text" {
			kind = "file"
		}
		if kind == "image" {
			kind = "picture"
		}
		out = append(out, channel.InboundAttachment{
			Kind:         kind,
			FileName:     firstStringField(ref, "fileName", "name"),
			ResourceID:   resID,
			ResourceType: resType,
		})
	}
	return out
}

// DownloadMessageResource downloads a DingTalk chat resource (image/video/audio/file) into destDir via dws.
func (c *DwsClient) DownloadMessageResource(ctx context.Context, convID, msgID, resourceID, resourceType, destDir string) (string, error) {
	if strings.TrimSpace(resourceID) == "" {
		return "", errors.New("resource_id is required")
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", err
	}
	if strings.TrimSpace(resourceType) == "" {
		resourceType = "mediaId"
	}
	args := []string{
		"chat", "+messages-resource-download",
		"--resource-id", strings.TrimSpace(resourceID),
		"--type", strings.TrimSpace(resourceType),
		"--output", ".",
		"--overwrite",
		"--format", "json",
	}
	if strings.TrimSpace(msgID) != "" {
		args = append(args, "--message-id", strings.TrimSpace(msgID))
	}
	if strings.TrimSpace(convID) != "" {
		args = append(args, "--open-conversation-id", strings.TrimSpace(convID))
	}

	bin := c.Binary
	if bin == "" {
		bin = "dws"
	}
	runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.Dir = destDir
	env, err := dwsEnv(c.ConfigDir)
	if err != nil {
		return "", err
	}
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("dws download resource failed: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	var parsed map[string]any
	if json.Unmarshal(stdout.Bytes(), &parsed) == nil {
		name := firstStringField(parsed, "localPath", "path", "filePath", "savedPath", "outputPath", "file")
		if name == "" {
			if res, ok := parsed["result"].(map[string]any); ok {
				name = firstStringField(res, "localPath", "path", "filePath", "savedPath", "outputPath", "file")
			}
		}
		if name != "" {
			base := filepath.Base(name)
			_ = os.Chmod(filepath.Join(destDir, base), 0o644) // sandbox container runs as non-root 10001:10001
			return base, nil
		}
	}
	return "", nil
}

func extractJSONObjectList(raw []byte, wrapperKeys ...string) []map[string]any {
	var arr []map[string]any
	if json.Unmarshal(raw, &arr) == nil {
		return arr
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil {
		return nil
	}
	for _, k := range wrapperKeys {
		if list, ok := obj[k].([]any); ok {
			out := make([]map[string]any, 0, len(list))
			for _, item := range list {
				if m, ok := item.(map[string]any); ok {
					out = append(out, m)
				}
			}
			return out
		}
	}
	return nil
}

func intField(m map[string]any, keys ...string) int {
	for _, k := range keys {
		switch v := m[k].(type) {
		case float64:
			return int(v)
		case int:
			return v
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				return n
			}
		}
	}
	return 0
}

func parseDwsTimestamp(m map[string]any, keys ...string) time.Time {
	for _, k := range keys {
		switch v := m[k].(type) {
		case float64:
			ms := int64(v)
			if ms > 0 && ms < 1_000_000_000_000 {
				ms *= 1000
			}
			if ms > 0 {
				return time.UnixMilli(ms).UTC()
			}
		case string:
			s := strings.TrimSpace(v)
			if s == "" {
				continue
			}
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				return t.UTC()
			}
			if ms, err := strconv.ParseInt(s, 10, 64); err == nil && ms > 0 {
				if ms < 1_000_000_000_000 {
					ms *= 1000
				}
				return time.UnixMilli(ms).UTC()
			}
		}
	}
	return time.Now().UTC()
}

func dwsRateLimited(raw []byte) bool {
	type failure struct {
		Reason     string `json:"reason"`
		StatusCode int    `json:"status_code"`
	}
	var response struct {
		failure
		Error failure `json:"error"`
	}
	return json.Unmarshal(raw, &response) == nil &&
		(response.Reason == "rate_limited" || response.StatusCode == 429 ||
			response.Error.Reason == "rate_limited" || response.Error.StatusCode == 429)
}

// dwsEnv selects the assistant configuration. The CLI resolves its own credential storage.
func dwsEnv(configDir string) ([]string, error) {
	env := dwsAuditOff(os.Environ())
	if configDir == "" {
		return env, nil
	}
	dir, err := filepath.Abs(configDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return append(env, "DWS_CONFIG_DIR="+dir), nil
}

// dwsAuditOff turns off the CLI's own audit log unless the operator set DWS_AUDIT in the process
// environment. Polling makes dws write one record per returned message, close to 90 MB a day for a
// few groups, and nothing in NiuMa reads the log. dws accepts 0, false and off as disabling values.
func dwsAuditOff(env []string) []string {
	if strings.TrimSpace(os.Getenv("DWS_AUDIT")) != "" {
		return env
	}
	return append(env, "DWS_AUDIT=off")
}

func (c *DwsClient) run(ctx context.Context, args ...string) ([]byte, error) {
	tctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	cmd := exec.CommandContext(tctx, c.Binary, args...)
	env, err := dwsEnv(c.ConfigDir)
	if err != nil {
		return nil, err
	}
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if dwsRateLimited(stdout.Bytes()) || dwsRateLimited(stderr.Bytes()) || strings.Contains(strings.ToLower(stderr.String()), "http 429") {
			return stdout.Bytes(), ErrDwsRateLimited
		}
		return stdout.Bytes(), fmt.Errorf("dws %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}
