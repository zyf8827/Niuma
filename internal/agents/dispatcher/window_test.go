package dispatcher

import (
	"testing"
	"time"

	"mendora/internal/channel"
)

func TestTrimWindow_DropsOldAndKeepsNewest(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	msgs := []channel.InboundMessage{
		{PlatformMsgID: "old", SentAt: now.Add(-3 * time.Hour), Text: "old"},
		{PlatformMsgID: "a", SentAt: now.Add(-20 * time.Minute), Text: "a"},
		{PlatformMsgID: "b", SentAt: now.Add(-10 * time.Minute), Text: "b"},
		{PlatformMsgID: "c", SentAt: now.Add(-1 * time.Minute), Text: "c"},
	}
	got := TrimWindow(msgs, 2, time.Hour, now)
	if len(got) != 2 || got[0].PlatformMsgID != "b" || got[1].PlatformMsgID != "c" {
		t.Fatalf("window = %+v", got)
	}
}
