package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"mendora/internal/channel/dingtalk"
	"mendora/internal/domain"
)

func (s *Server) dingtalkOpenAPIClient() *dingtalk.OpenAPIClient {
	if s.dingtalk == nil {
		return nil
	}
	s.dingtalk.mu.Lock()
	defer s.dingtalk.mu.Unlock()
	return s.dingtalk.openAPIClient
}

func (s *Server) dingtalkOpenAPIClientForProject(prj *domain.Project) *dingtalk.OpenAPIClient {
	if s.dingtalk == nil {
		return nil
	}
	if prj != nil {
		s.dingtalk.mu.Lock()
		cli := s.dingtalk.projectOpenAPI[prj.ID]
		s.dingtalk.mu.Unlock()
		if cli != nil && cli.Configured() {
			return cli
		}
	}
	return s.dingtalkOpenAPIClient()
}

// reconfigureDingTalk refreshes dws config dir, per-Project and system OpenAPI clients, and Stream runners.
func (s *Server) reconfigureDingTalk() {
	if s.dingtalk == nil {
		return
	}
	s.cfgMu.RLock()
	ch := s.cfg.Channel
	s.cfgMu.RUnlock()

	s.dingtalk.setDWSConfigDir(ch.DwsConfigDir)

	sysMode := strings.ToLower(strings.TrimSpace(ch.DingTalkBotMode))
	if sysMode == "" {
		sysMode = "http"
	}
	sysAPI := dingtalk.NewOpenAPIClient(ch.DingTalkOpenAPIBase, ch.DingTalkAppKey, ch.DingTalkAppSecret, ch.DingTalkRobotCode)

	desiredOpenAPI := make(map[string]*dingtalk.OpenAPIClient)
	desiredStreams := make(map[string]dingtalk.StreamConfig)
	if s.store != nil {
		if projects, err := s.store.ListProjects(context.Background()); err == nil {
			for _, prj := range projects {
				if prj == nil || prj.AgentConfig.DingTalkBot == nil || !prj.AgentConfig.DingTalkBot.Enabled {
					continue
				}
				b := prj.AgentConfig.DingTalkBot
				ak := strings.TrimSpace(b.AppKey)
				sec := strings.TrimSpace(b.AppSecret)
				if ak == "" || sec == "" {
					continue
				}
				desiredOpenAPI[prj.ID] = dingtalk.NewOpenAPIClient(ch.DingTalkOpenAPIBase, ak, sec, b.RobotCode)
				bMode := strings.ToLower(strings.TrimSpace(b.Mode))
				if bMode == "" {
					bMode = "http"
				}
				if bMode == "stream" {
					desiredStreams[prj.ID] = dingtalk.StreamConfig{
						BaseURL:   ch.DingTalkOpenAPIBase,
						AppKey:    ak,
						AppSecret: sec,
						Logger:    s.logger,
					}
				}
			}
		}
	}

	var toStop []*projectStreamRunner
	s.dingtalk.mu.Lock()
	s.dingtalk.openAPIClient = sysAPI
	s.dingtalk.projectOpenAPI = desiredOpenAPI
	baseCtx := s.dingtalk.streamCtx

	for pid, runner := range s.dingtalk.projectStreams {
		want, ok := desiredStreams[pid]
		if !ok || baseCtx == nil || baseCtx.Err() != nil ||
			runner.appKey != want.AppKey || runner.appSecret != want.AppSecret || runner.baseURL != want.BaseURL {
			toStop = append(toStop, runner)
			delete(s.dingtalk.projectStreams, pid)
		}
	}

	var sysPrevCancel context.CancelFunc
	var sysPrevDone chan struct{}
	wantSysStream := baseCtx != nil && baseCtx.Err() == nil && sysMode == "stream" && sysAPI.Configured()
	if !wantSysStream && s.dingtalk.streamCancel != nil {
		sysPrevCancel = s.dingtalk.streamCancel
		sysPrevDone = s.dingtalk.streamDone
		s.dingtalk.streamCancel = nil
		s.dingtalk.streamDone = nil
		s.dingtalk.streamClient = nil
	} else if wantSysStream {
		// Always refresh system stream on config update so credential changes take effect cleanly.
		if s.dingtalk.streamCancel != nil {
			sysPrevCancel = s.dingtalk.streamCancel
			sysPrevDone = s.dingtalk.streamDone
			s.dingtalk.streamCancel = nil
			s.dingtalk.streamDone = nil
			s.dingtalk.streamClient = nil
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
	if sysPrevCancel != nil {
		sysPrevCancel()
	}
	if sysPrevDone != nil {
		<-sysPrevDone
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
		projectID := pid
		cfg.DebugHook = func(raw []byte, parsed dingtalk.ParsedCallback, err error) {
			s.recordDingTalkInbound(projectID, "stream", raw, parsed, err)
		}
		sc := dingtalk.NewStreamClient(cfg, func(ctx context.Context, parsed dingtalk.ParsedCallback) {
			s.handleProjectStreamCallback(ctx, projectID, parsed)
		})
		runCtx, cancel := context.WithCancel(baseCtx)
		done := make(chan struct{})
		s.dingtalk.projectStreams[projectID] = &projectStreamRunner{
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

	// Start system-level Stream runner if enabled & configured.
	if wantSysStream {
		sc := dingtalk.NewStreamClient(dingtalk.StreamConfig{
			BaseURL:   ch.DingTalkOpenAPIBase,
			AppKey:    ch.DingTalkAppKey,
			AppSecret: ch.DingTalkAppSecret,
			Logger:    s.logger,
			DebugHook: func(raw []byte, parsed dingtalk.ParsedCallback, err error) {
				projectID := ""
				if err == nil {
					if conv := strings.TrimSpace(parsed.Message.ConvPlatformID); conv != "" {
						if prj, resolveErr := s.resolveProjectForConversation(context.Background(), conv); resolveErr == nil && prj != nil {
							projectID = prj.ID
						}
					}
				}
				s.recordDingTalkInbound(projectID, "stream", raw, parsed, err)
			},
		}, s.handleDingTalkStreamCallback)
		runCtx, cancel := context.WithCancel(baseCtx)
		done := make(chan struct{})
		s.dingtalk.mu.Lock()
		s.dingtalk.streamCancel = cancel
		s.dingtalk.streamDone = done
		s.dingtalk.streamClient = sc
		s.dingtalk.mu.Unlock()
		go func() {
			defer close(done)
			sc.Run(runCtx)
		}()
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

// StopDingTalkStream stops all running Stream clients and waits for in-flight async callbacks.
func (s *Server) StopDingTalkStream() {
	if s.dingtalk == nil {
		return
	}
	s.dingtalk.mu.Lock()
	s.dingtalk.streamCtx = nil
	cancel := s.dingtalk.streamCancel
	done := s.dingtalk.streamDone
	s.dingtalk.streamCancel = nil
	s.dingtalk.streamDone = nil
	s.dingtalk.streamClient = nil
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
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	s.dingtalk.callbackWG.Wait()
}

// WaitDingTalkCallbacks blocks until all asynchronous HTTP callback goroutines finish.
func (s *Server) WaitDingTalkCallbacks() {
	if s.dingtalk == nil {
		return
	}
	s.dingtalk.callbackWG.Wait()
}

func (s *Server) resolveProjectForConversation(ctx context.Context, convID string) (*domain.Project, error) {
	projects, err := s.store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	for _, prj := range projects {
		for _, g := range prj.AgentConfig.DingTalkGroups {
			if g.Enabled && strings.TrimSpace(g.ConversationID) == convID {
				return prj, nil
			}
		}
	}
	if s.dingtalk != nil {
		s.dingtalk.mu.Lock()
		var cachedPrjID string
		if sess := s.dingtalk.lookupSessionLocked("", convID); sess != nil {
			cachedPrjID = sess.projectID
		}
		s.dingtalk.mu.Unlock()
		if cachedPrjID != "" {
			if prj, getErr := s.store.GetProject(ctx, cachedPrjID); getErr == nil {
				return prj, nil
			}
		}
	}
	var active []*domain.Project
	for _, prj := range projects {
		if prj.Status == "" || prj.Status == "active" {
			active = append(active, prj)
		}
	}
	if len(active) == 1 {
		return active[0], nil
	}
	return nil, fmt.Errorf("未找到与钉钉会话 %s 绑定的项目，请在项目详情页配置钉钉机器人或监听群绑定", convID)
}

func (s *Server) handleProjectStreamCallback(ctx context.Context, projectID string, parsed dingtalk.ParsedCallback) {
	if strings.TrimSpace(parsed.Message.ConvPlatformID) == "" || strings.TrimSpace(parsed.Message.PlatformMsgID) == "" {
		return
	}
	action, ticketID, err := s.ProcessDingTalkMessageWithExpiry(
		ctx, projectID, parsed.Message, parsed.SessionWebhook, parsed.SessionWebhookExpiresAt,
	)
	if err != nil {
		s.logger.Warn("dingtalk project stream callback processing failed",
			"project_id", projectID, "conv", parsed.Message.ConvPlatformID, "conv_type", parsed.Message.ConvType,
			"msg_id", parsed.Message.PlatformMsgID, "error", err)
		return
	}
	s.logger.Info("dingtalk project stream callback processed",
		"project_id", projectID, "conv", parsed.Message.ConvPlatformID, "conv_type", parsed.Message.ConvType,
		"msg_id", parsed.Message.PlatformMsgID, "action", action, "ticket_id", ticketID)
}

func (s *Server) handleDingTalkStreamCallback(ctx context.Context, parsed dingtalk.ParsedCallback) {
	if strings.TrimSpace(parsed.Message.ConvPlatformID) == "" || strings.TrimSpace(parsed.Message.PlatformMsgID) == "" {
		return
	}
	prj, err := s.resolveProjectForConversation(ctx, parsed.Message.ConvPlatformID)
	if err != nil {
		s.logger.Warn("dingtalk stream unrouted conversation",
			"conv", parsed.Message.ConvPlatformID, "msg_id", parsed.Message.PlatformMsgID, "error", err)
		return
	}
	s.handleProjectStreamCallback(ctx, prj.ID, parsed)
}

func (s *Server) dingtalkStatusSnapshot() map[string]any {
	s.cfgMu.RLock()
	ch := s.cfg.Channel
	s.cfgMu.RUnlock()

	mode := strings.ToLower(strings.TrimSpace(ch.DingTalkBotMode))
	if mode == "" {
		mode = "http"
	}
	apiClient := s.dingtalkOpenAPIClient()
	openapiConfigured := apiClient != nil && apiClient.Configured()

	var streamStatus dingtalk.StreamStatus
	s.dingtalk.mu.Lock()
	sc := s.dingtalk.streamClient
	s.dingtalk.mu.Unlock()
	if sc != nil {
		streamStatus = sc.Status()
	} else {
		streamStatus = dingtalk.StreamStatus{
			Mode:  mode,
			State: "stopped",
		}
		if mode == "stream" && !openapiConfigured {
			streamStatus.LastError = "未配置企业内部应用 AppKey / AppSecret"
		}
	}
	return map[string]any{
		"mode":               mode,
		"app_key_configured": strings.TrimSpace(ch.DingTalkAppKey) != "",
		"secret_configured":  strings.TrimSpace(ch.DingTalkAppSecret) != "",
		"openapi_configured": openapiConfigured,
		"stream":             streamStatus,
	}
}

func (s *Server) projectDingTalkStatusSnapshot(prj *domain.Project) map[string]any {
	if prj == nil || prj.AgentConfig.DingTalkBot == nil || !prj.AgentConfig.DingTalkBot.Enabled {
		snap := s.dingtalkStatusSnapshot()
		snap["project_scoped"] = false
		return snap
	}
	bot := prj.AgentConfig.DingTalkBot
	mode := strings.ToLower(strings.TrimSpace(bot.Mode))
	if mode == "" {
		mode = "http"
	}
	s.dingtalk.mu.Lock()
	cli := s.dingtalk.projectOpenAPI[prj.ID]
	runner := s.dingtalk.projectStreams[prj.ID]
	s.dingtalk.mu.Unlock()

	openapiConfigured := cli != nil && cli.Configured()
	var streamStatus dingtalk.StreamStatus
	if runner != nil && runner.client != nil {
		streamStatus = runner.client.Status()
	} else {
		streamStatus = dingtalk.StreamStatus{
			Mode:  mode,
			State: "stopped",
		}
		if mode == "stream" && !openapiConfigured {
			streamStatus.LastError = "请填写该项目机器人的 AppKey 与 AppSecret"
		}
	}
	return map[string]any{
		"project_scoped":     true,
		"mode":               mode,
		"app_key_configured": strings.TrimSpace(bot.AppKey) != "",
		"secret_configured":  strings.TrimSpace(bot.AppSecret) != "",
		"openapi_configured": openapiConfigured,
		"stream":             streamStatus,
	}
}

func (s *Server) handleGetDingTalkStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.dingtalkStatusSnapshot())
}

func (s *Server) handleGetProjectDingTalkStatus(w http.ResponseWriter, r *http.Request) {
	prj, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	writeJSON(w, http.StatusOK, s.projectDingTalkStatusSnapshot(prj))
}
