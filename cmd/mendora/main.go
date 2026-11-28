package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"mendora/internal/api"
	"mendora/internal/app"
	"mendora/internal/auth"
	"mendora/internal/config"
	"mendora/internal/harness/memory"
	"mendora/internal/harness/sandbox"
	"mendora/internal/knowledge/builtin"
	"mendora/internal/scheduler"
	"mendora/internal/store"
)

func main() {
	cfgPath := flag.String("config", "", "path to mendora YAML config file")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		logger.Error("load config failed", "error", err)
		os.Exit(1)
	}
	if err := config.ApplyRuntimeConfig(cfg.Storage.DataDir, cfg); err != nil {
		logger.Warn("apply persisted runtime config failed", "error", err)
	}

	var st store.Store
	if cfg.Database.URL != "" {
		pgStore, err := store.NewPostgresStore(context.Background(), cfg.Database.URL)
		if err != nil {
			logger.Error("init postgres store failed", "error", err)
			os.Exit(1)
		}
		defer pgStore.Close()
		st = pgStore
		logger.Info("using PostgreSQL store (migrations applied)")
	} else {
		st = store.NewMemoryStore()
		logger.Info("using in-memory store (set MENDORA_DATABASE_URL for PostgreSQL)")
	}
	authSvc := auth.NewService(st)
	memMgr := memory.NewManager(cfg.Storage.DataDir)
	kbSvc := builtin.NewService(cfg.Storage.DataDir)
	sbxMgr := sandbox.NewManager(cfg.Sandbox)

	if cfg.Server.DevSeed {
		if err := app.SeedDevData(context.Background(), st, memMgr, kbSvc); err != nil {
			logger.Warn("dev seed failed", "error", err)
		} else {
			logger.Info("dev seed ready", "admin", "admin/admin123", "engineer", "dev1/dev123")
		}
	}
	created, err := app.EnsureBootstrapAdmin(context.Background(), st)
	if err != nil {
		logger.Error("bootstrap admin failed", "error", err)
		os.Exit(1)
	}
	if created {
		logger.Info("bootstrap admin created", "username", app.BootstrapAdminUsername, "password", app.BootstrapAdminPassword)
	}
	if recovered, recErr := st.FailInterruptedRuns(context.Background(), "服务重启导致任务中断，请重新发起"); recErr != nil {
		logger.Warn("recover interrupted runs failed", "error", recErr)
	} else if recovered > 0 {
		logger.Info("recovered interrupted runs after restart", "count", recovered)
	}

	srv := api.NewServer(cfg, st, authSvc, memMgr, kbSvc, sbxMgr, logger)
	schedCtx, schedCancel := context.WithCancel(context.Background())
	defer schedCancel()
	sched := scheduler.New(logger)
	sched.Add("autoclose_answered", 10*time.Minute, func(ctx context.Context) error {
		n, err := scheduler.AutoCloseAnsweredWithHook(ctx, st, 72*time.Hour, time.Now().UTC(), srv.TriggerCurateClosedTicket)
		if n > 0 {
			logger.Info("auto-closed answered tickets", "count", n)
		}
		return err
	})
	sched.Add("waiting_ticket_timeouts", time.Minute, func(ctx context.Context) error {
		n, err := scheduler.ApplyWaitingTimeoutsWithNotify(ctx, st, time.Now().UTC(), srv.NotifyTicket)
		if n > 0 {
			logger.Info("applied waiting ticket timeouts", "count", n)
		}
		return err
	})
	repoFetchInterval := 10 * time.Minute
	if cfg.Channel.RepoFetchIntervalMinutes > 0 {
		repoFetchInterval = time.Duration(cfg.Channel.RepoFetchIntervalMinutes) * time.Minute
	}
	sched.Add("repo_fetch", repoFetchInterval, srv.SyncAllProjectRepos)
	sched.Add("worktree_cleanup", 6*time.Hour, srv.CleanupClosedWorktrees)
	sched.Add("memory_reflect", 24*time.Hour, srv.ReflectAllProjectMemories)
	pollInterval := 30 * time.Second
	if cfg.Channel.DingTalkPollIntervalSec > 0 {
		pollInterval = time.Duration(cfg.Channel.DingTalkPollIntervalSec) * time.Second
	}
	sched.Add("dingtalk_poll", pollInterval, srv.PollDingTalkGroups)
	sched.Add("ticket_agent", time.Second, srv.DispatchTicketAgents)
	sched.Add("recurring_ticket_review", 5*time.Second, srv.ProcessRecurringTicketReview)
	sched.Add("assist_delivery", time.Second, srv.ProcessAssistDelivery)
	sched.Add("ticket_symptoms", 2*time.Second, srv.ReviseSymptoms)
	sched.Add("ticket_findings", 2*time.Second, srv.PublishFindings)
	schedDone := sched.Start(schedCtx)
	go func() {
		if err := srv.SyncAllProjectRepos(schedCtx); err != nil && schedCtx.Err() == nil {
			logger.Warn("initial repo sync failed", "error", err)
		}
	}()
	srv.SetScheduler(sched)
	srv.StartDingTalkStream(schedCtx)

	httpSrv := &http.Server{
		Addr:              cfg.Server.Addr,
		Handler:           srv.Router(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		logger.Info("mendora server listening", "addr", cfg.Server.Addr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server error", "error", err)
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop

	logger.Info("shutting down mendora server...")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	schedCancel()
	srv.StopDingTalkStream()
	_ = httpSrv.Shutdown(ctx)
	select {
	case <-schedDone:
	case <-ctx.Done():
	}
}
