package dingtalk

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	debugRawMax = 32 << 10
	debugMask   = "••••••"
)

// DebugEntry is one bot callback kept for the in-process message debugger.
// Raw is redacted: sessionWebhook and other credentials never leave the process.
type DebugEntry struct {
	AccountID         string    `json:"account_id,omitempty"`
	ID                int64     `json:"id"`
	ReceivedAt        time.Time `json:"received_at"`
	Source            string    `json:"source"` // http | stream
	OK                bool      `json:"ok"`
	Error             string    `json:"error,omitempty"`
	Duplicate         bool      `json:"duplicate,omitempty"`
	MsgID             string    `json:"msg_id,omitempty"`
	MsgType           string    `json:"msg_type,omitempty"`
	ConversationID    string    `json:"conversation_id,omitempty"`
	ConversationType  string    `json:"conversation_type,omitempty"`
	ConversationTitle string    `json:"conversation_title,omitempty"`
	SenderID          string    `json:"sender_id,omitempty"`
	SenderName        string    `json:"sender_name,omitempty"`
	Text              string    `json:"text,omitempty"`
	MentionsBot       bool      `json:"mentions_bot"`
	Raw               string    `json:"raw"`
	RawTruncated      bool      `json:"raw_truncated,omitempty"`
}

// DebugLog is a process-local ring of recent bot callbacks. It is not persisted.
type debugBucket struct{ projectID, accountID string }

type DebugLog struct {
	mu      sync.Mutex
	cap     int
	next    int64
	buckets map[debugBucket][]DebugEntry
}

func NewDebugLog(capacity int) *DebugLog {
	if capacity <= 0 {
		capacity = 200
	}
	return &DebugLog{
		cap:     capacity,
		buckets: map[debugBucket][]DebugEntry{},
	}
}

func (l *DebugLog) Add(projectID string, e DebugEntry) {
	if l == nil {
		return
	}
	projectID = strings.TrimSpace(projectID)
	if projectID == "" || e.AccountID == "" {
		return
	}
	if e.ReceivedAt.IsZero() {
		e.ReceivedAt = time.Now().UTC()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	key := debugBucket{projectID, e.AccountID}
	l.next++
	e.ID = l.next
	if e.MsgID != "" {
		for _, prev := range l.buckets[key] {
			if prev.MsgID == e.MsgID && prev.AccountID == e.AccountID && prev.ConversationID == e.ConversationID {
				e.Duplicate = true
				break
			}
		}
	}
	bucket := append(l.buckets[key], e)
	if len(bucket) > l.cap {
		bucket = append([]DebugEntry(nil), bucket[len(bucket)-l.cap:]...)
	}
	l.buckets[key] = bucket
}

func (l *DebugLog) ListAccount(projectID, accountID string) []DebugEntry {
	items := []DebugEntry{}
	l.mu.Lock()
	defer l.mu.Unlock()
	items = append(items, l.buckets[debugBucket{projectID, accountID}]...)
	slices.Reverse(items)
	return items
}

func (l *DebugLog) LastAccountCallback(projectID, accountID string) *time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	items := l.buckets[debugBucket{projectID, accountID}]
	if len(items) == 0 {
		return nil
	}
	latest := items[len(items)-1].ReceivedAt
	return &latest
}

func (l *DebugLog) ClearAccount(projectID, accountID string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := debugBucket{projectID, accountID}
	n := len(l.buckets[key])
	delete(l.buckets, key)
	return n
}

var debugSensitiveQuery = regexp.MustCompile(`(?i)([?&](?:access_token|refresh_token|session|token|decode_key|decodeKey)=)[^&\s"']+`)

func redactText(s string) string {
	return debugSensitiveQuery.ReplaceAllString(s, "${1}"+debugMask)
}

func sensitiveDebugKey(k string) bool {
	n := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(k, "_", ""), "-", ""))
	switch n {
	case "sessionwebhook", "accesstoken", "refreshtoken", "appsecret", "clientsecret",
		"secret", "token", "password", "passwd", "authorization", "decodekey",
		"encodingaeskey", "apikey", "ticket", "downloadcode":
		return true
	default:
		return false
	}
}

func redactValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if sensitiveDebugKey(k) {
				if _, ok := val.(string); ok || val == nil {
					out[k] = debugMask
					continue
				}
			}
			out[k] = redactValue(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = redactValue(val)
		}
		return out
	case string:
		return redactText(t)
	default:
		return v
	}
}

// RedactCallbackRaw masks credentials in a bot callback body.
// The bool is true when raw was longer than the debug cap.
func RedactCallbackRaw(raw []byte) (string, bool) {
	truncated := false
	if len(raw) > debugRawMax {
		raw = raw[:debugRawMax]
		truncated = true
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return redactText(string(raw)), truncated
	}
	out, err := json.Marshal(redactValue(v))
	if err != nil {
		return redactText(string(raw)), truncated
	}
	return string(out), truncated
}
