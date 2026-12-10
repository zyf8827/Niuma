package domain

import (
	"encoding/json"
	"time"
)

const (
	IMDingTalk = "dingtalk"
	IMFeishu   = "feishu"
	IMWeCom    = "wecom"
)

// IMAccount is a stable identity for a project-owned bot.
type IMAccount struct {
	Platform       string   `json:"platform"`
	CallbackToken  string   `json:"-"`
	CallbackAESKey string   `json:"-"`
	ID             string   `json:"id"`
	ProjectID      string   `json:"project_id"`
	Name           string   `json:"name"`
	Mode           string   `json:"mode"`
	AppKey         string   `json:"app_key"`
	AppSecret      string   `json:"-"`
	RobotCode      string   `json:"robot_code,omitempty"`
	Enabled        bool     `json:"enabled"`
	DwsGroupIDs    []string `json:"dws_group_ids"`
	PullContext    bool     `json:"pull_context"`
	Revision       int64    `json:"revision"`
}

const (
	IMContextOnly          = "context_only"
	IMPendingClarification = "pending_clarification"
)

type DwsReview struct {
	ID          string
	PreviousKey string
	Key         string
	// Payload promotes the message to the normal dispatch queue when present.
	Payload json.RawMessage
}

type IMInbound struct {
	ID           string
	DedupeKey    string
	GroupClaim   [4]string
	SessionKey   string
	Payload      json.RawMessage
	State        string
	Result       string
	NextAt       time.Time
	LeaseUntil   time.Time
	LeaseToken   string
	Attempts     int
	TicketID     string
	ReplyID      string
	DwsReviewKey string
}

type IMDelivery struct {
	ID               string    `json:"id"`
	ActionKey        string    `json:"-"`
	SessionKey       string    `json:"-"`
	ProjectID        string    `json:"project_id"`
	AccountID        string    `json:"account_id"`
	ConversationID   string    `json:"-"`
	ConversationType string    `json:"-"`
	ReporterID       string    `json:"-"`
	TicketID         string    `json:"ticket_id,omitempty"`
	Kind             string    `json:"kind"`
	Title            string    `json:"-"`
	Text             string    `json:"-"`
	Mentions         []string  `json:"-"`
	ManualActor      string    `json:"-"`
	State            string    `json:"state"`
	Receipt          string    `json:"-"`
	Result           string    `json:"result,omitempty"`
	NextAt           time.Time `json:"-"`
	LeaseUntil       time.Time `json:"-"`
	Attempts         int       `json:"-"`
}

func EventKey(parts ...string) string {
	raw, _ := json.Marshal(parts)
	return string(raw)
}

func IMSessionKey(projectID, accountID, kind, conversationID, reporterID string) string {
	if kind != "direct" {
		reporterID = ""
	}
	return EventKey(projectID, accountID, kind, conversationID, reporterID)
}

func IMPlatformName(platform string) string {
	switch platform {
	case IMDingTalk:
		return "钉钉"
	case IMFeishu:
		return "飞书"
	case IMWeCom:
		return "企业微信"
	case "web":
		return "Web"
	default:
		return "IM"
	}
}

func (t Ticket) SourcePlatform() string {
	if t.SourceChannel != "" {
		return t.SourceChannel
	}
	return "web"
}

func (t Ticket) SourceLabel() string {
	platform := t.SourcePlatform()
	name := IMPlatformName(platform)
	if platform == "web" {
		return name
	}
	if t.ConversationType == "direct" {
		return name + "单聊"
	}
	if t.ConversationType == "group" {
		return name + "群聊"
	}
	return name
}

// IMDeliveryConfirmation relates a platform acknowledgement to the originating ticket transition.
type IMDeliveryConfirmation struct {
	AccountID     string `json:"account_id"`
	MessageID     string `json:"message_id,omitempty"`
	StatusEventID string `json:"status_event_id,omitempty"`
}

const IMDeliveryConfirmedEvent = "im_delivery_confirmed"

// IMStatusEvent identifies the event that opened the current customer response window.
func IMStatusEvent(status TicketStatus, events []*TicketEvent) *TicketEvent {
	var latest *TicketEvent
	for _, event := range events {
		if event.Type != "status_changed" && event.Type != "agent_report" && event.Type != "conclusion_set" {
			continue
		}
		if latest == nil || event.CreatedAt.After(latest.CreatedAt) || event.CreatedAt.Equal(latest.CreatedAt) && event.ID > latest.ID {
			latest = event
		}
	}
	if latest == nil || latest.Actor != "agent:ticket" {
		return nil
	}
	switch status {
	case TicketStatusWaitingInfo:
		if latest.Type == "agent_report" {
			return latest
		}
	case TicketStatusAnswered, TicketStatusConfirmedIssue:
		if latest.Type == "conclusion_set" {
			return latest
		}
	}
	return nil
}

func IMStatusSentAt(t *Ticket, events []*TicketEvent) time.Time {
	active := IMStatusEvent(t.Status, events)
	if active == nil || t.SourceAccountID == "" {
		return time.Time{}
	}
	var first time.Time
	for _, event := range events {
		if event.Type != IMDeliveryConfirmedEvent {
			continue
		}
		var confirmation IMDeliveryConfirmation
		if json.Unmarshal(event.Payload, &confirmation) == nil && confirmation.AccountID == t.SourceAccountID &&
			confirmation.StatusEventID == active.ID && (first.IsZero() || event.CreatedAt.Before(first)) {
			first = event.CreatedAt
		}
	}
	return first
}
