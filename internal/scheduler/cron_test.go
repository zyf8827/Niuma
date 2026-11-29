package scheduler

import (
	"testing"
	"time"
)

// The specs pin UTC so the assertions do not depend on the host's time zone.
const (
	dailyAtThree = "TZ=UTC 0 3 * * *"
	hourly       = "TZ=UTC 0 * * * *"
)

func TestCronTrack_FiresOncePerSlot(t *testing.T) {
	track := NewCronTrack()
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	slot := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)

	next, ok := track.Next("erp", dailyAtThree, start)
	if !ok || !next.Equal(slot) {
		t.Fatalf("expected first slot %v, got %v ok=%v", slot, next, ok)
	}
	if track.Due("erp", dailyAtThree, slot.Add(-time.Second)) {
		t.Fatalf("reflection fell due before its slot")
	}
	if !track.Due("erp", dailyAtThree, slot) {
		t.Fatalf("slot %v did not fall due", slot)
	}
	if track.Due("erp", dailyAtThree, slot.Add(30*time.Second)) {
		t.Fatalf("slot fired twice")
	}
	if next, ok = track.Next("erp", dailyAtThree, slot.Add(30*time.Second)); !ok || !next.Equal(slot.Add(24*time.Hour)) {
		t.Fatalf("expected the next day's slot, got %v ok=%v", next, ok)
	}
}

func TestCronTrack_SkipsSlotsThatPassedWhileUnscheduled(t *testing.T) {
	// A spec change, a Forget and a later first lookup all schedule from now instead of catching up.
	track := NewCronTrack()
	noon := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	if next, ok := track.Next("erp", dailyAtThree, noon); !ok || !next.Equal(noon.Add(15*time.Hour)) {
		t.Fatalf("expected the 03:00 slot, got %v ok=%v", next, ok)
	}
	if next, ok := track.Next("erp", hourly, noon); !ok || !next.Equal(noon.Add(time.Hour)) {
		t.Fatalf("changed spec was not rescheduled from now: %v ok=%v", next, ok)
	}
	track.Forget("erp")
	if track.Due("erp", hourly, noon.Add(2*time.Hour)) {
		t.Fatalf("caught up on a slot that passed while the key was unscheduled")
	}
	if track.Due("tj", hourly, noon.Add(2*time.Hour)) {
		t.Fatalf("first lookup caught up on a slot that had already passed")
	}
	if !track.Due("tj", hourly, noon.Add(3*time.Hour)) {
		t.Fatalf("slot scheduled by the first lookup did not fall due")
	}
}

func TestCronTrack_UnparsableSpecNeverFallsDue(t *testing.T) {
	track := NewCronTrack()
	noon := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	if next, ok := track.Next("erp", "every day at three", noon); ok {
		t.Fatalf("unparsable spec reported a next run: %v", next)
	}
	if track.Due("erp", "every day at three", noon.Add(7*24*time.Hour)) {
		t.Fatalf("unparsable spec fell due")
	}
	if next, ok := track.Next("erp", dailyAtThree, noon); !ok || !next.Equal(noon.Add(15*time.Hour)) {
		t.Fatalf("corrected spec was not scheduled: %v ok=%v", next, ok)
	}
}

func TestCronTrack_PlainSpecFollowsServerZone(t *testing.T) {
	// Pin the server zone to +08:00 instead of trusting the host's.
	serverZone := time.FixedZone("Server", 8*3600)
	defer func(prev *time.Location) { time.Local = prev }(time.Local)
	time.Local = serverZone
	track := NewCronTrack()
	// The caller's clock is UTC: 04:00 UTC is already noon on the server.
	noonUtc := time.Date(2026, 11, 29, 4, 0, 0, 0, time.UTC)

	next, ok := track.Next("erp", "0 3 * * *", noonUtc)
	if want := time.Date(2026, 11, 30, 3, 0, 0, 0, serverZone); !ok || !next.Equal(want) {
		t.Fatalf("expected the 03:00 server-time slot %v, got %v ok=%v", want, next, ok)
	}
	// From server noon it is 14 hours to 02:00 the next day and 15 to the 03:00 slot.
	if track.Due("erp", "0 3 * * *", noonUtc.Add(14*time.Hour)) {
		t.Fatalf("fell due at 02:00 server time")
	}
	if !track.Due("erp", "0 3 * * *", noonUtc.Add(15*time.Hour)) {
		t.Fatalf("did not fall due at 03:00 server time")
	}
}
