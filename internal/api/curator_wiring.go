package api

import (
	"context"
	"errors"
	"strings"
	"time"

	"niuma/internal/agents/curator"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/store"
)

// CurateClosedTicket extracts reusable public knowledge from a closed ticket when Curator is configured.
func (s *Server) CurateClosedTicket(ctx context.Context, ticketID string) error {
	return s.curateClosedTicket(ctx, ticketID, "")
}

func (s *Server) curateClosedTicket(ctx context.Context, ticketID, source string) error {
	if s.kb == nil {
		return nil
	}
	tk, err := s.store.GetTicket(ctx, ticketID)
	if err != nil {
		return err
	}
	if tk.Status != domain.TicketStatusClosed || tk.Kind == "quick" ||
		tk.Resolution == "invalid" || tk.Resolution == "waiting_info_timeout" || tk.Resolution == "unresolved" || tk.Resolution == "duplicate" {
		return nil
	}

	if scheduled, err := s.recurringReviewAlreadyScheduled(ctx, tk); scheduled || err != nil {
		return err
	}

	runs, err := s.store.ListAgentRuns(ctx, tk.ID)
	if err != nil {
		return err
	}
	for _, r := range runs {
		if r.Role == domain.AgentRoleCurator && r.Status == "completed" {
			if tk.ClosedAt == nil || !r.StartedAt.Before(*tk.ClosedAt) {
				return nil
			}
		}
	}

	prj, err := s.store.GetProject(ctx, tk.ProjectID)
	if err != nil {
		return err
	}
	if !prj.AgentConfig.Curator.Enabled {
		return nil
	}
	if tk.Resolution == "auto_closed" && !prj.AgentConfig.Curator.LearnFromAutoClosed {
		return nil
	}
	s.cfgMu.RLock()
	llmCfg := s.cfg.LLM
	s.cfgMu.RUnlock()

	resolved, err := llm.ResolveModel(domain.AgentRoleCurator, prj.AgentConfig.Models, llmCfg)
	if err != nil || strings.TrimSpace(llmCfg.Providers[resolved.Profile.Provider].APIKey) == "" {
		s.logger.Info("curator skipped: model profile or provider key not configured", "ticket_id", tk.ID)
		return nil
	}

	now := time.Now().UTC()
	run := &domain.AgentRun{
		ID:        domain.NewID("arun"),
		ProjectID: prj.ID,
		TicketID:  tk.ID,
		Role:      domain.AgentRoleCurator,
		Model:     resolved.ProfileName,
		Trigger:   "ticket.closed",
		Status:    "running",
		StartedAt: now,
	}
	if err := s.store.CreateAgentRun(ctx, run); err != nil {
		return err
	}

	if source != "" {
		s.publishFlow(prj.ID, source, "curator")
	}
	ctx = llm.WithCallAttr(ctx, llm.CallAttr{
		ProjectID: prj.ID,
		TicketID:  tk.ID,
		RunID:     run.ID,
		Role:      string(domain.AgentRoleCurator),
	})
	actions, curateErr := curator.New(s.store, s.kb, s.mem, s.llmGateway(llmCfg)).
		CurateTicket(ctx, prj, tk, resolved.ProfileName)

	ended := time.Now().UTC()
	run.EndedAt = &ended
	if curateErr != nil {
		run.Status = "failed"
		run.StopReason = curateErr.Error()
	} else {
		run.Status = "completed"
		run.StopReason = "curated"
	}
	if err := s.store.UpdateAgentRun(ctx, run); err != nil {
		s.logger.Warn("update curator run failed", "run_id", run.ID, "error", err)
	}
	if curateErr != nil {
		return curateErr
	}
	if len(actions) > 0 {
		if err := s.store.AppendTicketEvent(ctx, newTicketEvent(tk.ID, "kb_curated", "agent:curator", map[string]any{
			"run_id":  run.ID,
			"actions": actions,
		})); err != nil {
			s.logger.Warn("append kb_curated event failed", "ticket_id", tk.ID, "error", err)
		}
	}
	return nil
}

// TriggerCurateClosedTicket runs knowledge curation asynchronously after ticket closure.
func (s *Server) TriggerCurateClosedTicket(ticketID string) {
	s.triggerCurateClosedTicket(ticketID, "")
}

func (s *Server) triggerCurateClosedTicket(ticketID, source string) {
	if s.kb == nil || ticketID == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if err := s.curateClosedTicket(ctx, ticketID, source); err != nil {
			s.logger.Warn("curate closed ticket failed", "ticket_id", ticketID, "error", err)
		}
	}()
}

// RunDueMemoryReflections is the minute tick behind memory.reflect_cron: it reflects the
// projects whose cron slot fell due and leaves the others alone.
func (s *Server) RunDueMemoryReflections(ctx context.Context) error {
	return s.runDueMemoryReflections(ctx, time.Now().UTC())
}

func (s *Server) runDueMemoryReflections(ctx context.Context, now time.Time) error {
	if s.mem == nil {
		return nil
	}
	s.cfgMu.RLock()
	sched := s.scheduler
	s.cfgMu.RUnlock()
	if sched == nil {
		return nil
	}
	projects, err := s.store.ListProjects(ctx)
	if err != nil {
		return err
	}
	for _, prj := range projects {
		if !prj.AgentConfig.Memory.AutoReflectEnabled {
			// Re-enabling waits for the next slot rather than catching up on the disabled time.
			sched.ForgetCron(prj.ID)
			continue
		}
		if sched.CronDue(prj.ID, prj.AgentConfig.Memory.ReflectCronSpec(), now) {
			s.reflectProjectMemories(ctx, prj)
		}
	}
	return nil
}

// reflectProjectMemories updates the Learned section of a project's QA, dispatcher, ticket and
// curator memories.
func (s *Server) reflectProjectMemories(ctx context.Context, prj *domain.Project) {
	s.cfgMu.RLock()
	llmCfg := s.cfg.LLM
	s.cfgMu.RUnlock()

	resolved, err := llm.ResolveModel(domain.AgentRoleMemoryReflect, prj.AgentConfig.Models, llmCfg)
	if err != nil || strings.TrimSpace(llmCfg.Providers[resolved.Profile.Provider].APIKey) == "" {
		return
	}
	c := curator.New(s.store, s.kb, s.mem, s.llmGateway(llmCfg))
	qaCtx, cancelQA := context.WithTimeout(ctx, 2*time.Minute)
	if _, err := s.reflectRoleMemory(qaCtx, c, prj, domain.AgentRoleQA, nil, resolved.ProfileName); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.logger.Warn("scheduled QA memory reflection failed", "project_id", prj.ID, "error", err)
	}
	cancelQA()
	samples, err := s.store.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID})
	if err != nil || len(samples) == 0 {
		return
	}
	if len(samples) > 20 {
		samples = samples[:20]
	}
	for _, role := range []domain.AgentRole{domain.AgentRoleDispatcher, domain.AgentRoleTicket, domain.AgentRoleCurator} {
		rCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		if _, err := s.reflectRoleMemory(rCtx, c, prj, role, samples, resolved.ProfileName); err != nil {
			s.logger.Warn("scheduled memory reflection failed", "project_id", prj.ID, "role", role, "error", err)
		}
		cancel()
	}
}

func (s *Server) reflectRoleMemory(ctx context.Context, c *curator.Curator, prj *domain.Project, role domain.AgentRole, samples []*domain.Ticket, profile string) (string, error) {
	ctx, finish := s.trackRuntimeWork(ctx, prj.ID, "", domain.AgentRoleMemoryReflect, profile, "memory.reflect")
	commit, err := c.ReflectRoleMemory(ctx, prj, role, samples, profile)
	if errors.Is(err, store.ErrNotFound) {
		finish(nil)
	} else {
		finish(err)
	}
	return commit, err
}
