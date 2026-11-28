package domain

import "time"

type TicketDuplicate struct {
	Request        *RequestKey `json:"-"`
	TicketID       string      `json:"ticket_id"`
	TargetID       string      `json:"target_id"`
	TargetRevision int64       `json:"target_revision"`
	Reason         string      `json:"reason"`
	Evidence       []Evidence  `json:"evidence"`
	State          string      `json:"state"`
	Actor          string      `json:"actor"`
	UpdatedAt      time.Time   `json:"updated_at"`
}
