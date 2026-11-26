package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"mendora/internal/agents/kbmigrator"
	"mendora/internal/auth"
	"mendora/internal/channel/dingtalk"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/harness/llm"
	"mendora/internal/harness/memory"
	"mendora/internal/harness/sandbox"
	"mendora/internal/knowledge/builtin"
	"mendora/internal/store"
	"mendora/internal/ticket"
	"mendora/web"
)

type Server struct {
	cfgMu   sync.RWMutex
	cfg     *config.Config
	store   store.Store
	auth    *auth.Service
	mem     *memory.Manager
	kb      *builtin.Service
	sandbox *sandbox.Manager
	sse     *SSEBroker
	logger  *slog.Logger
}

func NewServer(cfg *config.Config, st store.Store, authSvc *auth.Service, mem *memory.Manager, kb *builtin.Service, sbx *sandbox.Manager, logger *slog.Logger) *Server {
	return &Server{
		cfg:     cfg,
		store:   st,
		auth:    authSvc,
		mem:     mem,
		kb:      kb,
		sandbox: sbx,
		sse:     NewSSEBroker(),
		logger:  logger,
	}
}

func (s *Server) Router() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Recoverer)
	r.Use(corsMiddleware)

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "time": time.Now().UTC()})
	})

	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/login", s.handleLogin)
		r.Post("/auth/logout", s.handleLogout)
		r.Post("/webhooks/dingtalk/{project_id}", s.handleDingTalkWebhook)

		r.Group(func(r chi.Router) {
			r.Use(s.auth.RequireAuth)

			r.Get("/me", s.handleMe)

			// Projects & Agent Settings
			r.Get("/projects", s.handleListProjects)
			r.Post("/projects", s.handleCreateProject)
			r.Get("/projects/{id}", s.handleGetProject)
			r.Put("/projects/{id}/profile", s.handleUpdateProjectProfile)
			r.Put("/projects/{id}/agent-config", s.handleUpdateAgentConfig)

			// Agent Private Memory (Role Memory)
			r.Get("/projects/{id}/agent-memory/{role}", s.handleGetAgentMemory)
			r.Put("/projects/{id}/agent-memory/{role}", s.handlePutAgentMemory)
			r.Get("/projects/{id}/agent-memory/{role}/changes", s.handleListMemoryChanges)
			r.Post("/projects/{id}/agent-memory/{role}/reflect", s.handleTriggerMemoryReflect)
			r.Post("/projects/{id}/agent-memory/{role}/rollback", s.handleRollbackAgentMemory)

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
			r.Get("/projects/{id}/tickets", s.handleListProjectTickets)
			r.Post("/projects/{id}/tickets", s.handleCreateTicket)
			r.Get("/tickets/{id}", s.handleGetTicket)
			r.Get("/tickets/{id}/timeline", s.handleListTicketEvents)
			r.Post("/tickets/{id}/actions", s.handleTicketAction)
			r.Post("/tickets/{id}/tech-assist", s.handleTechAssistReply)
			r.Post("/tickets/{id}/mark-fixed", s.handleMarkFixed)
			r.Put("/tickets/{id}/human-conclusion", s.handlePutHumanConclusion)
			r.Get("/tickets/{id}/export", s.handleExportTicket)

			// Agent Runs & SSE
			r.Get("/tickets/{id}/agent/runs", s.handleListAgentRuns)
			r.Get("/agent-runs/{id}/events", s.handleListAgentEvents)
			r.Get("/agent-runs/{id}/stream", s.handleStreamAgentEvents)

			// System defaults, full config & sandbox check
			r.Get("/system/defaults", s.handleGetSystemDefaults)
			r.Put("/system/defaults", s.handleUpdateSystemDefaults)
			r.Get("/system/config", s.handleGetSystemConfig)
			r.Put("/system/config", s.handleUpdateSystemConfig)
			r.Post("/system/config/reset", s.handleResetSystemConfig)
			r.Post("/system/sandboxes/check", s.handleCheckSandbox)
		})
	})

	if spa := web.SPAHandler(); spa != nil {
		r.NotFound(spa.ServeHTTP)
	}

	return r
}

func (s *Server) handleDingTalkWebhook(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "project_id")
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "read body failed")
		return
	}
	msg, _, err := dingtalk.ParseBotCallback(raw)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid dingtalk callback: "+err.Error())
		return
	}
	s.logger.Info("dingtalk callback received",
		"project_id", projectID, "conv", msg.ConvPlatformID, "msg_id", msg.PlatformMsgID,
		"sender", msg.SenderName, "mentions_bot", msg.MentionsBot)
	writeJSON(w, http.StatusOK, map[string]any{"accepted": true, "msg_id": msg.PlatformMsgID})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	u, tok, err := s.auth.Login(r.Context(), body.Username, body.Password)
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

func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListProjects(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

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
	if err := s.store.CreateProject(r.Context(), p); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeErr(w, http.StatusConflict, "project key already exists")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, p)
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
	writeJSON(w, http.StatusOK, map[string]any{"project": p, "resolved_models": resolved})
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
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleUpdateAgentConfig(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	var cfg domain.ProjectAgentConfig
	if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid agent config")
		return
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
		"embedding":      cfg.Models.Embedding,
		"rerank":         cfg.Models.Rerank,
	} {
		if name != "" {
			if _, ok := validProfiles[name]; !ok {
				writeErr(w, http.StatusBadRequest, "模型 "+field+" 引用了未在系统配置中定义的模型档位: "+name)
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
	writeJSON(w, http.StatusOK, p)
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
	p, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	role := domain.AgentRole(chi.URLParam(r, "role"))
	writeJSON(w, http.StatusAccepted, map[string]any{
		"status":     "queued",
		"project_id": p.ID,
		"role":       role,
		"message":    "反思自学习任务已入队，将仅更新 Learned 区块并保护 Pinned 规则",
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
	if body.Priority == "" {
		body.Priority = "P3"
	}
	num, _ := s.store.NextTicketNumber(r.Context(), p.ID, p.Key)
	now := time.Now().UTC()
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
		LastActivityAt: now,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := s.store.CreateTicket(r.Context(), tk); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.appendEvent(r, tk.ID, "status_changed", "system", map[string]any{"to": tk.Status, "reason": "ticket created"})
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
		Action string `json:"action"` // takeover | claim | close | reopen | return_to_ai
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	u := auth.CurrentUser(r.Context())
	now := time.Now().UTC()
	from := tk.Status

	switch body.Action {
	case "takeover", "claim":
		if err := ticket.Transition(tk, domain.TicketStatusHumanHandling, now); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		tk.AssigneeUserID = u.ID
		tk.AssigneeName = u.DisplayName
	case "close":
		if err := ticket.Transition(tk, domain.TicketStatusClosed, now); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if tk.Resolution == "" {
			tk.Resolution = "manual"
		}
	case "reopen":
		if err := ticket.Transition(tk, domain.TicketStatusInvestigating, now); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	case "return_to_ai":
		if err := ticket.Transition(tk, domain.TicketStatusInvestigating, now); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	default:
		writeErr(w, http.StatusBadRequest, "unsupported action: "+body.Action)
		return
	}

	if err := s.store.UpdateTicket(r.Context(), tk); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.appendEvent(r, tk.ID, "status_changed", "human:"+u.Username, map[string]any{
		"action":        body.Action,
		"from":          from,
		"to":            tk.Status,
		"handling_mode": tk.HandlingMode,
		"reason":        body.Reason,
	})
	writeJSON(w, http.StatusOK, tk)
}

// handleTechAssistReply handles Human-in-the-Loop tech assist (text + optional uploaded files) and resumes AI.
func (s *Server) handleTechAssistReply(w http.ResponseWriter, r *http.Request) {
	tk, err := s.store.GetTicket(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "ticket not found")
		return
	}
	u := auth.CurrentUser(r.Context())

	var contentMD string
	var uploadedFiles []string

	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(64 << 20); err != nil {
			writeErr(w, http.StatusBadRequest, "failed to parse multipart form: "+err.Error())
			return
		}
		contentMD = r.FormValue("content_md")
		s.cfgMu.RLock()
		dataDir := s.cfg.Storage.DataDir
		s.cfgMu.RUnlock()
		assistDir := filepath.Join(dataDir, "attachments", tk.ID, "tech_assist")
		for _, fh := range r.MultipartForm.File["files"] {
			if err := os.MkdirAll(assistDir, 0o755); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			src, err := fh.Open()
			if err != nil {
				continue
			}
			safeName := filepath.Base(fh.Filename)
			dstPath := filepath.Join(assistDir, safeName)
			dst, err := os.Create(dstPath)
			if err == nil {
				_, _ = io.Copy(dst, src)
				_ = dst.Close()
				uploadedFiles = append(uploadedFiles, safeName)
			}
			_ = src.Close()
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
		uploadedFiles = body.Files
	}

	if strings.TrimSpace(contentMD) == "" && len(uploadedFiles) == 0 {
		writeErr(w, http.StatusBadRequest, "请填写补充说明或上传协助文件")
		return
	}

	now := time.Now().UTC()
	if err := ticket.ApplyTechAssistReply(tk, now); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	tk.TechAssistPrompt = ""
	if err := s.store.UpdateTicket(r.Context(), tk); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.appendEvent(r, tk.ID, "tech_assist_replied", "human:"+u.Username, map[string]any{
		"user_name":     u.DisplayName,
		"content_md":    contentMD,
		"files":         uploadedFiles,
		"resumes_agent": true,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ticket":         tk,
		"uploaded_files": uploadedFiles,
		"message":        "技术协助内容已提交，已唤醒工单 Agent 继续排查",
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
	if body.NoteMD != "" {
		tk.HumanConclusionMD = body.NoteMD
	}
	if err := s.store.UpdateTicket(r.Context(), tk); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.appendEvent(r, tk.ID, "issue_fixed", "human:"+u.Username, map[string]any{
		"fixed_version":   tk.FixedVersion,
		"fix_ref":         tk.FixRef,
		"note_md":         body.NoteMD,
		"notify_reporter": body.NotifyReporter,
	})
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
	u := auth.CurrentUser(r.Context())
	tk.HumanConclusionMD = body.ConclusionMD
	tk.UpdatedAt = time.Now().UTC()
	if err := s.store.UpdateTicket(r.Context(), tk); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.appendEvent(r, tk.ID, "conclusion_set", "human:"+u.Username, map[string]any{"kind": "human"})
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
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// Replay existing events first
	if existing, err := s.store.ListAgentEvents(r.Context(), runID); err == nil {
		for _, ev := range existing {
			writeSSEEvent(w, flusher, ev)
		}
	}

	ch, cancel := s.sse.Subscribe(runID)
	defer cancel()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			writeSSEEvent(w, flusher, ev)
		}
	}
}

func (s *Server) handleGetSystemDefaults(w http.ResponseWriter, _ *http.Request) {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"llm":     s.cfg.LLM,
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
	if body.DefaultModelProfile != "" {
		s.cfg.LLM.DefaultModelProfile = body.DefaultModelProfile
	}
	if body.RoleDefaultProfiles != nil {
		s.cfg.LLM.RoleDefaultProfiles = body.RoleDefaultProfiles
	}
	if body.DefaultSandboxImage != "" {
		s.cfg.Sandbox.DefaultImage = body.DefaultSandboxImage
	}
	if body.RunAs != "" {
		s.cfg.Sandbox.RunAs = body.RunAs
	}
	outLLM := s.cfg.LLM
	outSbx := s.cfg.Sandbox
	s.cfgMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"llm": outLLM, "sandbox": outSbx})
}

func (s *Server) handleGetSystemConfig(w http.ResponseWriter, _ *http.Request) {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"llm":       s.cfg.LLM,
		"media":     s.cfg.Media,
		"sandbox":   s.cfg.Sandbox,
		"channel":   s.cfg.Channel,
		"harness":   s.cfg.Harness,
		"notify":    s.cfg.Notify,
		"retention": s.cfg.Retention,
	})
}

func (s *Server) handleUpdateSystemConfig(w http.ResponseWriter, r *http.Request) {
	var body struct {
		LLM       *config.LLMConfig       `json:"llm"`
		Media     *config.MediaConfig     `json:"media"`
		Sandbox   *config.SandboxConfig   `json:"sandbox"`
		Channel   *config.ChannelConfig   `json:"channel"`
		Harness   *config.HarnessConfig   `json:"harness"`
		Notify    *config.NotifyConfig    `json:"notify"`
		Retention *config.RetentionConfig `json:"retention"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid config payload: "+err.Error())
		return
	}
	s.cfgMu.Lock()
	if body.LLM != nil {
		if body.LLM.DefaultModelProfile != "" {
			s.cfg.LLM.DefaultModelProfile = body.LLM.DefaultModelProfile
		}
		if body.LLM.RoleDefaultProfiles != nil {
			s.cfg.LLM.RoleDefaultProfiles = body.LLM.RoleDefaultProfiles
		}
		if body.LLM.Providers != nil {
			for k, p := range body.LLM.Providers {
				if p.APIKey == "" {
					if prev, ok := s.cfg.LLM.Providers[k]; ok {
						p.APIKey = prev.APIKey
					}
				}
				body.LLM.Providers[k] = p
			}
			s.cfg.LLM.Providers = body.LLM.Providers
		}
		if body.LLM.ModelProfiles != nil {
			s.cfg.LLM.ModelProfiles = body.LLM.ModelProfiles
		}
	}
	if body.Media != nil {
		s.cfg.Media = *body.Media
	}
	if body.Sandbox != nil {
		s.cfg.Sandbox = *body.Sandbox
	}
	if body.Channel != nil {
		s.cfg.Channel = *body.Channel
	}
	if body.Harness != nil {
		s.cfg.Harness = *body.Harness
	}
	if body.Notify != nil {
		s.cfg.Notify = *body.Notify
	}
	if body.Retention != nil {
		s.cfg.Retention = *body.Retention
	}
	resp := map[string]any{
		"llm":       s.cfg.LLM,
		"media":     s.cfg.Media,
		"sandbox":   s.cfg.Sandbox,
		"channel":   s.cfg.Channel,
		"harness":   s.cfg.Harness,
		"notify":    s.cfg.Notify,
		"retention": s.cfg.Retention,
	}
	s.cfgMu.Unlock()
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleResetSystemConfig(w http.ResponseWriter, _ *http.Request) {
	def := config.Default()
	s.cfgMu.Lock()
	s.cfg.LLM = def.LLM
	s.cfg.Media = def.Media
	s.cfg.Sandbox = def.Sandbox
	s.cfg.Channel = def.Channel
	s.cfg.Harness = def.Harness
	s.cfg.Notify = def.Notify
	s.cfg.Retention = def.Retention
	resp := map[string]any{
		"llm":       s.cfg.LLM,
		"media":     s.cfg.Media,
		"sandbox":   s.cfg.Sandbox,
		"channel":   s.cfg.Channel,
		"harness":   s.cfg.Harness,
		"notify":    s.cfg.Notify,
		"retention": s.cfg.Retention,
	}
	s.cfgMu.Unlock()
	writeJSON(w, http.StatusOK, resp)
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
	s.cfgMu.RUnlock()

	resolved, err := llm.ResolveModel(domain.AgentRoleCurator, p.AgentConfig.Models, llmCfg)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "未解析到可用的迁移模型，请先在系统设置配置模型档位: "+err.Error())
		return
	}
	prov, ok := llmCfg.Providers[resolved.Profile.Provider]
	if !ok {
		writeErr(w, http.StatusBadRequest, "模型供应商 "+resolved.Profile.Provider+" 未在系统设置中定义")
		return
	}
	if strings.TrimSpace(prov.APIKey) == "" {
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
	srcFiles, warnings, err := kbmigrator.ExtractArchive(zipPath, srcDir, limits)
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

	gateway := llm.NewGateway(llmCfg, nil)
	migrator := kbmigrator.New(s.store, s.kb, gateway, s.sse.Publish)
	go func() {
		defer func() { _ = os.RemoveAll(importDir) }()
		runCtx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		s.logger.Info("kb migration agent started", "job_id", job.ID, "project_id", p.ID, "files", len(srcFiles), "model", resolved.Profile.Model)
		doneJob, runErr := migrator.Run(runCtx, kbmigrator.MigrateRequest{
			Job:              job,
			Project:          p,
			SourceDir:        srcDir,
			ProfileName:      resolved.ProfileName,
			ModelName:        resolved.Profile.Model,
			MaxContextTokens: resolved.Profile.MaxContext,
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

func (s *Server) appendEvent(r *http.Request, ticketID, typ, actor string, payload any) {
	raw, _ := json.Marshal(payload)
	_ = s.store.AppendTicketEvent(r.Context(), &domain.TicketEvent{
		ID:        domain.NewID("tevt"),
		TicketID:  ticketID,
		Type:      typ,
		Actor:     actor,
		Payload:   raw,
		CreatedAt: time.Now().UTC(),
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
