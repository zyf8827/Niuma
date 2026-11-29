package scheduler

import (
	"sync"
	"time"

	"github.com/robfig/cron/v3"
)

// CronTrack remembers when each key's cron slot next falls due so a periodic tick can drain the
// slots that came due. A spec without a TZ= prefix is read in the server's zone. State is in
// memory: after a restart, or when a key's spec changes, the slot is rebuilt from that moment
// and nothing is caught up.
type CronTrack struct {
	mu    sync.Mutex
	slots map[string]cronSlot
}

type cronSlot struct {
	spec  string
	sched cron.Schedule // nil while the spec does not parse; such a slot never falls due
	next  time.Time
}

func NewCronTrack() *CronTrack {
	return &CronTrack{slots: map[string]cronSlot{}}
}

// Due reports whether key's slot fell due at or before now. A due slot is advanced to the one
// following before returning, so each slot is reported once.
func (t *CronTrack) Due(key, spec string, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	slot, ok := t.slot(key, spec, now)
	if !ok || now.Before(slot.next) {
		return false
	}
	slot.next = nextRun(slot.sched, now)
	t.slots[key] = slot
	return true
}

// Next is when key's slot next falls due; ok is false while the spec does not parse.
func (t *CronTrack) Next(key, spec string, now time.Time) (time.Time, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	slot, ok := t.slot(key, spec, now)
	return slot.next, ok
}

// Forget drops key's slot. Registering the key again waits for its next slot instead of firing
// for time that passed while it was unscheduled.
func (t *CronTrack) Forget(key string) {
	t.mu.Lock()
	delete(t.slots, key)
	t.mu.Unlock()
}

// slot returns key's slot, rebuilding it from spec when it is missing or was built from another spec.
func (t *CronTrack) slot(key, spec string, now time.Time) (cronSlot, bool) {
	slot, seen := t.slots[key]
	if !seen || slot.spec != spec {
		sched, err := cron.ParseStandard(spec)
		slot = cronSlot{spec: spec, sched: sched}
		if err == nil {
			slot.next = nextRun(sched, now)
		}
		t.slots[key] = slot
	}
	return slot, slot.sched != nil
}

// nextRun is the first slot of sched after now. A spec without a TZ= prefix is read in the
// server's zone whatever zone now arrives in: the library would otherwise borrow now's zone.
func nextRun(sched cron.Schedule, now time.Time) time.Time {
	if spec, ok := sched.(*cron.SpecSchedule); ok && spec.Location == time.Local {
		now = now.In(time.Local)
	}
	return sched.Next(now)
}
