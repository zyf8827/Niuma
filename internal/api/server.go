package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"mendora/internal/agents/curator"
	"mendora/internal/agents/kbmigrator"
	"mendora/internal/auth"
	"mendora/internal/channel/dingtalk"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/harness/llm"
	"mendora/internal/harness/memory"
	"mendora/internal/harness/sandbox"
	"mendora/internal/harness/tool"
	"mendora/internal/harness/tools"
	"mendora/internal/knowledge/builtin"
	"mendora/internal/media"
	"mendora/internal/notify"
	"mendora/internal/repo"
	"mendora/internal/store"
	"mendora/internal/ticket"
	"mendora/web"
)

type ScheduleLookup interface {
	NextRun(name string) (time.Time, bool)
}

type Server struct {
	repoSyncMu     sync.Mutex
	cfgMu          sync.RWMutex
	cfg            *config.Config
	ticketLinkKey  func() ([]byte, error)
	store          store.Store
	auth           *auth.Service
	mem            *memory.Manager
	kb             *builtin.Service
	sandbox        *sandbox.Manager
	repos          *repo.Service
	notifier       *notify.Service
	dingtalk       *dingtalkHub
	mediaIndex     *media.MediaVectorIndex
	sse            *SSEBroker
	live           *LiveBroker
	usageReloads   usageReloadLimiter
	scheduler      ScheduleLookup
	logger         *slog.Logger
	ticketMu       sync.Mutex
	ticketRunning  int
	ticketProjects map[string]int
}

func (s *Server) SetScheduler(sched ScheduleLookup) {
	s.cfgMu.Lock()
	s.scheduler = sched
	s.cfgMu.Unlock()
}

func NewServer(cfg *config.Config, st store.Store, authSvc *auth.Service, mem *memory.Manager, kb *builtin.Service, sbx *sandbox.Manager, logger *slog.Logger) *Server {
	srv := &Server{
		cfg:            cfg,
		ticketLinkKey:  sync.OnceValues(func() ([]byte, error) { return loadTicketLinkKey(cfg.Storage.DataDir) }),
		store:          st,
		auth:           authSvc,
		mem:            mem,
		kb:             kb,
		sandbox:        sbx,
		repos:          repo.NewService(cfg.Storage.DataDir),
		notifier:       newNotifyService(cfg.Notify),
		dingtalk:       newDingTalkHub(cfg.Storage.DataDir, cfg.Channel.DwsConfigDir),
		mediaIndex:     media.NewMediaVectorIndexWithFile(filepath.Join(cfg.Storage.DataDir, "media_index.json")),
		sse:            NewSSEBroker(),
		live:           NewLiveBroker(),
		logger:         logger,
		ticketProjects: map[string]int{},
	}
	srv.store.SetChangeNotifier(srv.live.Publish)
	srv.reconfigureDingTalk()
	return srv
}

func (s *Server) Router() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Recoverer)
	r.Use(http.NewCrossOriginProtection().Handler)

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "time": time.Now().UTC()})
	})

	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/public/tickets/{id}/{signature}", s.handlePublicTicket)
		r.Get("/auth/login-options", s.handleLoginOptions)
		r.Post("/auth/login", s.handleLogin)
		r.Post("/auth/logout", s.handleLogout)
		r.Post("/webhooks/dingtalk/{project_id}", s.handleDingTalkWebhook)

		r.Group(func(r chi.Router) {
			r.Use(s.auth.RequireAuth)

			r.Get("/me", s.handleMe)

			r.With(requireSuperAdmin).Get("/users", s.handleListUsers)
			r.With(requireSuperAdmin).Post("/users", s.handleCreateUser)
			r.With(requireSuperAdmin).Put("/users/{id}", s.handleUpdateUser)
			r.With(requireSuperAdmin).Delete("/users/{id}", s.handleDeleteUser)

			// Projects & Agent Settings
			r.Get("/projects", s.handleListProjects)
			r.With(requireSuperAdmin).Post("/projects", s.handleCreateProject)
			r.Get("/projects/{id}", s.handleGetProject)
			r.Get("/projects/{id}/dingtalk/status", s.handleGetProjectDingTalkStatus)
			r.Get("/projects/{id}/dingtalk/debug", s.handleListDingTalkDebug)
			r.Delete("/projects/{id}/dingtalk/debug", s.handleClearDingTalkDebug)
			r.With(requireSuperAdmin).Put("/projects/{id}/profile", s.handleUpdateProjectProfile)
			r.With(requireSuperAdmin).Put("/projects/{id}/agent-config", s.handleUpdateAgentConfig)
			r.With(requireSuperAdmin).Post("/projects/{id}/external-sources/test", s.handleTestExternalSource)
			r.Get("/projects/{id}/repos", s.handleListProjectRepos)
			r.With(requireSuperAdmin).Post("/projects/{id}/repos", s.handleCreateProjectRepo)
			r.With(requireSuperAdmin).Put("/projects/{id}/repos/{repo_id}", s.handleUpdateProjectRepo)
			r.With(requireSuperAdmin).Delete("/projects/{id}/repos/{repo_id}", s.handleDeleteProjectRepo)

			// Agent Private Memory (Role Memory)
			r.With(requireMemoryRole).Get("/projects/{id}/agent-memory/{role}", s.handleGetAgentMemory)
			r.With(requireSuperAdmin, requireMemoryRole).Put("/projects/{id}/agent-memory/{role}", s.handlePutAgentMemory)
			r.With(requireMemoryRole).Get("/projects/{id}/agent-memory/{role}/changes", s.handleListMemoryChanges)
			r.With(requireSuperAdmin, requireMemoryRole).Post("/projects/{id}/agent-memory/{role}/reflect", s.handleTriggerMemoryReflect)
			r.With(requireSuperAdmin, requireMemoryRole).Post("/projects/{id}/agent-memory/{role}/rollback", s.handleRollbackAgentMemory)

			// Builtin Knowledge Base (Markdown + Git)
			r.Get("/projects/{id}/kb/tree", s.handleKBTree)
			r.Get("/projects/{id}/kb/file", s.handleKBRead)
			r.Put("/projects/{id}/kb/file", s.handleKBWrite)
			r.Delete("/projects/{id}/kb/file", s.handleKBDelete)
			r.Post("/projects/{id}/kb/search", s.handleKBSearch)
			r.Get("/projects/{id}/kb/history", s.handleKBHistory)
			r.Post("/projects/{id}/kb/rollback", s.handleKBRollback)
			r.Post("/projects/{id}/kb/import", s.handleKBImport)
			r.Get("/projects/{id}/kb/imports", s.handleListKBImports)
			r.Get("/projects/{id}/kb/imports/{job_id}", s.handleGetKBImport)

			// Tickets
			r.Get("/tickets", s.handleListTickets)
			r.Get("/projects/{id}/qa-records", s.handleListQARecords)
			r.Get("/projects/{id}/tickets", s.handleListProjectTickets)
			r.Post("/projects/{id}/tickets", s.handleCreateTicket)
			r.Get("/tickets/{id}", s.handleGetTicket)
			r.Get("/tickets/{id}/timeline", s.handleListTicketEvents)
			r.Post("/tickets/{id}/actions", s.handleTicketAction)
			r.Post("/tickets/{id}/tech-assist", s.handleTechAssistReply)
			r.Get("/tickets/{id}/tech-assist/files", s.handleListTechAssistFiles)
			r.Get("/tickets/{id}/tech-assist/file", s.handleGetTechAssistFile)
			r.Post("/tickets/{id}/mark-fixed", s.handleMarkFixed)
			r.Post("/tickets/{id}/relay-reply", s.handleTicketRelayReply)
			r.Put("/tickets/{id}/human-conclusion", s.handlePutHumanConclusion)
			r.Get("/tickets/{id}/export", s.handleExportTicket)

			// Agent runtime topology and per-run traces
			r.Get("/agent-runtime", s.handleAgentRuntime)
			r.Get("/live", s.handleLive)
			r.Get("/tickets/{id}/agent/runs", s.handleListAgentRuns)
			r.Get("/tickets/{id}/model-usage", s.handleTicketModelUsage)
			r.Get("/agent-runs/{id}/events", s.handleListAgentEvents)
			r.Get("/agent-runs/{id}/stream", s.handleStreamAgentEvents)

			// System defaults, full config & sandbox check
			r.With(requireSuperAdmin).Get("/system/ldap", s.handleGetLDAP)
			r.With(requireSuperAdmin).Put("/system/ldap", s.handleUpdateLDAP)
			r.Get("/system/defaults", s.handleGetSystemDefaults)
			r.With(requireSuperAdmin).Put("/system/defaults", s.handleUpdateSystemDefaults)
			r.Get("/system/config", s.handleGetSystemConfig)
			r.With(requireSuperAdmin).Put("/system/config", s.handleUpdateSystemConfig)
			r.With(requireSuperAdmin).Post("/system/config/reset", s.handleResetSystemConfig)
			r.With(requireSuperAdmin).Post("/system/models/test", s.handleTestModel)
			r.With(requireSuperAdmin).Get("/system/model-usage", s.handleSystemModelUsage)
			r.With(requireSuperAdmin).Post("/system/sandboxes/check", s.handleCheckSandbox)
			r.With(requireSuperAdmin).Get("/system/dingtalk/status", s.handleGetDingTalkStatus)
			r.With(requireSuperAdmin).Get("/system/dws/status", s.handleGetDwsStatus)
			r.With(requireSuperAdmin).Get("/system/dws/groups", s.handleListDwsGroups)
			r.With(requireSuperAdmin).Post("/system/dws/login/device", s.handleStartDwsDeviceLogin)
			r.With(requireSuperAdmin).Get("/system/dws/login/device", s.handleGetDwsDeviceLogin)
			r.With(requireSuperAdmin).Post("/system/dws/login/cancel", s.handleCancelDwsDeviceLogin)
			r.With(requireSuperAdmin).Post("/system/dws/logout", s.handleLogoutDws)
		})
	})

	if spa := web.SPAHandler(); spa != nil {
		r.Get("/public/tickets/*", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("X-Robots-Tag", "noindex")
			spa.ServeHTTP(w, r)
		})
		r.NotFound(spa.ServeHTTP)
	}

	return r
}

func requireSuperAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user := auth.CurrentUser(r.Context()); user.Role != domain.RoleSuperAdmin || user.AuthSource == domain.AuthLDAP {
			writeErr(w, http.StatusForbidden, "此操作仅限超级管理员")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleDingTalkWebhook(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "project_id")
	prj, err := s.store.GetProject(r.Context(), projectID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "project not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取项目")
		return
	}
	var appSecret string
	if prj.AgentConfig.DingTalkBot != nil && prj.AgentConfig.DingTalkBot.Enabled {
		appSecret = strings.TrimSpace(prj.AgentConfig.DingTalkBot.AppSecret)
	}
	if appSecret == "" {
		s.cfgMu.RLock()
		appSecret = strings.TrimSpace(s.cfg.Channel.DingTalkAppSecret)
		s.cfgMu.RUnlock()
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "read body failed")
		return
	}
	if appSecret != "" {
		if err := dingtalk.VerifyCallbackSignature(appSecret, r.Header.Get("timestamp"), r.Header.Get("sign"), time.Now().UTC()); err != nil {
			s.logger.Warn("dingtalk callback signature invalid", "project_id", projectID, "error", err)
			parsed, _ := dingtalk.ParseBotCallbackFull(raw)
			s.recordDingTalkInbound(projectID, "http", raw, parsed, err)
			writeErr(w, http.StatusUnauthorized, "invalid dingtalk callback signature")
			return
		}
	}
	parsed, err := dingtalk.ParseBotCallbackFull(raw)
	if err != nil {
		s.recordDingTalkInbound(projectID, "http", raw, dingtalk.ParsedCallback{}, err)
		writeErr(w, http.StatusBadRequest, "invalid dingtalk callback: "+err.Error())
		return
	}
	if strings.TrimSpace(parsed.Message.ConvPlatformID) == "" || strings.TrimSpace(parsed.Message.PlatformMsgID) == "" {
		miss := errors.New("conversationId and msgId are required")
		s.recordDingTalkInbound(projectID, "http", raw, parsed, miss)
		writeErr(w, http.StatusBadRequest, "conversationId and msgId are required")
		return
	}
	s.recordDingTalkInbound(projectID, "http", raw, parsed, nil)

	s.dingtalk.callbackWG.Add(1)
	go func(pid string, p dingtalk.ParsedCallback) {
		defer s.dingtalk.callbackWG.Done()
		// Covers a configured dispatcher run (up to 10 minutes) when debounce is off and the call stays inline.
		bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		action, ticketID, procErr := s.ProcessDingTalkMessageWithExpiry(bgCtx, pid, p.Message, p.SessionWebhook, p.SessionWebhookExpiresAt)
		if procErr != nil {
			s.logger.Warn("dingtalk callback processing failed",
				"project_id", pid, "conv", p.Message.ConvPlatformID, "msg_id", p.Message.PlatformMsgID, "error", procErr)
			return
		}
		s.logger.Info("dingtalk callback processed",
			"project_id", pid, "conv", p.Message.ConvPlatformID, "msg_id", p.Message.PlatformMsgID,
			"action", action, "ticket_id", ticketID, "mentions_bot", p.Message.MentionsBot)
	}(projectID, parsed)

	writeJSON(w, http.StatusOK, map[string]any{
		"accepted": true,
		"async":    true,
		"msg_id":   parsed.Message.PlatformMsgID,
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string            `json:"username"`
		Password string            `json:"password"`
		Source   domain.AuthSource `json:"source"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "登录信息格式有误")
		return
	}
	var u *domain.User
	var tok string
	var err error
	switch body.Source {
	case "", domain.AuthLocal:
		u, tok, err = s.auth.Login(r.Context(), body.Username, body.Password)
	case domain.AuthLDAP:
		s.cfgMu.RLock()
		cfg := s.cfg.LDAP
		s.cfgMu.RUnlock()
		if !cfg.Enabled {
			writeErr(w, http.StatusBadRequest, "LDAP 登录未启用")
			return
		}
		u, tok, err = s.auth.LoginLDAP(r.Context(), cfg, strings.TrimSpace(body.Username), body.Password)
	default:
		writeErr(w, http.StatusBadRequest, "请选择有效的登录方式")
		return
	}
	if errors.Is(err, auth.ErrLDAPUnavailable) {
		writeErr(w, http.StatusServiceUnavailable, "LDAP 暂不可用")
		return
	}
	if err != nil {
		writeErr(w, http.StatusUnauthorized, "用户名或密码错误")
		return
	}
	s.auth.SetSessionCookie(w, tok)
	writeJSON(w, http.StatusOK, map[string]any{"user": u})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.CookieName); err == nil {
		s.auth.Logout(c.Value)
	}
	s.auth.ClearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"user": auth.CurrentUser(r.Context())})
}

func publicProject(p *domain.Project) domain.Project {
	public := *p
	policy := &public.AgentConfig.NotifyPolicy
	policy.EscalationWebhookURL = ""
	policy.TechAssistWebhookURL = ""
	policy.IssueConfirmedWebhookURL = ""
	if len(p.AgentConfig.ExternalSources) > 0 {
		clean := make([]domain.ExternalSourceConfig, len(p.AgentConfig.ExternalSources))
		for i, src := range p.AgentConfig.ExternalSources {
			src.HasDSN = strings.TrimSpace(src.DSN) != ""
			src.HasHeaders = len(src.Headers) > 0
			src.DSN = ""
			src.Headers = nil
			clean[i] = src
		}
		public.AgentConfig.ExternalSources = clean
	}
	if p.AgentConfig.DingTalkBot != nil {
		botCopy := *p.AgentConfig.DingTalkBot
		botCopy.HasAppSecret = strings.TrimSpace(botCopy.AppSecret) != ""
		botCopy.AppSecret = ""
		public.AgentConfig.DingTalkBot = &botCopy
	}
	return public
}

func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListProjects(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	public := make([]domain.Project, len(items))
	for i, project := range items {
		public[i] = publicProject(project)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": public})
}

var projectKeyPattern = regexp.MustCompile(`^[A-Z0-9][A-Z0-9_-]*$`)

func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Key         string `json:"key"`
		Name        string `json:"name"`
		Description string `json:"description"`
		ProfileMD   string `json:"profile_md"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Key == "" || body.Name == "" {
		writeErr(w, http.StatusBadRequest, "key and name are required")
		return
	}
	now := time.Now().UTC()
	p := &domain.Project{
		ID:          domain.NewID("prj"),
		Key:         strings.ToUpper(strings.TrimSpace(body.Key)),
		Name:        strings.TrimSpace(body.Name),
		Description: body.Description,
		ProfileMD:   body.ProfileMD,
		AgentConfig: domain.DefaultProjectAgentConfig(),
		Status:      "active",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if !projectKeyPattern.MatchString(p.Key) || p.Name == "" {
		writeErr(w, http.StatusBadRequest, "项目名称必填，项目代号须以字母或数字开头，可含短横线和下划线")
		return
	}
	if err := s.store.CreateProject(r.Context(), p); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeErr(w, http.StatusConflict, "project key already exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, publicProject(p))
}

func (s *Server) handleGetProject(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	s.cfgMu.RLock()
	llmCfg := s.cfg.LLM
	s.cfgMu.RUnlock()

	resolved := map[string]llm.ResolvedModel{}
	for _, role := range []domain.AgentRole{domain.AgentRoleDispatcher, domain.AgentRoleTicket, domain.AgentRoleCurator, domain.AgentRoleMemoryReflect} {
		if res, err := llm.ResolveModel(role, p.AgentConfig.Models, llmCfg); err == nil {
			resolved[string(role)] = res
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"project": publicProject(p), "resolved_models": resolved})
}

func (s *Server) handleUpdateProjectProfile(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	var body struct {
		ProfileMD string `json:"profile_md"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	p.ProfileMD = body.ProfileMD
	p.UpdatedAt = time.Now().UTC()
	if err := s.store.UpdateProject(r.Context(), p); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reconfigureDingTalk()
	writeJSON(w, http.StatusOK, publicProject(p))
}

func (s *Server) handleUpdateAgentConfig(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	policy := p.AgentConfig.NotifyPolicy
	cfg := domain.ProjectAgentConfig{NotifyPolicy: domain.ProjectNotifyPolicy{
		EscalationWebhookURL: policy.EscalationWebhookURL, TechAssistWebhookURL: policy.TechAssistWebhookURL,
		IssueConfirmedWebhookURL: policy.IssueConfirmedWebhookURL,
	}}
	if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid agent config")
		return
	}
	if len(cfg.ExternalSources) > 0 {
		prevByID := make(map[string]domain.ExternalSourceConfig, len(p.AgentConfig.ExternalSources))
		prevByName := make(map[string]domain.ExternalSourceConfig, len(p.AgentConfig.ExternalSources))
		for _, prev := range p.AgentConfig.ExternalSources {
			if prev.ID != "" {
				prevByID[prev.ID] = prev
			}
			if prev.Name != "" {
				prevByName[prev.Name] = prev
			}
		}
		for i := range cfg.ExternalSources {
			src := &cfg.ExternalSources[i]
			if src.ID == "" {
				src.ID = domain.NewID("src")
			}
			prev, ok := prevByID[src.ID]
			if !ok && src.Name != "" {
				prev, ok = prevByName[src.Name]
			}
			if ok {
				if strings.TrimSpace(src.DSN) == "" {
					src.DSN = prev.DSN
				}
				if len(src.Headers) == 0 {
					src.Headers = prev.Headers
				}
			}
			src.HasDSN = strings.TrimSpace(src.DSN) != ""
			src.HasHeaders = len(src.Headers) > 0
		}
	}
	if cfg.DingTalkBot != nil {
		bot := *cfg.DingTalkBot
		bot.Mode = strings.ToLower(strings.TrimSpace(bot.Mode))
		if bot.Mode == "" {
			bot.Mode = "http"
		}
		if bot.Mode != "http" && bot.Mode != "stream" {
			writeErr(w, http.StatusBadRequest, "dingtalk_bot.mode 仅支持 http 或 stream")
			return
		}
		bot.AppKey = strings.TrimSpace(bot.AppKey)
		bot.RobotCode = strings.TrimSpace(bot.RobotCode)
		bot.AppSecret = strings.TrimSpace(bot.AppSecret)
		if bot.AppSecret == "" && p.AgentConfig.DingTalkBot != nil {
			bot.AppSecret = p.AgentConfig.DingTalkBot.AppSecret
		}
		bot.HasAppSecret = strings.TrimSpace(bot.AppSecret) != ""
		if bot.Enabled && bot.AppKey != "" {
			if allProjects, listErr := s.store.ListProjects(r.Context()); listErr == nil {
				for _, other := range allProjects {
					if other == nil || other.ID == p.ID || other.AgentConfig.DingTalkBot == nil || !other.AgentConfig.DingTalkBot.Enabled {
						continue
					}
					if strings.EqualFold(strings.TrimSpace(other.AgentConfig.DingTalkBot.AppKey), bot.AppKey) {
						writeErr(w, http.StatusBadRequest, "该钉钉机器人 AppKey 已绑定到项目「"+other.Name+"」，每个项目需绑定独立机器人")
						return
					}
				}
			}
		}
		cfg.DingTalkBot = &bot
	}
	if len(cfg.DingTalkGroups) > 0 {
		var normalized []domain.DingTalkGroupBinding
		seen := map[string]bool{}
		for _, g := range cfg.DingTalkGroups {
			g.ConversationID = strings.TrimSpace(g.ConversationID)
			g.Name = strings.TrimSpace(g.Name)
			if g.ConversationID == "" || seen[g.ConversationID] {
				continue
			}
			if g.TriggerMode != "" {
				g.TriggerMode = g.EffectiveTriggerMode()
			}
			seen[g.ConversationID] = true
			normalized = append(normalized, g)
		}
		cfg.DingTalkGroups = normalized
	}
	// Enforce: all models are defined centrally in System Settings; projects may only select existing system model profiles.
	s.cfgMu.RLock()
	validProfiles := s.cfg.LLM.ModelProfiles
	s.cfgMu.RUnlock()
	for field, name := range map[string]string{
		"default":        cfg.Models.Default,
		"dispatcher":     cfg.Models.Dispatcher,
		"ticket":         cfg.Models.Ticket,
		"curator":        cfg.Models.Curator,
		"memory_reflect": cfg.Models.MemoryReflect,
		"vision":         cfg.Models.Vision,
		"ocr":            cfg.Models.OCR,
		"asr":            cfg.Models.ASR,
		"rerank":         cfg.Models.Rerank,
	} {
		if name != "" {
			prof, ok := validProfiles[name]
			if !ok {
				writeErr(w, http.StatusBadRequest, "模型 "+field+" 引用了未在系统配置中定义的模型档位: "+name)
				return
			}
			expected := config.ExpectedKindForRole(field)
			got := prof.EffectiveKind()
			if expected == config.ModelKindVision {
				if got != config.ModelKindVision && got != config.ModelKindLLM {
					writeErr(w, http.StatusBadRequest, "视觉模型只能选择视觉或对话大模型档位: "+name)
					return
				}
			} else if got != expected {
				writeErr(w, http.StatusBadRequest, "模型 "+field+" 的类型与所选档位不匹配: "+name)
				return
			}
		}
	}
	p.AgentConfig = cfg
	p.UpdatedAt = time.Now().UTC()
	if err := s.store.UpdateProject(r.Context(), p); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reconfigureDingTalk()
	writeJSON(w, http.StatusOK, publicProject(p))
}

func (s *Server) handleGetAgentMemory(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	role := domain.AgentRole(chi.URLParam(r, "role"))
	content, err := s.mem.Read(p.Key, role)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	sec := memory.Parse(content)
	writeJSON(w, http.StatusOK, map[string]any{
		"role":      role,
		"content":   content,
		"pinned":    sec.Pinned,
		"learned":   sec.Learned,
		"max_chars": p.AgentConfig.Memory.MaxCharsPerRole,
	})
}

func (s *Server) handlePutAgentMemory(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	role := domain.AgentRole(chi.URLParam(r, "role"))
	var body struct {
		Content string `json:"content"`
		Summary string `json:"summary"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	if body.Summary == "" {
		body.Summary = "web manual update"
	}
	u := auth.CurrentUser(r.Context())
	commit, err := s.mem.SaveHuman(r.Context(), p.Key, role, body.Content, "human:"+u.Username, body.Summary)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	change := &domain.AgentMemoryChange{
		ID:        domain.NewID("mchg"),
		ProjectID: p.ID,
		Role:      role,
		GitCommit: commit,
		Actor:     "human:" + u.Username,
		Summary:   body.Summary,
		CreatedAt: time.Now().UTC(),
	}
	_ = s.store.RecordMemoryChange(r.Context(), change)
	writeJSON(w, http.StatusOK, change)
}

func (s *Server) handleListMemoryChanges(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "id")
	role := domain.AgentRole(chi.URLParam(r, "role"))
	items, err := s.store.ListMemoryChanges(r.Context(), projectID, role)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleTriggerMemoryReflect(w http.ResponseWriter, r *http.Request) {
	role := domain.AgentRole(chi.URLParam(r, "role"))
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "项目不存在")
		return
	}
	s.cfgMu.RLock()
	llmCfg := s.cfg.LLM
	s.cfgMu.RUnlock()
	resolved, err := llm.ResolveModel(domain.AgentRoleMemoryReflect, p.AgentConfig.Models, llmCfg)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "请先配置可用的记忆反思模型")
		return
	}
	if strings.TrimSpace(llmCfg.Providers[resolved.Profile.Provider].APIKey) == "" {
		writeErr(w, http.StatusBadRequest, "请先配置记忆反思模型的供应商凭证")
		return
	}

	var samples []*domain.Ticket
	if role != domain.AgentRoleQA {
		samples, err = s.store.ListTickets(r.Context(), store.TicketFilter{ProjectID: p.ID})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "无法读取工单样本")
			return
		}
		if len(samples) == 0 {
			writeErr(w, http.StatusConflict, "当前项目没有可供反思的工单")
			return
		}
	}
	const maxSamples = 20
	commit, err := curator.New(s.store, s.kb, s.mem, s.llmGateway(llmCfg)).
		ReflectRoleMemory(r.Context(), p, role, samples[:min(len(samples), maxSamples)], resolved.ProfileName)
	if errors.Is(err, store.ErrNotFound) && role == domain.AgentRoleQA {
		writeErr(w, http.StatusConflict, "当前项目没有可供反思的问答记录")
		return
	}
	if errors.Is(err, memory.ErrMemoryChanged) {
		writeErr(w, http.StatusConflict, "反思期间记忆已被修改，请重试")
		return
	}
	if err != nil {
		s.logger.Error("memory reflection failed", "project_id", p.ID, "role", role)
		writeErr(w, http.StatusInternalServerError, "记忆反思失败，请检查模型和记忆变更记录")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"status": "completed", "git_commit": commit, "message": "记忆反思已完成",
	})
}

func (s *Server) handleRollbackAgentMemory(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	role := domain.AgentRole(chi.URLParam(r, "role"))
	var body struct {
		Commit string `json:"commit"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Commit == "" {
		writeErr(w, http.StatusBadRequest, "commit is required")
		return
	}
	newCommit, err := s.mem.Rollback(r.Context(), p.Key, body.Commit)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	u := auth.CurrentUser(r.Context())
	_ = s.store.RecordMemoryChange(r.Context(), &domain.AgentMemoryChange{
		ID:        domain.NewID("mchg"),
		ProjectID: p.ID,
		Role:      role,
		GitCommit: newCommit,
		Actor:     "human:" + u.Username,
		Summary:   "回滚提交 " + body.Commit,
		CreatedAt: time.Now().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]any{"rolled_back": body.Commit, "new_commit": newCommit})
}

func (s *Server) handleListTickets(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	items, err := s.store.ListTickets(r.Context(), store.TicketFilter{
		ProjectID:    q.Get("project_id"),
		Status:       domain.TicketStatus(q.Get("status")),
		HandlingMode: domain.HandlingMode(q.Get("mode")),
		IssueKind:    domain.IssueKind(q.Get("issue_kind")),
		Query:        q.Get("q"),
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleListProjectTickets(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	items, err := s.store.ListTickets(r.Context(), store.TicketFilter{
		ProjectID:    chi.URLParam(r, "id"),
		Status:       domain.TicketStatus(q.Get("status")),
		HandlingMode: domain.HandlingMode(q.Get("mode")),
		IssueKind:    domain.IssueKind(q.Get("issue_kind")),
		Query:        q.Get("q"),
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateTicket(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	var body struct {
		Title        string `json:"title"`
		Summary      string `json:"summary"`
		Priority     string `json:"priority"`
		ReporterName string `json:"reporter_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Title == "" {
		writeErr(w, http.StatusBadRequest, "title is required")
		return
	}
	body.Priority = domain.NormalizePriority(body.Priority)
	num, err := s.store.NextTicketNumber(r.Context(), p.ID, p.Key)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法分配工单编号")
		return
	}
	now := time.Now().UTC()
	snapshots := s.snapshotProjectRepos(r.Context(), p)
	tk := &domain.Ticket{
		ID:             domain.NewID("tkt"),
		ProjectID:      p.ID,
		Number:         num,
		Title:          body.Title,
		Summary:        body.Summary,
		Status:         domain.TicketStatusInvestigating,
		HandlingMode:   domain.HandlingModeAI,
		Kind:           "normal",
		Priority:       body.Priority,
		Category:       "unknown",
		IssueKind:      domain.IssueKindNone,
		ReporterName:   body.ReporterName,
		SourceChannel:  "web",
		RepoSnapshots:  snapshots,
		LastActivityAt: now,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	ev := newTicketEvent(tk.ID, "status_changed", "system", map[string]any{"to": tk.Status, "reason": "ticket created"})
	ev.AgentTrigger = "ticket.created"
	if err := s.store.CreateTicket(r.Context(), tk, ev); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, tk)
}

func (s *Server) handleGetTicket(w http.ResponseWriter, r *http.Request) {
	tk, err := s.store.GetTicket(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "ticket not found")
		return
	}
	writeJSON(w, http.StatusOK, tk)
}

func (s *Server) handleListTicketEvents(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListTicketEvents(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleTicketAction(w http.ResponseWriter, r *http.Request) {
	tk, err := s.store.GetTicket(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "ticket not found")
		return
	}
	var body struct {
		Action            string `json:"action"` // takeover | claim | close | reopen | return_to_ai
		Reason            string `json:"reason"`
		Resolution        string `json:"resolution"`
		HumanConclusionMD string `json:"human_conclusion_md"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	u := auth.CurrentUser(r.Context())
	now := time.Now().UTC()
	from := tk.Status
	var materials *humanCollaborationSummary

	switch body.Action {
	case "takeover", "claim":
		if err := ticket.Transition(tk, domain.TicketStatusHumanHandling, now); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		tk.AssigneeUserID = u.ID
		tk.AssigneeName = u.DisplayName
	case "close":
		switch body.Resolution {
		case "":
			if tk.Resolution == "" {
				tk.Resolution = "manual"
			}
		case "resolved", "unresolved", "duplicate", "invalid":
			tk.Resolution = body.Resolution
		default:
			writeErr(w, http.StatusBadRequest, "请选择有效的处理结果")
			return
		}
		if note := strings.TrimSpace(body.HumanConclusionMD); note != "" {
			tk.HumanConclusionMD = note
		}
		if !ticket.HasConclusion(tk) || ((body.Resolution == "unresolved" || body.Resolution == "duplicate" || body.Resolution == "invalid") && strings.TrimSpace(tk.HumanConclusionMD) == "") {
			writeErr(w, http.StatusBadRequest, "请填写处理结论，说明结果和原因")
			return
		}
		if err := ticket.Transition(tk, domain.TicketStatusClosed, now); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	case "reopen":
		if tk.HandlingMode == domain.HandlingModeHuman && tk.Status != domain.TicketStatusClosed {
			writeErr(w, http.StatusBadRequest, "请使用智能体继续处理")
			return
		}
		if err := ticket.Transition(tk, domain.TicketStatusInvestigating, now); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	case "return_to_ai":
		if tk.HandlingMode != domain.HandlingModeHuman || (from != domain.TicketStatusHumanHandling && from != domain.TicketStatusEscalated) {
			writeErr(w, http.StatusBadRequest, "只有人工处理中的工单可以交回智能体")
			return
		}
		timeline, err := s.store.ListTicketEvents(r.Context(), tk.ID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "无法读取人工处理期间的补充材料")
			return
		}
		summary := summarizeHumanCollaboration(timeline)
		materials = &summary
		if err := ticket.Transition(tk, domain.TicketStatusInvestigating, now); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	default:
		writeErr(w, http.StatusBadRequest, "unsupported action: "+body.Action)
		return
	}

	payload := map[string]any{
		"action":        body.Action,
		"from":          from,
		"to":            tk.Status,
		"handling_mode": tk.HandlingMode,
		"reason":        body.Reason,
	}
	if body.Action == "close" {
		payload["resolution"] = tk.Resolution
		payload["human_conclusion_md"] = tk.HumanConclusionMD
	}
	if materials != nil {
		payload["human_collaboration"] = materials
	}
	ev := newTicketEvent(tk.ID, "status_changed", "human:"+u.Username, payload)
	if tk.Status == domain.TicketStatusInvestigating {
		ev.AgentTrigger = "ticket." + body.Action
	}
	if err := s.store.UpdateTicket(r.Context(), tk, ev); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeErr(w, http.StatusConflict, "工单已更新，请刷新后重试")
		} else {
			writeErr(w, http.StatusInternalServerError, "保存工单失败")
		}
		return
	}
	if tk.Status == domain.TicketStatusClosed {
		s.TriggerCurateClosedTicket(tk.ID)
	}

	writeJSON(w, http.StatusOK, tk)
}

// handleTechAssistReply stores collaboration materials and queues AI when it is in charge.
func (s *Server) handleTechAssistReply(w http.ResponseWriter, r *http.Request) {
	tk, err := s.store.GetTicket(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "ticket not found")
		return
	}
	now := time.Now().UTC()
	if err := ticket.ApplyCollaboration(tk, now); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	u := auth.CurrentUser(r.Context())
	resumesAgent := tk.HandlingMode == domain.HandlingModeAI
	s.cfgMu.RLock()
	dataDir := s.cfg.Storage.DataDir
	s.cfgMu.RUnlock()

	var contentMD string
	var uploadedFiles []string

	var savedPaths []string
	committed := false
	defer func() {
		if !committed {
			for _, path := range savedPaths {
				_ = os.Remove(path)
			}
		}
	}()
	r.Body = http.MaxBytesReader(w, r.Body, 64<<20)
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				writeErr(w, http.StatusRequestEntityTooLarge, "协助内容超过 64 MiB")
			} else {
				writeErr(w, http.StatusBadRequest, "无法解析协助附件")
			}
			return
		}
		defer r.MultipartForm.RemoveAll()
		contentMD = r.FormValue("content_md")
		assistDir := filepath.Join(dataDir, "attachments", tk.ID, "tech_assist")
		for _, fh := range r.MultipartForm.File["files"] {
			if err := os.MkdirAll(assistDir, 0o755); err != nil {
				writeErr(w, http.StatusInternalServerError, "无法创建协助附件目录")
				return
			}
			if !validSinglePathName(fh.Filename) {
				writeErr(w, http.StatusBadRequest, "无效的附件名称")
				return
			}
			src, err := fh.Open()
			if err != nil {
				writeErr(w, http.StatusBadRequest, "无法读取协助附件")
				return
			}
			name := domain.NewID("file") + "_" + filepath.Base(fh.Filename)
			path := filepath.Join(assistDir, name)
			dst, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				_ = src.Close()
				writeErr(w, http.StatusInternalServerError, "无法保存协助附件")
				return
			}
			savedPaths = append(savedPaths, path)
			_, copyErr := io.Copy(dst, src)
			permissionErr := dst.Chown(-1, sandbox.SharedGroupID())
			if permissionErr == nil {
				permissionErr = dst.Chmod(0o640)
			}
			closeErr := dst.Close()
			_ = src.Close()
			if copyErr != nil || permissionErr != nil || closeErr != nil {
				writeErr(w, http.StatusInternalServerError, "无法写入协助附件")
				return
			}
			uploadedFiles = append(uploadedFiles, name)
		}
	} else {
		var body struct {
			ContentMD string   `json:"content_md"`
			Files     []string `json:"files,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid body")
			return
		}
		contentMD = body.ContentMD
		for _, name := range body.Files {
			file, _, err := openTechAssistFile(dataDir, tk.ID, name)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "附件不存在或不属于此工单")
				return
			}
			_ = file.Close()
			uploadedFiles = append(uploadedFiles, name)
		}
	}

	if strings.TrimSpace(contentMD) == "" && len(uploadedFiles) == 0 {
		writeErr(w, http.StatusBadRequest, "请填写补充说明或上传协助文件")
		return
	}

	if resumesAgent {
		tk.TechAssistPrompt = ""
	}
	ev := newTicketEvent(tk.ID, "tech_assist_replied", "human:"+u.Username, map[string]any{
		"user_name":     u.DisplayName,
		"content_md":    contentMD,
		"files":         uploadedFiles,
		"resumes_agent": resumesAgent,
	})
	if resumesAgent {
		ev.AgentTrigger = "ticket.tech_assist_replied"
	}
	if err := s.store.UpdateTicket(r.Context(), tk, ev); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeErr(w, http.StatusConflict, "工单已更新，请刷新后重试")
		} else {
			writeErr(w, http.StatusInternalServerError, "保存工单失败")
		}
		return
	}

	committed = true
	confirmation := "已提交补充，恢复智能体处理时将一并交给智能体"
	if resumesAgent {
		confirmation = "已提交补充并安排智能体继续排查"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ticket":         tk,
		"uploaded_files": uploadedFiles,
		"message":        confirmation,
	})
}

func (s *Server) handleMarkFixed(w http.ResponseWriter, r *http.Request) {
	tk, err := s.store.GetTicket(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "ticket not found")
		return
	}
	var body struct {
		FixedVersion   string `json:"fixed_version"`
		FixRef         string `json:"fix_ref"`
		NoteMD         string `json:"note_md"`
		NotifyReporter bool   `json:"notify_reporter"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	u := auth.CurrentUser(r.Context())
	now := time.Now().UTC()
	if err := ticket.MarkConfirmedIssueFixed(tk, strings.TrimSpace(body.FixedVersion), strings.TrimSpace(body.FixRef), u.DisplayName, now); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if note := strings.TrimSpace(body.NoteMD); note != "" {
		tk.HumanConclusionMD = note
	}
	ev := newTicketEvent(tk.ID, "issue_fixed", "human:"+u.Username, map[string]any{
		"fixed_version":   tk.FixedVersion,
		"fix_ref":         tk.FixRef,
		"note_md":         body.NoteMD,
		"notify_reporter": body.NotifyReporter,
	})
	if err := s.store.UpdateTicket(r.Context(), tk, ev); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeErr(w, http.StatusConflict, "工单已更新，请刷新后重试")
		} else {
			writeErr(w, http.StatusInternalServerError, "保存工单失败")
		}
		return
	}
	if body.NotifyReporter {
		if prj, prjErr := s.store.GetProject(r.Context(), tk.ProjectID); prjErr == nil {
			notifyCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			s.NotifyTicket(notifyCtx, prj, tk, notify.KindIssueConfirmed, "fixed", "缺陷已标记修复，解决版本: "+tk.FixedVersion)
			cancel()
		}
	}
	s.TriggerCurateClosedTicket(tk.ID)

	writeJSON(w, http.StatusOK, tk)
}

func (s *Server) handlePutHumanConclusion(w http.ResponseWriter, r *http.Request) {
	tk, err := s.store.GetTicket(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "ticket not found")
		return
	}
	var body struct {
		ConclusionMD string `json:"human_conclusion_md"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	conclusion := strings.TrimSpace(body.ConclusionMD)
	if conclusion == "" {
		writeErr(w, http.StatusBadRequest, "请填写人工结论")
		return
	}
	u := auth.CurrentUser(r.Context())
	tk.HumanConclusionMD = conclusion
	tk.UpdatedAt = time.Now().UTC()
	ev := newTicketEvent(tk.ID, "conclusion_set", "human:"+u.Username, map[string]any{"kind": "human", "human_conclusion_md": conclusion})
	if err := s.store.UpdateTicket(r.Context(), tk, ev); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeErr(w, http.StatusConflict, "工单已更新，请刷新后重试")
		} else {
			writeErr(w, http.StatusInternalServerError, "保存工单失败")
		}
		return
	}

	writeJSON(w, http.StatusOK, tk)
}

func (s *Server) handleExportTicket(w http.ResponseWriter, r *http.Request) {
	ticketID := chi.URLParam(r, "id")
	tk, err := s.store.GetTicket(r.Context(), ticketID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "ticket not found")
		return
	}
	s.cfgMu.RLock()
	dataDir := s.cfg.Storage.DataDir
	s.cfgMu.RUnlock()

	filename := tk.Number + "_" + time.Now().UTC().Format("20060102") + ".zip"
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	if _, err := ticket.ExportZip(r.Context(), s.store, dataDir, ticketID, w); err != nil {
		s.logger.Error("export ticket zip failed", "ticket_id", ticketID, "error", err)
	}
}

func (s *Server) handleListAgentRuns(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListAgentRuns(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleListAgentEvents(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListAgentEvents(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleStreamAgentEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	runID := chi.URLParam(r, "id")
	_, err := s.store.GetAgentRunProjectID(r.Context(), runID)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "运行记录不存在")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取运行记录")
		return
	}

	ch, unsubscribe := s.sse.Subscribe(runID)
	defer unsubscribe()
	existing, err := s.store.ListAgentEvents(r.Context(), runID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取运行事件")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	flusher.Flush()

	lastSeq := 0
	for _, ev := range existing {
		if ev.ID == r.Header.Get("Last-Event-ID") {
			lastSeq = ev.Seq
			break
		}
	}
	send := func(ev *domain.AgentEvent) {
		if ev.Seq > lastSeq {
			writeSSEEvent(w, flusher, ev)
			lastSeq = ev.Seq
		}
	}
	for _, ev := range existing {
		send(ev)
	}

	cookie, _ := r.Cookie(auth.CookieName)
	heartbeat := time.NewTicker(10 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if _, ok := s.auth.Resolve(r.Context(), cookie.Value); !ok {
				return
			}
			persisted, err := s.store.ListAgentEvents(r.Context(), runID)
			if err != nil {
				return
			}
			for _, ev := range persisted {
				send(ev)
			}
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case ev := <-ch:
			// A gap can occur if the subscriber buffer was full. Replay from the store.
			if ev.Seq > lastSeq+1 {
				persisted, err := s.store.ListAgentEvents(r.Context(), runID)
				if err != nil {
					return
				}
				for _, recorded := range persisted {
					send(recorded)
				}
			}
			send(ev)
		}
	}
}

const embeddingChangedWarning = "全局向量嵌入模型已修改，已有向量索引将失效并需要重新构建"

type providerUpdateInput struct {
	Name      string `json:"name,omitempty"`
	BaseURL   string `json:"base_url"`
	APIKeyEnv string `json:"api_key_env,omitempty"`
	APIKey    string `json:"api_key,omitempty"`
}

type llmConfigUpdateInput struct {
	DefaultModelProfile string                         `json:"default_model_profile"`
	RoleDefaultProfiles map[string]string              `json:"role_default_profiles"`
	Providers           map[string]providerUpdateInput `json:"providers"`
	ModelProfiles       map[string]config.ModelProfile `json:"model_profiles"`
}

func sameEmbedding(current, updated config.LLMConfig) bool {
	beforeName := strings.TrimSpace(current.RoleDefaultProfiles[config.EmbeddingRole])
	afterName := strings.TrimSpace(updated.RoleDefaultProfiles[config.EmbeddingRole])
	if beforeName != afterName {
		return false
	}
	if beforeName == "" {
		return true
	}
	before := current.ModelProfiles[beforeName]
	after := updated.ModelProfiles[afterName]
	return before.Provider == after.Provider &&
		before.Model == after.Model &&
		before.Dims == after.Dims &&
		current.Providers[before.Provider].BaseURL == updated.Providers[after.Provider].BaseURL
}

func validateLLMConfig(cfg config.LLMConfig) error {
	for name, prof := range cfg.ModelProfiles {
		if !config.ValidModelKind(prof.Kind) {
			return fmt.Errorf("模型档位 %s 的类型无效: %s", name, prof.Kind)
		}
		if prof.MaxContext < 0 || prof.Dims < 0 {
			return fmt.Errorf("模型档位 %s 的数值参数不能为负数", name)
		}
	}
	if def := strings.TrimSpace(cfg.DefaultModelProfile); def != "" {
		prof, ok := cfg.ModelProfiles[def]
		if !ok {
			return fmt.Errorf("默认对话模型档位不存在: %s", def)
		}
		if prof.EffectiveKind() != config.ModelKindLLM {
			return fmt.Errorf("默认对话模型只能选择对话大模型档位: %s", def)
		}
	}
	for role, profName := range cfg.RoleDefaultProfiles {
		profName = strings.TrimSpace(profName)
		if profName == "" {
			continue
		}
		prof, ok := cfg.ModelProfiles[profName]
		if !ok {
			return fmt.Errorf("角色 %s 绑定了不存在的模型档位: %s", role, profName)
		}
		expected := config.ExpectedKindForRole(role)
		got := prof.EffectiveKind()
		if expected == config.ModelKindVision {
			if got != config.ModelKindVision && got != config.ModelKindLLM {
				return fmt.Errorf("视觉理解模型只能选择视觉或对话大模型档位: %s", profName)
			}
		} else if got != expected {
			return fmt.Errorf("角色 %s 与模型档位 %s 的类型不匹配", role, profName)
		}
	}
	return nil
}

func (s *Server) handleGetSystemDefaults(w http.ResponseWriter, _ *http.Request) {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"llm":     s.cfg.LLM.Sanitized(),
		"sandbox": s.cfg.Sandbox,
	})
}

func (s *Server) handleUpdateSystemDefaults(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DefaultModelProfile string            `json:"default_model_profile"`
		RoleDefaultProfiles map[string]string `json:"role_default_profiles"`
		DefaultSandboxImage string            `json:"default_sandbox_image"`
		RunAs               string            `json:"run_as"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	s.cfgMu.Lock()
	updated := s.cfg.LLM
	if body.DefaultModelProfile != "" {
		updated.DefaultModelProfile = body.DefaultModelProfile
	}
	if body.RoleDefaultProfiles != nil {
		updated.RoleDefaultProfiles = body.RoleDefaultProfiles
	}
	if err := validateLLMConfig(updated); err != nil {
		s.cfgMu.Unlock()
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	embeddingChanged := !sameEmbedding(s.cfg.LLM, updated)
	s.cfg.LLM = updated
	if body.DefaultSandboxImage != "" {
		s.cfg.Sandbox.DefaultImage = body.DefaultSandboxImage
	}
	if body.RunAs != "" {
		s.cfg.Sandbox.RunAs = body.RunAs
	}
	outLLM := s.cfg.LLM.Sanitized()
	outSbx := s.cfg.Sandbox
	persistErr := config.SaveRuntimeConfig(s.cfg.Storage.DataDir, s.cfg)
	s.cfgMu.Unlock()
	if persistErr != nil {
		s.logger.Warn("persist system defaults failed", "error", persistErr)
	}
	resp := map[string]any{"llm": outLLM, "sandbox": outSbx, "embedding_changed": embeddingChanged}
	if embeddingChanged {
		resp["warnings"] = []string{embeddingChangedWarning}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGetSystemConfig(w http.ResponseWriter, _ *http.Request) {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	writeJSON(w, http.StatusOK, s.systemConfigBody(false))
}

type channelConfigUpdateInput struct {
	config.ChannelConfig
	NewDingTalkAppSecret string `json:"dingtalk_app_secret"`
}

func (s *Server) handleUpdateSystemConfig(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Server    *publicServerConfig       `json:"server"`
		LLM       *llmConfigUpdateInput     `json:"llm"`
		Media     *config.MediaConfig       `json:"media"`
		Sandbox   *config.SandboxConfig     `json:"sandbox"`
		Channel   *channelConfigUpdateInput `json:"channel"`
		Harness   *config.HarnessConfig     `json:"harness"`
		Notify    *config.NotifyConfig      `json:"notify"`
		Retention *config.RetentionConfig   `json:"retention"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid config payload: "+err.Error())
		return
	}
	var publicBase string
	if body.Server != nil {
		var err error
		publicBase, err = config.NormalizePublicBaseURL(body.Server.PublicBaseURL)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	s.cfgMu.Lock()
	embeddingChanged := false
	if body.LLM != nil {
		updated := s.cfg.LLM
		if body.LLM.DefaultModelProfile != "" {
			updated.DefaultModelProfile = body.LLM.DefaultModelProfile
		}
		if body.LLM.RoleDefaultProfiles != nil {
			updated.RoleDefaultProfiles = body.LLM.RoleDefaultProfiles
		}
		if body.LLM.Providers != nil {
			providers := make(map[string]config.ProviderConfig, len(body.LLM.Providers))
			for k, p := range body.LLM.Providers {
				apiKey := strings.TrimSpace(p.APIKey)
				if apiKey == "" {
					if prev, ok := s.cfg.LLM.Providers[k]; ok {
						apiKey = prev.APIKey
					}
				}
				if apiKey == "" && strings.TrimSpace(p.APIKeyEnv) != "" {
					apiKey = os.Getenv(strings.TrimSpace(p.APIKeyEnv))
				}
				providers[k] = config.ProviderConfig{
					Name:      strings.TrimSpace(p.Name),
					BaseURL:   strings.TrimSpace(p.BaseURL),
					APIKeyEnv: strings.TrimSpace(p.APIKeyEnv),
					APIKey:    apiKey,
					HasAPIKey: apiKey != "",
				}
			}
			updated.Providers = providers
		}
		if body.LLM.ModelProfiles != nil {
			profiles := make(map[string]config.ModelProfile, len(body.LLM.ModelProfiles))
			for k, prof := range body.LLM.ModelProfiles {
				prof.Kind = prof.EffectiveKind()
				profiles[k] = prof
			}
			updated.ModelProfiles = profiles
		}
		if err := validateLLMConfig(updated); err != nil {
			s.cfgMu.Unlock()
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		embeddingChanged = !sameEmbedding(s.cfg.LLM, updated)
		s.cfg.LLM = updated
	}
	if body.Server != nil {
		s.cfg.Server.PublicBaseURL = publicBase
	}
	if body.Media != nil {
		s.cfg.Media = *body.Media
	}
	if body.Sandbox != nil {
		s.cfg.Sandbox = *body.Sandbox
	}
	if body.Channel != nil {
		mode := strings.ToLower(strings.TrimSpace(body.Channel.DingTalkBotMode))
		if mode == "" {
			mode = "http"
		}
		if mode != "http" && mode != "stream" {
			s.cfgMu.Unlock()
			writeErr(w, http.StatusBadRequest, "dingtalk_bot_mode 仅支持 http 或 stream")
			return
		}
		ch := body.Channel.ChannelConfig
		ch.DingTalkBotMode = mode
		ch.DingTalkAppKey = strings.TrimSpace(ch.DingTalkAppKey)
		ch.DingTalkRobotCode = strings.TrimSpace(ch.DingTalkRobotCode)
		if sec := strings.TrimSpace(body.Channel.NewDingTalkAppSecret); sec != "" {
			ch.DingTalkAppSecret = sec
		} else {
			ch.DingTalkAppSecret = s.cfg.Channel.DingTalkAppSecret
		}
		ch.DingTalkOpenAPIBase = s.cfg.Channel.DingTalkOpenAPIBase
		ch.HasDingTalkAppSecret = strings.TrimSpace(ch.DingTalkAppSecret) != ""
		s.cfg.Channel = ch
	}
	if body.Harness != nil {
		s.cfg.Harness = *body.Harness
	}
	if body.Notify != nil {
		body.Notify.SMTPPassword = s.cfg.Notify.SMTPPassword
		s.cfg.Notify = *body.Notify
		s.notifier = newNotifyService(s.cfg.Notify)
	}
	if body.Retention != nil {
		s.cfg.Retention = *body.Retention
	}
	resp := s.systemConfigBody(embeddingChanged)
	persistErr := config.SaveRuntimeConfig(s.cfg.Storage.DataDir, s.cfg)
	s.cfgMu.Unlock()
	if persistErr != nil {
		s.logger.Warn("persist system config failed", "error", persistErr)
	}
	if body.Channel != nil {
		s.reconfigureDingTalk()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleResetSystemConfig(w http.ResponseWriter, _ *http.Request) {
	def := config.Default()
	s.cfgMu.Lock()
	embeddingChanged := !sameEmbedding(s.cfg.LLM, def.LLM)
	s.cfg.LLM = def.LLM
	s.cfg.Media = def.Media
	s.cfg.Sandbox = def.Sandbox
	def.Channel.DingTalkOpenAPIBase = s.cfg.Channel.DingTalkOpenAPIBase
	s.cfg.Channel = def.Channel
	s.cfg.Harness = def.Harness
	def.Notify.SMTPPassword = s.cfg.Notify.SMTPPassword
	s.cfg.Notify = def.Notify
	s.notifier = newNotifyService(s.cfg.Notify)
	s.cfg.Retention = def.Retention
	resp := s.systemConfigBody(embeddingChanged)
	persistErr := config.SaveRuntimeConfig(s.cfg.Storage.DataDir, s.cfg)
	s.cfgMu.Unlock()
	if persistErr != nil {
		s.logger.Warn("persist reset system config failed", "error", persistErr)
	}
	s.reconfigureDingTalk()
	writeJSON(w, http.StatusOK, resp)
}

type publicServerConfig struct {
	PublicBaseURL        string `json:"public_base_url"`
	DefaultPublicBaseURL string `json:"default_public_base_url,omitempty"`
}

// systemConfigBody copies the in-memory settings for JSON. Caller holds cfgMu.
// Session secret, database URL, and provider keys stay out of the payload.
func (s *Server) systemConfigBody(embeddingChanged bool) map[string]any {
	ch := s.cfg.Channel
	ch.HasDingTalkAppSecret = strings.TrimSpace(ch.DingTalkAppSecret) != ""
	resp := map[string]any{
		"server": publicServerConfig{
			PublicBaseURL:        s.cfg.Server.PublicBaseURL,
			DefaultPublicBaseURL: config.DefaultPublicBaseURL(s.cfg.Server.Addr),
		},
		"llm":               s.cfg.LLM.Sanitized(),
		"media":             s.cfg.Media,
		"sandbox":           s.cfg.Sandbox,
		"channel":           ch,
		"harness":           s.cfg.Harness,
		"notify":            s.cfg.Notify,
		"retention":         s.cfg.Retention,
		"embedding_changed": embeddingChanged,
	}
	if embeddingChanged {
		resp["warnings"] = []string{embeddingChangedWarning}
	}
	return resp
}

func (s *Server) handleCheckSandbox(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Image string `json:"image"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	rep := s.sandbox.CheckEnvironment(r.Context(), body.Image)
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleKBTree(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	items, err := s.kb.ListTree(p.Key)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleKBRead(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	path := r.URL.Query().Get("path")
	content, meta, err := s.kb.Read(p.Key, path)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": path, "meta": meta, "content": content})
}

func (s *Server) handleKBWrite(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	var body struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Reason  string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Path == "" {
		writeErr(w, http.StatusBadRequest, "path and content are required")
		return
	}
	if body.Reason == "" {
		body.Reason = "web edit"
	}
	u := auth.CurrentUser(r.Context())
	commit, err := s.kb.Write(p.Key, body.Path, body.Content, "human:"+u.Username, body.Reason)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": body.Path, "git_commit": commit})
}

func (s *Server) handleKBDelete(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	path := r.URL.Query().Get("path")
	u := auth.CurrentUser(r.Context())
	commit, err := s.kb.Delete(p.Key, path, "human:"+u.Username, "web delete")
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": path, "git_commit": commit})
}

func (s *Server) handleKBSearch(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	var body struct {
		Query             string `json:"query"`
		TopK              int    `json:"top_k"`
		IncludeDeprecated bool   `json:"include_deprecated"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	items, err := s.kb.Search(p.Key, body.Query, body.TopK, body.IncludeDeprecated)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleKBHistory(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	items, err := s.kb.History(p.Key, 30)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleKBRollback(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	var body struct {
		Commit string `json:"commit"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Commit == "" {
		writeErr(w, http.StatusBadRequest, "commit is required")
		return
	}
	u := auth.CurrentUser(r.Context())
	newCommit, err := s.kb.Rollback(p.Key, body.Commit, "human:"+u.Username)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rolled_back": body.Commit, "new_commit": newCommit})
}

func (s *Server) handleKBImport(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}

	s.cfgMu.RLock()
	llmCfg := s.cfg.LLM
	chCfg := s.cfg.Channel
	dataDir := s.cfg.Storage.DataDir
	harness := s.cfg.Harness
	s.cfgMu.RUnlock()

	resolved, err := llm.ResolveModel(domain.AgentRoleCurator, p.AgentConfig.Models, llmCfg)
	if err != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 4<<20))
		writeErr(w, http.StatusBadRequest, "未解析到可用的迁移模型，请先在系统设置配置模型档位: "+err.Error())
		return
	}
	prov, ok := llmCfg.Providers[resolved.Profile.Provider]
	if !ok {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 4<<20))
		writeErr(w, http.StatusBadRequest, "模型供应商 "+resolved.Profile.Provider+" 未在系统设置中定义")
		return
	}
	if strings.TrimSpace(prov.APIKey) == "" {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 4<<20))
		writeErr(w, http.StatusBadRequest, "模型供应商 "+resolved.Profile.Provider+" 未配置 API Key，请先在系统设置中配置凭证后再执行知识库迁移")
		return
	}

	if err := r.ParseMultipartForm(128 << 20); err != nil {
		writeErr(w, http.StatusBadRequest, "解析上传文件失败: "+err.Error())
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "请上传 .zip 格式的知识库压缩包")
		return
	}
	defer file.Close()

	filename := filepath.Base(header.Filename)
	if !strings.HasSuffix(strings.ToLower(filename), ".zip") {
		writeErr(w, http.StatusBadRequest, "仅支持上传 .zip 压缩包")
		return
	}

	jobID := domain.NewID("kbimp")
	importDir := filepath.Join(dataDir, "kb_imports", jobID)
	srcDir := filepath.Join(importDir, "src")
	zipPath := filepath.Join(importDir, "archive.zip")
	if err := os.MkdirAll(importDir, 0o755); err != nil {
		writeErr(w, http.StatusInternalServerError, "创建导入暂存目录失败: "+err.Error())
		return
	}
	cleanupOnErr := func() { _ = os.RemoveAll(importDir) }

	dst, err := os.Create(zipPath)
	if err != nil {
		cleanupOnErr()
		writeErr(w, http.StatusInternalServerError, "保存压缩包失败: "+err.Error())
		return
	}
	writtenSize, copyErr := io.Copy(dst, file)
	_ = dst.Close()
	if copyErr != nil {
		cleanupOnErr()
		writeErr(w, http.StatusInternalServerError, "写入压缩包失败: "+copyErr.Error())
		return
	}

	limits := kbmigrator.ExtractLimits{
		MaxBytes:            int64(chCfg.MaxArchiveExtractMB) << 20,
		MaxFiles:            chCfg.MaxArchiveExtractFiles,
		MaxCompressionRatio: chCfg.MaxArchiveCompressionRatio,
	}
	var srcFiles []domain.KBImportSourceFile
	var warnings []string
	if s.sandbox != nil {
		srcFiles, warnings, err = kbmigrator.ExtractArchiveForWorkspace(zipPath, srcDir, limits)
	} else {
		srcFiles, warnings, err = kbmigrator.ExtractArchive(zipPath, srcDir, limits)
	}
	if err != nil {
		cleanupOnErr()
		writeErr(w, http.StatusBadRequest, "解析知识库压缩包失败: "+err.Error())
		return
	}

	u := auth.CurrentUser(r.Context())
	job := &domain.KBImportJob{
		ID:           jobID,
		ProjectID:    p.ID,
		Filename:     filename,
		ArchiveSize:  writtenSize,
		Instructions: strings.TrimSpace(r.FormValue("instructions")),
		Model:        resolved.Profile.Model,
		Status:       domain.KBImportStatusQueued,
		Actor:        "human:" + u.Username,
		SourceFiles:  srcFiles,
		Warnings:     warnings,
		CreatedAt:    time.Now().UTC(),
	}
	if err := s.store.CreateKBImportJob(r.Context(), job); err != nil {
		cleanupOnErr()
		writeErr(w, http.StatusInternalServerError, "创建迁移任务失败: "+err.Error())
		return
	}

	s.cfgMu.RLock()
	sbxCfg := s.cfg.Sandbox
	s.cfgMu.RUnlock()

	gateway := s.llmGateway(llmCfg)
	migrator := kbmigrator.New(s.store, s.kb, gateway, s.sse.Publish)
	kbLimits := p.AgentConfig.KBMigrator.Resolved()
	go func() {
		workspaceDir := filepath.Join(dataDir, "workspaces", job.ID)
		defer func() {
			_ = os.RemoveAll(importDir)
			_ = os.RemoveAll(workspaceDir)
		}()
		runCtx, cancel := context.WithTimeout(context.Background(), time.Duration(kbLimits.MaxMinutesPerRun)*time.Minute)
		defer cancel()

		var extraTools []tool.Tool
		workspaceMode := false
		if s.sandbox != nil {
			mounts := sandbox.MountSpec{
				WorkspaceDir: workspaceDir,
				ExtraReadOnly: []sandbox.ReadOnlyMount{
					{Name: "import", HostPath: srcDir},
				},
			}
			if kbDir := filepath.Join(dataDir, "kb", strings.ToUpper(p.Key)); isExistingDir(kbDir) {
				mounts.KBDir = kbDir
			}
			spec := sandbox.ContainerSpec{
				ProjectKey: strings.ToUpper(p.Key),
				AgentID:    job.ID,
				Image:      p.AgentConfig.Sandbox.Image,
				RunAs:      sbxCfg.RunAs,
				CPUs:       sbxCfg.DefaultCPU,
				MemoryMB:   sbxCfg.DefaultMemoryMB,
				PidsLimit:  sbxCfg.DefaultPidsLimit,
				Mounts:     mounts,
			}
			if sbxErr := s.sandbox.StartContainer(runCtx, spec); sbxErr == nil {
				containerName := spec.Name()
				defer func() {
					stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer stopCancel()
					if stopErr := s.sandbox.StopContainer(stopCtx, containerName); stopErr != nil {
						s.logger.Warn("stop kb migration sandbox container failed", "container", containerName, "error", stopErr)
					}
				}()
				bridge := tools.NewFSBridge(mounts, containerName, s.sandbox)
				applyBashLimits(bridge, sbxCfg)
				extraTools = tools.StandardToolset(bridge)
				workspaceMode = true
			} else {
				s.logger.Warn("kb migration sandbox container unavailable, falling back to legacy tools", "job_id", job.ID, "error", sbxErr)
			}
		}

		s.logger.Info("kb migration agent started", "job_id", job.ID, "project_id", p.ID, "files", len(srcFiles), "model", resolved.Profile.Model, "workspace_mode", workspaceMode)
		doneJob, runErr := migrator.Run(runCtx, kbmigrator.MigrateRequest{
			Job:              job,
			Project:          p,
			SourceDir:        srcDir,
			ProfileName:      resolved.ProfileName,
			ModelName:        resolved.Profile.Model,
			MaxContextTokens: resolved.Profile.MaxContext,
			KeepRecentTokens: harness.CompactionKeepRecentTokens,
			TriggerRatio:     harness.CompactionTriggerRatio,
			WorkspaceMode:    workspaceMode,
			ExtraTools:       extraTools,
		})
		if runErr != nil {
			s.logger.Error("kb migration agent failed", "job_id", job.ID, "project_id", p.ID, "error", runErr)
			return
		}
		s.logger.Info("kb migration agent completed", "job_id", doneJob.ID, "project_id", p.ID, "written", len(doneJob.WrittenDocs), "skipped", len(doneJob.SkippedItems))
	}()

	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleListKBImports(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	items, err := s.store.ListKBImportJobs(r.Context(), p.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleGetKBImport(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "id")
	job, err := s.store.GetKBImportJob(r.Context(), chi.URLParam(r, "job_id"))
	if err != nil || job.ProjectID != projectID {
		writeErr(w, http.StatusNotFound, "kb import job not found")
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func newTicketEvent(ticketID, typ, actor string, payload any) *domain.TicketEvent {
	raw, _ := json.Marshal(payload)
	return &domain.TicketEvent{
		ID:        domain.NewID("tevt"),
		TicketID:  ticketID,
		Type:      typ,
		Actor:     actor,
		Payload:   raw,
		CreatedAt: time.Now().UTC(),
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
