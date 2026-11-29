package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"niuma/internal/domain"
	"niuma/internal/store"
	"niuma/internal/ticket"
)

type Job struct {
	Name     string
	Interval time.Duration
	Fn       func(ctx context.Context) error
}

type Scheduler struct {
	logger   *slog.Logger
	mu       sync.Mutex
	jobs     []Job
	nextRuns map[string]time.Time
	crons    *CronTrack
}

func New(logger *slog.Logger) *Scheduler {
	return &Scheduler{
		logger:   logger,
		nextRuns: map[string]time.Time{},
		crons:    NewCronTrack(),
	}
}

func (s *Scheduler) Add(name string, interval time.Duration, fn func(ctx context.Context) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs = append(s.jobs, Job{Name: name, Interval: interval, Fn: fn})
}

func (s *Scheduler) NextRun(name string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.nextRuns[name]
	return t, ok
}

func (s *Scheduler) setNextRun(name string, at time.Time) {
	s.mu.Lock()
	s.nextRuns[name] = at
	s.mu.Unlock()
}

// CronDue reports whether the cron slot of key fell due at or before now, advancing it; see CronTrack.Due.
func (s *Scheduler) CronDue(key, spec string, now time.Time) bool {
	return s.crons.Due(key, spec, now)
}

// NextCronRun is when the cron slot of key next falls due; false while spec does not parse.
func (s *Scheduler) NextCronRun(key, spec string, now time.Time) (time.Time, bool) {
	return s.crons.Next(key, spec, now)
}

// ForgetCron drops the cron slot of key so it is scheduled afresh from the next lookup.
func (s *Scheduler) ForgetCron(key string) {
	s.crons.Forget(key)
}

func (s *Scheduler) Start(ctx context.Context) <-chan struct{} {
	s.mu.Lock()
	jobs := append([]Job(nil), s.jobs...)
	s.mu.Unlock()

	var workers sync.WaitGroup
	for _, j := range jobs {
		job := j
		s.setNextRun(job.Name, time.Now().UTC().Add(job.Interval))
		workers.Go(func() {
			ticker := time.NewTicker(job.Interval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					s.setNextRun(job.Name, time.Now().UTC().Add(job.Interval))
					func() {
						defer func() {
							if r := recover(); r != nil && s.logger != nil {
								s.logger.Error("scheduler job panic", "job", job.Name, "panic", r)
							}
						}()
						if err := job.Fn(ctx); err != nil && s.logger != nil {
							s.logger.Warn("scheduler job error", "job", job.Name, "error", err)
						}
					}()
				}
			}
		})
	}
	done := make(chan struct{})
	go func() {
		workers.Wait()
		close(done)
	}()
	return done
}

// AutoCloseAnswered closes answered tickets past autoCloseAfter (skipping confirmed_issue tickets).
func AutoCloseAnswered(ctx context.Context, st store.Store, autoCloseAfter time.Duration, now time.Time) (int, error) {
	return AutoCloseAnsweredWithHook(ctx, st, autoCloseAfter, now, nil)
}

// AutoCloseAnsweredWithHook closes answered tickets past autoCloseAfter and optionally notifies onClosed per closed ticket.
func AutoCloseAnsweredWithHook(ctx context.Context, st store.Store, autoCloseAfter time.Duration, now time.Time, onClosed func(ticketID string)) (int, error) {
	items, err := st.ListTickets(ctx, store.TicketFilter{Status: domain.TicketStatusAnswered})
	if err != nil {
		return 0, err
	}
	projectWindows := map[string]time.Duration{}
	closed := 0
	for _, tk := range items {
		window, known := projectWindows[tk.ProjectID]
		if !known {
			window = autoCloseAfter
			prj, err := st.GetProject(ctx, tk.ProjectID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return closed, err
			}
			if prj != nil {
				days := prj.AgentConfig.Lifecycle.AnsweredAutocloseDays
				if days > 0 && days <= 36500 {
					window = time.Duration(days) * 24 * time.Hour
				}
			}
			projectWindows[tk.ProjectID] = window
		}
		if tk.AnsweredAt == nil || tk.HandlingMode == domain.HandlingModeHuman || !ticket.ShouldAutoClose(tk, now, window) {
			continue
		}
		started, err := customerResponseWindow(ctx, st, tk, *tk.AnsweredAt)
		if err != nil {
			return closed, err
		}
		if started.IsZero() || now.Sub(started) < window {
			continue
		}
		if err := ticket.Transition(tk, domain.TicketStatusClosed, now); err != nil {
			return closed, err
		}
		tk.Resolution = "auto_closed"
		ev := &domain.TicketEvent{
			ID: domain.NewID("tevt"), TicketID: tk.ID, Type: "status_changed", Actor: "system",
			CreatedAt: now, Payload: []byte(`{"from":"answered","to":"closed","reason":"auto_closed"}`),
		}
		if err := st.UpdateTicket(ctx, tk, ev); err != nil {
			if errors.Is(err, store.ErrConflict) {
				continue
			}
			return closed, err
		}
		if onClosed != nil {
			onClosed(tk.ID)
		}
		closed++
	}
	return closed, nil
}
