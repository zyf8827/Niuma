package conversation

import (
	"testing"
	"time"

	"niuma/internal/domain"
)

func TestCorrelator_Rules(t *testing.T) {
	now := time.Now()
	c1 := Candidate{
		TicketID:          "t1",
		TicketNumber:      "ERP-102",
		Status:            domain.TicketStatusWaitingInfo,
		ReporterID:        "u1",
		LastSenderMsgAt:   map[string]time.Time{"u1": now.Add(-5 * time.Minute)},
		WaitingInfoAsked:  ptrTime(now.Add(-4 * time.Minute)),
		WaitingInfoTarget: "u1",
		LinkedMsgIDs:      map[string]bool{"m_orig": true},
	}
	c2 := Candidate{
		TicketID:        "t2",
		TicketNumber:    "ERP-105",
		Status:          domain.TicketStatusInvestigating,
		ReporterID:      "u2",
		LastSenderMsgAt: map[string]time.Time{"u2": now.Add(-2 * time.Minute)},
	}

	// Explicit ticket number attaches directly
	d := Evaluate(MessageInput{SenderID: "u3", Text: "补充一下 ERP-105 的日志", SentAt: now}, []Candidate{c1, c2}, Config{})
	if d.Action != "attach" || d.Best.TicketNumber != "ERP-105" {
		t.Fatalf("expected attach to ERP-105, got %+v", d)
	}

	// Replying to waiting_info by same sender attaches directly (S3 + S4 >= 0.8)
	d = Evaluate(MessageInput{SenderID: "u1", Text: "这是刚才的截图", SentAt: now}, []Candidate{c1, c2}, Config{})
	if d.Action != "attach" || d.Best.TicketNumber != "ERP-102" {
		t.Fatalf("expected attach to ERP-102, got %+v", d)
	}

	// Unrelated sender with no signal stays unattributed
	d = Evaluate(MessageInput{SenderID: "u9", Text: "中午吃啥", SentAt: now}, []Candidate{c1, c2}, Config{})
	if d.Action != "unattributed" {
		t.Fatalf("expected unattributed, got %+v", d)
	}

	// Explicit new ticket intent overrides S3+S4 heuristics unless a ticket number or reply-to is present
	d = Evaluate(MessageInput{SenderID: "u1", Text: "新工单：石家庄客户的2台电脑屏幕不亮", SentAt: now}, []Candidate{c1, c2}, Config{})
	if d.Action != "unattributed" {
		t.Fatalf("expected unattributed for explicit new ticket intent, got %+v", d)
	}

	// Bare attachment without text or reply-to must downgrade from attach to llm_judge
	d = Evaluate(MessageInput{SenderID: "u1", Text: "", SentAt: now, IsAttachment: true}, []Candidate{c1, c2}, Config{})
	if d.Action != "llm_judge" {
		t.Fatalf("expected llm_judge for bare attachment, got %+v", d)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }
