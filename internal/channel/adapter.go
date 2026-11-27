package channel

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"mendora/internal/domain"
)

var (
	ErrHumanModeSilenced = errors.New("outbound blocked: ticket is in human handling mode (AI must remain silent)")
	ErrTechnicalLeakage  = errors.New("outbound blocked: IM reply must use non-technical language for end users")
)

type ConvType string

const (
	ConvGroup  ConvType = "group"
	ConvDirect ConvType = "direct"
)

type IngestSource string

const (
	SourcePush IngestSource = "push" // Bot Stream callback
	SourcePull IngestSource = "pull" // Assistant dws poll
)

type InboundAttachment struct {
	Kind         string `json:"kind,omitempty"` // picture | video | audio | file
	FileName     string `json:"file_name,omitempty"`
	ResourceID   string `json:"resource_id,omitempty"`   // dws mediaId / fileId
	ResourceType string `json:"resource_type,omitempty"` // mediaId | fileId | image | file
	DownloadCode string `json:"download_code,omitempty"` // DingTalk Stream/Webhook downloadCode
}

type InboundMessage struct {
	Channel        string
	ConvPlatformID string
	ConvType       ConvType
	PlatformMsgID  string
	SenderID       string
	SenderName     string
	SentAt         time.Time
	Kind           string
	Text           string
	MentionsBot    bool
	IsBot          bool
	ReplyToMsgID   string
	Source         IngestSource
	Attachments    []InboundAttachment
}

type Capabilities struct {
	SupportsCard       bool
	SupportsCardUpdate bool
	SupportsMention    bool
	SupportsPullSync   bool
}

type Sender interface {
	Capabilities() Capabilities
	SendText(ctx context.Context, convID, text string, mentionIDs []string) (string, error)
	SendMarkdown(ctx context.Context, convID, title, md string, mentionIDs []string) (string, error)
}

var technicalLeakPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(SELECT\s+.+\s+FROM|INSERT\s+INTO|UPDATE\s+\w+\s+SET)\b`),
	regexp.MustCompile(`(?i)(goroutine\s+\d+|NullPointerException|Traceback\s+\(most recent call last\)|at\s+[\w.$]+\([\w.]+:\d+\))`),
	regexp.MustCompile(`(?i)\b(src|internal|pkg|cmd)/[a-z0-9_./-]+\.(go|ts|tsx|py|java|js):\d+`),
}

// OutboundGuard enforces two hard rules on all AI-generated IM replies:
// 1. D35: Complete silence once a ticket is escalated or in human handling mode.
// 2. D34: Non-technical perspective (no stack traces, SQL, or source file:line references).
type OutboundGuard struct{}

func NewOutboundGuard() *OutboundGuard { return &OutboundGuard{} }

func (g *OutboundGuard) Check(ticket *domain.Ticket, content string, isHumanManualRelay bool) error {
	if isHumanManualRelay {
		return nil
	}
	if ticket != nil && (ticket.HandlingMode == domain.HandlingModeHuman ||
		ticket.Status == domain.TicketStatusEscalated ||
		ticket.Status == domain.TicketStatusHumanHandling) {
		return ErrHumanModeSilenced
	}
	trimmed := strings.TrimSpace(content)
	for _, re := range technicalLeakPatterns {
		if re.MatchString(trimmed) {
			return ErrTechnicalLeakage
		}
	}
	return nil
}
