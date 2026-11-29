package api

import (
	"context"

	"niuma/internal/channel/dingtalk"
	"niuma/internal/domain"
)

// reconfigureDingTalk refreshes per-account OpenAPI clients and Stream runners.
func (s *Server) reconfigureDingTalk() {
	if s.dingtalk == nil {
		return
	}
	s.dingtalk.configureMu.Lock()
	defer s.dingtalk.configureMu.Unlock()
	s.cfgMu.RLock()
	ch := s.cfg.Channel
	s.cfgMu.RUnlock()

	desiredOpenAPI := make(map[string]*dingtalk.OpenAPIClient)
	desiredStreams := make(map[string]dingtalk.StreamConfig)
	accounts, err := s.store.ListIMAccounts(context.Background(), "")
	if err != nil {
		s.logger.Warn("unable to load IM accounts")
		return
	}
	accountByID := make(map[string]domain.IMAccount, len(accounts))
	for _, a := range accounts {
		if !a.Enabled || a.Platform != domain.IMDingTalk {
			continue
		}
		accountByID[a.ID] = a
		desiredOpenAPI[a.ID] = dingtalk.NewOpenAPIClient(ch.DingTalkOpenAPIBase, a.AppKey, a.AppSecret, a.RobotCode)
		if a.Mode == "stream" {
			desiredStreams[a.ID] = dingtalk.StreamConfig{BaseURL: ch.DingTalkOpenAPIBase, AppKey: a.AppKey, AppSecret: a.AppSecret, Logger: s.logger}
		}
	}
	var toStop []*projectStreamRunner
	s.dingtalk.mu.Lock()
	for id, before := range s.dingtalk.projectOpenAPI {
		after := desiredOpenAPI[id]
		if after != nil && before.AppKey == after.AppKey && before.AppSecret == after.AppSecret &&
			before.BaseURL == after.BaseURL && before.RobotCode == after.RobotCode {
			desiredOpenAPI[id] = before
		} else {
			s.dingtalk.clearAccountWebhooksLocked(id)
		}
	}
	s.dingtalk.projectOpenAPI = desiredOpenAPI
	baseCtx := s.dingtalk.streamCtx

	for pid, runner := range s.dingtalk.projectStreams {
		want, ok := desiredStreams[pid]
		if !ok || baseCtx == nil || baseCtx.Err() != nil ||
			runner.appKey != want.AppKey || runner.appSecret != want.AppSecret || runner.baseURL != want.BaseURL {
			s.dingtalk.clearAccountWebhooksLocked(pid)
			toStop = append(toStop, runner)
			delete(s.dingtalk.projectStreams, pid)
		}
	}

	s.dingtalk.mu.Unlock()

	for _, r := range toStop {
		if r.cancel != nil {
			r.cancel()
		}
		if r.done != nil {
			<-r.done
		}
	}
	if baseCtx == nil || baseCtx.Err() != nil {
		return
	}

	// Start new or changed per-project Stream runners.
	for pid, cfg := range desiredStreams {
		s.dingtalk.mu.Lock()
		_, alreadyRunning := s.dingtalk.projectStreams[pid]
		if alreadyRunning {
			s.dingtalk.mu.Unlock()
			continue
		}
		account := accountByID[pid]
		cfg.DebugHook = func(raw []byte, parsed dingtalk.ParsedCallback, err error) {
			parsed.Message.AccountID = account.ID
			s.recordDingTalkInbound(account.ProjectID, "stream", raw, parsed, err)
		}
		cfg.Accept = func(ctx context.Context, parsed dingtalk.ParsedCallback) error {
			current, err := s.imAccount(ctx, account.ProjectID, account.ID)
			if err != nil {
				return err
			}
			if current.Enabled && current.Mode == "stream" && current.AppSecret == account.AppSecret && validIMCallback(current, parsed) {
				return s.acceptAccountCallback(ctx, current, parsed)
			}
			return nil
		}
		sc := dingtalk.NewStreamClient(cfg)
		runCtx, cancel := context.WithCancel(baseCtx)
		done := make(chan struct{})
		s.dingtalk.projectStreams[pid] = &projectStreamRunner{
			appKey:    cfg.AppKey,
			appSecret: cfg.AppSecret,
			baseURL:   cfg.BaseURL,
			cancel:    cancel,
			done:      done,
			client:    sc,
		}
		s.dingtalk.mu.Unlock()
		go func(c *dingtalk.StreamClient, rCtx context.Context, d chan struct{}) {
			defer close(d)
			c.Run(rCtx)
		}(sc, runCtx, done)
	}

}

// StartDingTalkStream captures the lifecycle context and starts configured Stream runners.
func (s *Server) StartDingTalkStream(ctx context.Context) {
	if s.dingtalk == nil {
		return
	}
	s.dingtalk.mu.Lock()
	s.dingtalk.streamCtx = ctx
	s.dingtalk.mu.Unlock()
	s.reconfigureDingTalk()
}

// StopDingTalkStream stops all running Stream clients.
func (s *Server) StopDingTalkStream() {
	if s.dingtalk == nil {
		return
	}
	s.dingtalk.configureMu.Lock()
	defer s.dingtalk.configureMu.Unlock()
	s.dingtalk.mu.Lock()
	s.dingtalk.streamCtx = nil
	var runners []*projectStreamRunner
	for pid, r := range s.dingtalk.projectStreams {
		runners = append(runners, r)
		delete(s.dingtalk.projectStreams, pid)
	}
	s.dingtalk.mu.Unlock()

	for _, r := range runners {
		if r.cancel != nil {
			r.cancel()
		}
		if r.done != nil {
			<-r.done
		}
	}
}
