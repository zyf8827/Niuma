package dispatcher

import (
	"time"

	"mendora/internal/channel"
)

// TrimWindow keeps messages inside the lookback age, then the newest maxN.
// A message with a zero timestamp is kept. maxAge <= 0 skips the time cut.
func TrimWindow(msgs []channel.InboundMessage, maxN int, maxAge time.Duration, now time.Time) []channel.InboundMessage {
	if maxAge > 0 {
		cutoff := now.Add(-maxAge)
		kept := make([]channel.InboundMessage, 0, len(msgs))
		for _, m := range msgs {
			if m.SentAt.IsZero() || !m.SentAt.Before(cutoff) {
				kept = append(kept, m)
			}
		}
		msgs = kept
	}
	if maxN > 0 && len(msgs) > maxN {
		msgs = msgs[len(msgs)-maxN:]
	}
	return msgs
}
