package scheduler

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"mendora/internal/domain"
	"mendora/internal/store"
	"mendora/internal/ticket"
)

type Job struct {
	Name     string
	Interval time.Duration
	Fn       func(ctx context.Context) error
}

type Scheduler struct {
	logger *slog.Logger
	mu     sync.Mutex
	jobs   []Job
}

func New(logger *slog.Logger) *Scheduler {
	return &Scheduler{logger: logger}
}

func (s *Scheduler) Add(name string, interval time.Duration, fn func(ctx context.Context) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs = append(s.jobs, Job{Name: name, Interval: interval, Fn: fn})
}

func (s *Scheduler) Start(ctx context.Context) <-chan struct{} {
	s.mu.Lock()
	jobs := append([]Job(nil), s.jobs...)
	s.mu.Unlock()

	var workers sync.WaitGroup
	for _, j := range jobs {
		job := j
		workers.Go(func() {
			ticker := time.NewTicker(job.Interval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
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
	items, err := st.ListTickets(ctx, store.TicketFilter{Status: domain.TicketStatusAnswered})
	if err != nil {
		return 0, err
	}
	closed := 0
	for _, tk := range items {
		if ticket.ShouldAutoClose(tk, now, autoCloseAfter) {
			tk.Resolution = "auto_closed"
			if err := ticket.Transition(tk, domain.TicketStatusClosed, now); err == nil {
				if err := st.UpdateTicket(ctx, tk); err == nil {
					closed++
				}
			}
		}
	}
	return closed, nil
}
