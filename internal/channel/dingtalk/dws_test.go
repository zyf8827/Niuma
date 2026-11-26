package dingtalk

import (
	"testing"
	"time"

	"mendora/internal/channel"
)

func TestDedupeIngester_MergesPushAndPull(t *testing.T) {
	ing := NewDedupeIngester()
	now := time.Now().UTC()

	// Pull sees message first (without MentionsBot flag)
	isNew, _ := ing.Ingest(channel.InboundMessage{
		ConvPlatformID: "cid_1",
		PlatformMsgID:  "msg_100",
		Text:           "@机器人 订单报错",
		SentAt:         now,
		Source:         channel.SourcePull,
	})
	if !isNew {
		t.Fatalf("expected first ingest to be new")
	}

	// Push arrives for same message with MentionsBot=true -> deduped & merged
	isNew, merged := ing.Ingest(channel.InboundMessage{
		ConvPlatformID: "cid_1",
		PlatformMsgID:  "msg_100",
		MentionsBot:    true,
		SentAt:         now,
		Source:         channel.SourcePush,
	})
	if isNew {
		t.Fatalf("expected duplicate push message to be deduplicated")
	}
	if !merged.MentionsBot || merged.Text != "@机器人 订单报错" {
		t.Fatalf("expected merged MentionsBot and text, got %+v", merged)
	}
}
