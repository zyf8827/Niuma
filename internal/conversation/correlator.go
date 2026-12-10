package conversation

import (
	"math"
	"regexp"
	"sort"
	"strings"
	"time"

	"niuma/internal/domain"
)

type Candidate struct {
	TicketID             string
	TicketNumber         string
	Status               domain.TicketStatus
	ReporterID           string
	ParticipantIDs       map[string]bool
	AssigneePlatform     string
	LastSenderMsgAt      map[string]time.Time
	LastGroupActivityAt  time.Time
	WaitingInfoAsked     *time.Time
	WaitingInfoTarget    string
	WaitingInfoQuestions []string
	LinkedMsgIDs         map[string]bool
}

type MessageInput struct {
	PlatformMsgID string
	SenderID      string
	Text          string
	ReplyToMsgID  string
	SentAt        time.Time
	IsAttachment  bool
	IsStaff       bool
}

type Config struct {
	AffinityWindow time.Duration
	AnswerWindow   time.Duration
	// AttachMinScore is the high-confidence bar for a silent attach. 0 uses 0.80.
	AttachMinScore float64
}

type Score struct {
	TicketID     string
	TicketNumber string
	Score        float64
	Signals      []string
}

type Decision struct {
	Action     string // attach | llm_judge | unattributed
	Best       *Score
	Candidates []Score
}

var ticketNumRe = regexp.MustCompile(`\b[A-Z0-9][A-Z0-9_-]*-\d+\b`)

var explicitNewTicketPhrases = []string{
	"新工单",
	"新建工单",
	"开个新工单",
	"开新工单",
	"新问题",
	"另一个问题",
	"另外一个问题",
	"报个新问题",
	"另开一单",
	"提个新问题",
}

// HasExplicitNewTicketIntent reports whether the message explicitly asks to open a new ticket or issue.
func HasExplicitNewTicketIntent(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	for _, phrase := range explicitNewTicketPhrases {
		if strings.Contains(trimmed, phrase) {
			return true
		}
	}
	return false
}

func MentionedTicketNumbers(text string) []string {
	return ticketNumRe.FindAllString(strings.ToUpper(text), -1)
}

// Evaluate scores an inbound message against open ticket candidates (03-spec §6).
func Evaluate(msg MessageInput, candidates []Candidate, cfg Config) Decision {
	if cfg.AffinityWindow <= 0 {
		cfg.AffinityWindow = 30 * time.Minute
	}
	if cfg.AnswerWindow <= 0 {
		cfg.AnswerWindow = 2 * time.Hour
	}
	if cfg.AttachMinScore <= 0 {
		cfg.AttachMinScore = 0.80
	}

	explicit := make(map[string]bool)
	for _, m := range MentionedTicketNumbers(msg.Text) {
		explicit[m] = true
	}
	if len(explicit) == 0 && strings.TrimSpace(msg.ReplyToMsgID) == "" && HasExplicitNewTicketIntent(msg.Text) {
		return Decision{Action: "unattributed"}
	}

	// Count how many candidates this sender recently interacted with (for N1 ambiguity penalty).
	senderActiveCount := 0
	for _, c := range candidates {
		if ts, ok := c.LastSenderMsgAt[msg.SenderID]; ok && msg.SentAt.Sub(ts) <= cfg.AffinityWindow {
			senderActiveCount++
		}
	}

	var scores []Score
	for _, c := range candidates {
		var s float64
		var sigs []string

		if explicit[strings.ToUpper(c.TicketNumber)] {
			s = 1.0
			sigs = append(sigs, "S1:explicit_number")
		} else {
			if msg.ReplyToMsgID != "" && c.LinkedMsgIDs[msg.ReplyToMsgID] {
				s += 0.95
				sigs = append(sigs, "S2:reply_to")
			}
			if c.Status == domain.TicketStatusWaitingInfo && c.WaitingInfoAsked != nil &&
				c.WaitingInfoTarget == msg.SenderID &&
				msg.SentAt.Sub(*c.WaitingInfoAsked) >= 0 && msg.SentAt.Sub(*c.WaitingInfoAsked) <= cfg.AnswerWindow {
				s += 0.60
				sigs = append(sigs, "S3:answer_followup")
			}
			if ts, ok := c.LastSenderMsgAt[msg.SenderID]; ok {
				dt := msg.SentAt.Sub(ts)
				if dt >= 0 && dt <= cfg.AffinityWindow {
					ratio := 1.0 - (float64(dt) / float64(cfg.AffinityWindow))
					s += 0.50 * math.Max(0.2, ratio)
					sigs = append(sigs, "S4:same_sender_window")
				}
			}
			if msg.IsStaff && c.Status == domain.TicketStatusHumanHandling && c.AssigneePlatform == msg.SenderID {
				s += 0.60
				sigs = append(sigs, "S7:assigned_staff")
			}
			if senderActiveCount > 1 {
				s -= 0.20
				sigs = append(sigs, "N1:multi_candidate_penalty")
			}
		}

		if s > 1.0 {
			s = 1.0
		}
		if s < 0 {
			s = 0
		}
		scores = append(scores, Score{
			TicketID:     c.TicketID,
			TicketNumber: c.TicketNumber,
			Score:        math.Round(s*100) / 100,
			Signals:      sigs,
		})
	}

	sort.Slice(scores, func(i, j int) bool { return scores[i].Score > scores[j].Score })
	if len(scores) == 0 || scores[0].Score < 0.40 {
		return Decision{Action: "unattributed", Candidates: scores}
	}
	lead := scores[0].Score
	if len(scores) > 1 {
		lead = scores[0].Score - scores[1].Score
	}
	best := scores[0]
	if msg.IsAttachment && strings.TrimSpace(msg.Text) == "" && strings.TrimSpace(msg.ReplyToMsgID) == "" {
		// Bare attachments without text or reply context must not hard-lock an existing ticket;
		// hand them to the Dispatcher to attach, clarify, or wait for follow-up.
		return Decision{Action: "llm_judge", Best: &best, Candidates: scores}
	}
	if best.Score >= cfg.AttachMinScore && lead >= 0.20 {
		return Decision{Action: "attach", Best: &best, Candidates: scores}
	}
	return Decision{Action: "llm_judge", Best: &best, Candidates: scores}
}
