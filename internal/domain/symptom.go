package domain

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

// Symptom is the public problem description. Version 0 means no row yet.
// It is independent of Ticket.Revision so a background edit does not cancel an investigation.
type Symptom struct {
	TicketID    string    `json:"ticket_id"`
	Text        string    `json:"text"`
	Version     int64     `json:"version"`
	UpdatedAt   time.Time `json:"updated_at"`
	LastEventID string    `json:"last_event_id,omitempty"`
}

// SymptomInput is one source event waiting to be folded into the symptom.
type SymptomInput struct {
	TicketID      string
	SourceEventID string
	State         string
	RetryAt       time.Time
	LeaseToken    string
	LeaseUntil    time.Time
}

// SymptomBatch is the pending sources of one ticket claimed by one worker.
type SymptomBatch struct {
	TicketID   string
	Text       string
	Version    int64
	EventIDs   []string
	Materials  []SymptomMaterial
	LeaseToken string
}

// SymptomMaterial is the original text of one source event. Dispatcher summaries are not included.
type SymptomMaterial struct {
	EventID string `json:"event_id"`
	Text    string `json:"text"`
}

// SymptomRevision is one keep-or-revise commit. An empty LeaseToken is a human edit.
type SymptomRevision struct {
	TicketID        string
	ExpectedVersion int64
	Decision        string
	Text            string
	Reason          string
	SourceEventIDs  []string
	ChangeSources   []string
	Actor           string
	LeaseToken      string
	Request         *RequestKey
}

// FindingProposal is the internal technical finding queued for a public rewrite.
type FindingProposal struct {
	ExpectedRevision  *int64
	TicketID          string
	ProposalID        string
	Finding           string
	Evidence          []Evidence
	SupersedesEventID string
	Actor             string
	CreatedAt         time.Time
}

// FindingClaim is one publication waiting for a public rewrite.
type FindingClaim struct {
	ProposalID        string
	TicketID          string
	Finding           string
	Evidence          []Evidence
	SupersedesEventID string
	ProposedAt        time.Time
	LeaseToken        string
}

// FindingFinish publishes or stops one proposal. The lease token must still own it.
type FindingFinish struct {
	ProposalID string
	LeaseToken string
	PublicText string
	Actor      string
	Stop       bool
}

// HumanFinding is a technician-authored public finding.
type HumanFinding struct {
	TicketID          string
	PublicText        string
	Evidence          []Evidence
	SupersedesEventID string
	ExpectedRevision  int64
	Actor             string
	Request           *RequestKey
}

// RequestKey is the idempotency identity of one ticket write.
type RequestKey struct {
	Actor           string
	Operation       string
	ClientRequestID string
	Hash            string
}

func (k RequestKey) Valid() bool {
	return k.ClientRequestID != "" && k.Actor != "" && k.Operation != "" && k.Hash != ""
}

// IsSymptomSource reports whether a timeline event can revise the public symptom.
func IsSymptomSource(eventType string) bool {
	switch eventType {
	case "im_message", "supplement_received", "web_question", "tech_assist_replied":
		return true
	default:
		return false
	}
}

// SourceKey builds a stable dedupe key. An empty id means the event is not deduped by key.
func SourceKey(kind, id string) string {
	kind = strings.TrimSpace(kind)
	id = strings.TrimSpace(id)
	if kind == "" || id == "" {
		return ""
	}
	return kind + ":" + id
}

// IMSourceKey dedupes one inbound by conversation and platform message id.
// Messages without a platform id are not hashed, so two people saying the same words both remain.
func IMSourceKey(conversationID, platformMsgID string) string {
	platformMsgID = strings.TrimSpace(platformMsgID)
	if platformMsgID == "" {
		return ""
	}
	conversationID = strings.TrimSpace(conversationID)
	if conversationID == "" {
		conversationID = "-"
	}
	return SourceKey("im", conversationID+":"+platformMsgID)
}

// EventMaterialText returns the inbound original, not a dispatcher summary.
func EventMaterialText(ev *TicketEvent) string {
	if ev == nil || len(ev.Payload) == 0 {
		return ""
	}
	var payload struct {
		Text      string `json:"text"`
		ContentMD string `json:"content_md"`
	}
	if json.Unmarshal(ev.Payload, &payload) != nil {
		return ""
	}
	if text := strings.TrimSpace(payload.Text); text != "" {
		return text
	}
	return strings.TrimSpace(payload.ContentMD)
}

var (
	contactPattern = regexp.MustCompile(`(?i)[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}|\b1[3-9]\d{9}\b`)
	secretPattern  = regexp.MustCompile(`(?i)\b(sk|api[_-]?key|token|password|secret)[=:]\S+|\b[0-9a-f]{32,}\b`)
	technicalLeak  = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(SELECT\s+.+\s+FROM|INSERT\s+INTO|UPDATE\s+\w+\s+SET)\b`),
		regexp.MustCompile(`(?i)(goroutine\s+\d+|NullPointerException|Traceback\s+\(most recent call last\)|at\s+[\w.$]+\([\w.]+:\d+\))`),
		regexp.MustCompile(`(?i)\b(src|internal|pkg|cmd)/[a-z0-9_./-]+\.(go|ts|tsx|py|java|js):\d+`),
	}
	guessPattern       = regexp.MustCompile(`可能|也许|应该是|估计|怀疑|建议|根因|催一下|怎么样了|好了吗|数据库问题|进度`)
	causePattern       = regexp.MustCompile(`可能是|也许是|应该是|估计是|怀疑|建议|根因|数据库问题|因为|由于|导致|解决方案|解决办法|修复方法|可以通过|请先|催一下|怎么样了|好了吗`)
	observationPattern = regexp.MustCompile(`可以|不能|无法|失败|成功|显示|报错|一直|卡住|正常|导出|打开|登录|版本`)
	operationWords     = []string{"导出", "登录", "打开", "下载", "上传", "支付", "查询", "保存", "提交"}
)

// CleanPublicText strips contacts and secrets. Technical fragments stay internal.
func CleanPublicText(raw string) (string, bool) {
	text := strings.Join(strings.Fields(contactPattern.ReplaceAllString(secretPattern.ReplaceAllString(raw, ""), "")), " ")
	if text == "" {
		return "", false
	}
	for _, re := range technicalLeak {
		if re.MatchString(text) {
			return "", false
		}
	}
	return text, true
}

func automaticGuess(text string) bool {
	return causePattern.MatchString(text) || (guessPattern.MatchString(text) && !observationPattern.MatchString(text))
}

// FirstSymptom picks a public first version. Unsafe or missing text falls back to a fixed sentence.
func FirstSymptom(modelText string, originals []string) string {
	if text, ok := CleanPublicText(modelText); ok && !automaticGuess(text) {
		return text
	}
	for _, raw := range originals {
		clip := []rune(strings.TrimSpace(raw))
		if len(clip) > 80 {
			clip = clip[:80]
		}
		if text, ok := CleanPublicText(string(clip)); ok && !automaticGuess(text) {
			return "提问人反馈" + text
		}
	}
	blob := strings.Join(originals, " ")
	for _, word := range operationWords {
		if strings.Contains(blob, word) {
			return "已收到关于" + word + "的异常反馈，具体表现待补充"
		}
	}
	return "已收到异常反馈，具体表现待补充"
}

// DecideSymptomRevision applies the keep/revise guard. Human edits may correct a guess.
// ok is false when a human text cannot be shown publicly.
func DecideSymptomRevision(current, proposed, decision string, human bool) (next string, revise bool, ok bool) {
	if human {
		cleaned, safe := CleanPublicText(proposed)
		if !safe || automaticGuess(cleaned) {
			return "", false, false
		}
		if normalizeSymptom(cleaned) == normalizeSymptom(current) {
			return current, false, true
		}
		return cleaned, true, true
	}
	if decision != "revise" {
		return current, false, true
	}
	cleaned, safe := CleanPublicText(proposed)
	if !safe || automaticGuess(cleaned) || normalizeSymptom(cleaned) == normalizeSymptom(current) {
		return current, false, true
	}
	return cleaned, true, true
}

func normalizeSymptom(text string) string {
	return strings.Join(strings.Fields(text), "")
}

// EvidenceCanSupportFinding reports whether one citation can stand alone.
// Media that only proves a file exists, and SQL that only names a source, cannot.
// EvidenceCanSupportHumanFinding includes attributed first-hand observations.
func EvidenceCanSupportHumanFinding(ev Evidence) bool {
	return EvidenceCanSupportFinding(ev) || (ev.Type == "reported_observation" && strings.TrimSpace(ev.Excerpt) != "" && strings.TrimSpace(ev.Source) != "")
}

func EvidenceCanSupportFinding(ev Evidence) bool {
	switch ev.Type {
	case "kb", "code", "log", "tech_assist":
		return strings.TrimSpace(ev.Excerpt) != ""
	default:
		return false
	}
}
