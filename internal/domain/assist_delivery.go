package domain

import "time"

// TechAssistTarget is persisted with project settings. HTTP responses must use a redacted copy.
type TechAssistTarget struct {
	ID              string `json:"id,omitempty"`
	Type            string `json:"type"`
	Address         string `json:"address,omitempty"`
	UserID          string `json:"user_id,omitempty"`
	WebhookURL      string `json:"webhook_url,omitempty"`
	SignSecret      string `json:"sign_secret,omitempty"`
	Keyword         string `json:"keyword,omitempty"`
	HasWebhook      bool   `json:"has_webhook,omitempty"`
	HasSignSecret   bool   `json:"has_sign_secret,omitempty"`
	ClearWebhook    bool   `json:"clear_webhook,omitempty"`
	ClearSignSecret bool   `json:"clear_sign_secret,omitempty"`
}

type AssistDelivery struct {
	ID            string    `json:"id"`
	TicketID      string    `json:"-"`
	RequestID     string    `json:"request_id"`
	Round         string    `json:"round"`
	TargetID      string    `json:"-"`
	TargetVersion string    `json:"-"`
	Channel       string    `json:"channel"`
	State         string    `json:"state"`
	Attempts      int       `json:"attempts"`
	NextAt        time.Time `json:"-"`
	LeaseToken    string    `json:"-"`
	LeaseUntil    time.Time `json:"-"`
	LastError     string    `json:"last_error_code,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
}
