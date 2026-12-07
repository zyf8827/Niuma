package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"niuma/internal/agents/curator"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/harness/sandbox"
	"niuma/internal/harness/tool"
	"niuma/internal/harness/tools"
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

	llmCfg.ProjectFallbackProfiles = prj.AgentConfig.Models.RoleFallbackProfiles
	resolved, err := llm.ResolveModel(domain.AgentRoleCurator, prj.AgentConfig.Models, llmCfg)
	if err != nil || !llm.HasChatModel(llmCfg, resolved.Profile, string(domain.AgentRoleCurator), "") {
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
	if s.mem == nil && (s.kb == nil || s.repos == nil) {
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
			s.recheckUnresolvedIssuesOnRepoChange(ctx, prj)
			if s.mem != nil {
				s.reflectProjectMemories(ctx, prj)
			}
		}
	}
	return nil
}

// recheckUnresolvedIssuesOnRepoChange checks if any configured project repository changed since
// the last review, and if so re-verifies unresolved KB docs and confirmed_issue tickets.
func (s *Server) recheckUnresolvedIssuesOnRepoChange(ctx context.Context, prj *domain.Project) {
	if s.kb == nil || s.repos == nil || !prj.AgentConfig.Curator.Enabled {
		return
	}
	repos, err := s.store.ListProjectRepos(ctx, prj.ID)
	if err != nil {
		s.logger.Warn("list project repos for release review failed", "project_id", prj.ID, "error", err)
		return
	}
	if len(repos) == 0 {
		return
	}

	prevState, err := s.store.GetReleaseReviewState(ctx, prj.ID)
	var prevStates []domain.RepoBranchState
	if err == nil && prevState != nil {
		prevStates = prevState.RepoStates
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.logger.Warn("load release review state failed", "project_id", prj.ID, "error", err)
		return
	}
	prevByName := make(map[string]domain.RepoBranchState, len(prevStates))
	for _, st := range prevStates {
		prevByName[st.RepoName] = st
	}

	currStates := make([]domain.RepoBranchState, 0, len(repos))
	inspectedCount := 0
	for _, r := range repos {
		inspectCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		st, inspectErr := s.repos.InspectBranch(inspectCtx, prj.Key, r.Name, r.ProdBranch)
		cancel()
		if inspectErr != nil {
			s.logger.Warn("inspect repo branch for release review failed", "project_id", prj.ID, "repo", r.Name, "error", inspectErr)
			if prev, ok := prevByName[r.Name]; ok {
				currStates = append(currStates, prev)
			}
			continue
		}
		inspectedCount++
		currStates = append(currStates, domain.RepoBranchState{
			RepoName: st.RepoName,
			Branch:   st.Branch,
			Commit:   st.Commit,
			Tags:     st.Tags,
		})
	}
	if inspectedCount == 0 {
		return
	}
	slices.SortFunc(currStates, func(a, b domain.RepoBranchState) int {
		return strings.Compare(a.RepoName, b.RepoName)
	})

	changes, anyChanged := curator.DiffRepoStates(prevStates, currStates)
	if !anyChanged {
		s.logger.Info("release issue recheck skipped: no repo branch changes", "project_id", prj.ID)
		return
	}

	unresolvedDocs, err := curator.FindUnresolvedKBDocs(s.kb, prj.Key)
	if err != nil {
		s.logger.Warn("find unresolved KB docs failed", "project_id", prj.ID, "error", err)
		return
	}
	confirmedTickets, err := s.store.ListTickets(ctx, store.TicketFilter{
		ProjectID: prj.ID,
		Status:    domain.TicketStatusConfirmedIssue,
	})
	if err != nil {
		s.logger.Warn("list confirmed_issue tickets failed", "project_id", prj.ID, "error", err)
		return
	}
	if len(unresolvedDocs) == 0 && len(confirmedTickets) == 0 {
		s.logger.Info("release issue recheck skipped: no unresolved KB docs or confirmed_issue tickets", "project_id", prj.ID)
		if saveErr := s.store.SaveReleaseReviewState(ctx, &domain.ReleaseReviewState{
			ProjectID:  prj.ID,
			RepoStates: currStates,
			CheckedAt:  time.Now().UTC(),
		}); saveErr != nil {
			s.logger.Warn("save release review baseline failed", "project_id", prj.ID, "error", saveErr)
		}
		return
	}

	s.cfgMu.RLock()
	llmCfg := s.cfg.LLM
	sbxCfg := s.cfg.Sandbox
	harnessCfg := s.cfg.Harness
	dataDir := s.cfg.Storage.DataDir
	s.cfgMu.RUnlock()

	llmCfg.ProjectFallbackProfiles = prj.AgentConfig.Models.RoleFallbackProfiles
	resolved, err := llm.ResolveModel(domain.AgentRoleCurator, prj.AgentConfig.Models, llmCfg)
	if err != nil || !llm.HasChatModel(llmCfg, resolved.Profile, string(domain.AgentRoleCurator), "") {
		s.logger.Info("release issue recheck skipped: curator model profile or provider key not configured", "project_id", prj.ID)
		return
	}

	for i := range changes {
		if !changes[i].Changed {
			continue
		}
		logCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if logOut, logErr := s.repos.CommitLog(logCtx, prj.Key, changes[i].RepoName, changes[i].PrevCommit, changes[i].CurrCommit, 40); logErr == nil {
			changes[i].CommitLog = logOut
		}
		cancel()
	}

	mounts, repoInventory := s.prepareReleaseReviewMounts(ctx, prj, repos, dataDir)
	extraTools, cleanup := s.prepareReleaseReviewSandboxAndTools(ctx, prj, dataDir, sbxCfg, harnessCfg, &mounts)
	defer cleanup()

	var onEvent func(*domain.AgentEvent)
	if s.sse != nil {
		onEvent = s.sse.Publish
	}

	runCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	res, err := curator.New(s.store, s.kb, s.mem, s.llmGateway(llmCfg)).ReviewReleaseIssues(runCtx, curator.ReleaseReviewRequest{
		Project:          prj,
		ProfileName:      resolved.ProfileName,
		ModelName:        resolved.Profile.Model,
		MaxContextTokens: resolved.Profile.MaxContext,
		KeepRecentTokens: harnessCfg.CompactionKeepRecentTokens,
		TriggerRatio:     harnessCfg.CompactionTriggerRatio,
		Repos:            s.repos,
		RepoChanges:      changes,
		RepoInventory:    repoInventory,
		UnresolvedDocs:   unresolvedDocs,
		ConfirmedTickets: confirmedTickets,
		ExtraTools:       extraTools,
		OnEvent:          onEvent,
	})
	if err != nil {
		s.logger.Warn("release issue recheck failed", "project_id", prj.ID, "error", err)
		return
	}

	if saveErr := s.store.SaveReleaseReviewState(ctx, &domain.ReleaseReviewState{
		ProjectID:  prj.ID,
		RepoStates: currStates,
		LastRunID:  res.RunID,
		Summary:    res.Summary,
		CheckedAt:  time.Now().UTC(),
	}); saveErr != nil {
		s.logger.Warn("save release review state failed", "project_id", prj.ID, "error", saveErr)
	}
	s.logger.Info("release issue recheck completed",
		"project_id", prj.ID,
		"run_id", res.RunID,
		"updated_docs", len(res.UpdatedDocs),
		"fixed_tickets", len(res.FixedTicketIDs),
		"noted_tickets", len(res.NotedTicketIDs),
	)
}

func (s *Server) prepareReleaseReviewMounts(ctx context.Context, prj *domain.Project, repos []*domain.ProjectRepo, dataDir string) (sandbox.MountSpec, []string) {
	var mounts sandbox.MountSpec
	var inventory []string
	for _, r := range repos {
		wtCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		wt, commit, err := s.repos.EnsureWorktree(wtCtx, prj.Key, r.Name, r.ProdBranch)
		cancel()
		if err != nil {
			s.logger.Warn("prepare repo worktree for release review failed", "project_id", prj.ID, "repo", r.Name, "error", err)
			inventory = append(inventory, fmt.Sprintf("- 仓库 %q 的代码未挂载。", r.Name))
			continue
		}
		mounts.ReposDir = s.repos.WorktreeRoot(prj.Key)
		mounts.GitRepos = append(mounts.GitRepos, sandbox.GitRepo{
			Name:      r.Name,
			Commit:    commit,
			MirrorDir: s.repos.MirrorDir(prj.Key, r.Name),
		})
		branch := r.ProdBranch
		if branch == "" {
			branch = "main"
		}
		repoDir := sandbox.ContainerReadOnlyRoot + "/repos/" + r.Name
		item := fmt.Sprintf("- 仓库 %q（分支 %q，提交 %q），目录 %q", r.Name, branch, commit, repoDir)
		if guide := s.repos.AgentGuidePath(wt); guide != "" {
			item += fmt.Sprintf("，导览 %q", repoDir+"/"+guide)
		}
		inventory = append(inventory, item)
	}
	if kbDir := filepath.Join(dataDir, "kb", strings.ToUpper(prj.Key)); isExistingDir(kbDir) {
		mounts.KBDir = kbDir
	}
	return mounts, inventory
}

func (s *Server) prepareReleaseReviewSandboxAndTools(
	ctx context.Context,
	prj *domain.Project,
	dataDir string,
	sbxCfg config.SandboxConfig,
	harnessCfg config.HarnessConfig,
	mounts *sandbox.MountSpec,
) ([]tool.Tool, func()) {
	wsDir, err := os.MkdirTemp("", "niuma-release-review-*")
	if err != nil {
		wsDir = filepath.Join(dataDir, "workspaces", "release-review-"+prj.ID)
		_ = os.MkdirAll(wsDir, 0o755)
	}
	mounts.WorkspaceDir = wsDir

	var cleanups []func()
	cleanup := func() {
		for i := len(cleanups) - 1; i >= 0; i-- {
			cleanups[i]()
		}
		_ = os.RemoveAll(wsDir)
	}

	if s.sandbox != nil {
		gitView, gvErr := sandbox.PrepareGitView(dataDir, mounts.GitRepos)
		if gvErr != nil {
			s.logger.Warn("prepare sandbox git view for release review failed", "project_id", prj.ID, "error", gvErr)
		} else if gitView != "" {
			mounts.GitViewDir = gitView
			cleanups = append(cleanups, func() { _ = os.RemoveAll(gitView) })
		}
		spec := sandbox.ContainerSpec{
			ProjectKey: strings.ToUpper(prj.Key),
			AgentID:    "release-review-" + domain.NewID("rev"),
			Image:      prj.AgentConfig.Sandbox.Image,
			RunAs:      sbxCfg.RunAs,
			CPUs:       sbxCfg.DefaultCPU,
			MemoryMB:   sbxCfg.DefaultMemoryMB,
			PidsLimit:  sbxCfg.DefaultPidsLimit,
			Mounts:     *mounts,
		}
		if err := s.sandbox.StartContainer(ctx, spec); err == nil {
			containerName := spec.Name()
			cleanups = append(cleanups, func() {
				stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if err := s.sandbox.RemoveContainer(stopCtx, containerName); err != nil {
					s.logger.Warn("remove release review sandbox container failed", "container", containerName, "error", err)
				}
			})
			bridge := tools.NewFSBridge(*mounts, containerName, s.sandbox)
			applyBashLimits(bridge, sbxCfg, harnessCfg)
			return tools.StandardToolset(bridge), cleanup
		} else {
			s.logger.Warn("release review sandbox container unavailable, falling back to read-only file tools",
				"project_id", prj.ID, "error", err)
		}
	}
	bridge := tools.NewFSBridge(*mounts, "", nil)
	applyBashLimits(bridge, sbxCfg, harnessCfg)
	return tools.ReadOnlyToolset(bridge), cleanup
}

const maxMemoryReflectionSamples = 20

func ticketUpdatedAt(tk *domain.Ticket) time.Time {
	if !tk.UpdatedAt.IsZero() {
		return tk.UpdatedAt
	}
	if !tk.LastActivityAt.IsZero() {
		return tk.LastActivityAt
	}
	return tk.CreatedAt
}

func filterReflectionSamples(tickets []*domain.Ticket, lastReflectedAt time.Time, limit int) []*domain.Ticket {
	if limit <= 0 {
		return nil
	}
	out := make([]*domain.Ticket, 0, min(len(tickets), limit))
	for _, tk := range tickets {
		if tk == nil {
			continue
		}
		if !lastReflectedAt.IsZero() && !ticketUpdatedAt(tk).After(lastReflectedAt) {
			continue
		}
		out = append(out, tk)
		if len(out) >= limit {
			break
		}
	}
	return out
}

// reflectProjectMemories updates the Learned section of a project's dispatcher, ticket and
// curator memories using tickets updated after each role's last reflection.
func (s *Server) reflectProjectMemories(ctx context.Context, prj *domain.Project) {
	s.cfgMu.RLock()
	llmCfg := s.cfg.LLM
	s.cfgMu.RUnlock()

	llmCfg.ProjectFallbackProfiles = prj.AgentConfig.Models.RoleFallbackProfiles
	resolved, err := llm.ResolveModel(domain.AgentRoleMemoryReflect, prj.AgentConfig.Models, llmCfg)
	if err != nil || !llm.HasChatModel(llmCfg, resolved.Profile, string(domain.AgentRoleMemoryReflect), "") {
		return
	}
	c := curator.New(s.store, s.kb, s.mem, s.llmGateway(llmCfg))
	for _, role := range []domain.AgentRole{domain.AgentRoleDispatcher, domain.AgentRoleTicket, domain.AgentRoleCurator} {
		rCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		lastReflectedAt, err := s.store.LastMemoryReflectionAt(rCtx, prj.ID, role)
		if err != nil {
			s.logger.Warn("load last memory reflection time failed", "project_id", prj.ID, "role", role, "error", err)
			cancel()
			continue
		}
		tickets, err := s.store.ListTickets(rCtx, store.TicketFilter{ProjectID: prj.ID})
		if err != nil {
			s.logger.Warn("list tickets for memory reflection failed", "project_id", prj.ID, "role", role, "error", err)
			cancel()
			continue
		}
		samples := filterReflectionSamples(tickets, lastReflectedAt, maxMemoryReflectionSamples)
		if len(samples) == 0 {
			s.logger.Info("scheduled memory reflection skipped: no tickets updated since last reflection", "project_id", prj.ID, "role", role)
			cancel()
			continue
		}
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
