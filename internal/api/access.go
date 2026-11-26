package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"mendora/internal/auth"
	"mendora/internal/domain"
	"mendora/internal/store"
)

const (
	projectResource = "project"
	ticketResource  = "ticket"
	runResource     = "run"
)

func (s *Server) requireProjectAccess(resource string, roles ...domain.UserRole) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u := auth.CurrentUser(r.Context())
			if u.Role == domain.RoleSuperAdmin {
				next.ServeHTTP(w, r)
				return
			}
			if !slices.Contains(roles, u.Role) {
				writeErr(w, http.StatusForbidden, "当前角色无权执行此操作")
				return
			}
			ctx := r.Context()
			projectID := chi.URLParam(r, "id")
			var err error
			switch resource {
			case ticketResource:
				var tk *domain.Ticket
				tk, err = s.store.GetTicket(ctx, projectID)
				if err == nil {
					projectID = tk.ProjectID
				}
			case runResource:
				projectID, err = s.store.GetAgentRunProjectID(ctx, projectID)
			}
			if errors.Is(err, store.ErrNotFound) {
				writeErr(w, http.StatusNotFound, "资源不存在")
				return
			}
			if err == nil {
				var projects []string
				projects, err = s.store.ListUserProjectIDs(ctx, u.ID)
				if err == nil && !slices.Contains(projects, projectID) {
					writeErr(w, http.StatusNotFound, "资源不存在")
					return
				}
			}
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "无法检查项目权限")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func requireMemoryRole(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch domain.AgentRole(chi.URLParam(r, "role")) {
		case domain.AgentRoleDispatcher, domain.AgentRoleTicket, domain.AgentRoleCurator:
			next.ServeHTTP(w, r)
		default:
			writeErr(w, http.StatusBadRequest, "不支持该记忆角色")
		}
	})
}

func (s *Server) handleListProjectMembers(w http.ResponseWriter, r *http.Request) {
	ids, err := s.store.ListProjectMembers(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取项目成员")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user_ids": ids})
}

func (s *Server) handleSetProjectMember(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Member *bool `json:"member"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Member == nil {
		writeErr(w, http.StatusBadRequest, "请指定是否为项目成员")
		return
	}
	err := s.store.SetProjectMember(r.Context(), chi.URLParam(r, "id"), chi.URLParam(r, "user_id"), *body.Member)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "项目或用户不存在")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法更新项目成员")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.store.ListUsers(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取用户列表")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": users})
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username       string          `json:"username"`
		DisplayName    string          `json:"display_name"`
		Password       string          `json:"password"`
		Role           domain.UserRole `json:"role"`
		DingTalkUserID string          `json:"dingtalk_user_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "用户信息格式有误")
		return
	}
	body.Username = strings.TrimSpace(body.Username)
	body.DisplayName = strings.TrimSpace(body.DisplayName)
	if body.Username == "" || body.DisplayName == "" || len(body.Password) < 12 || len(body.Password) > 72 {
		writeErr(w, http.StatusBadRequest, "请填写账号和姓名，密码须为 12 至 72 字节")
		return
	}
	switch body.Role {
	case domain.RoleSuperAdmin, domain.RoleProjectAdmin, domain.RoleEngineer, domain.RoleViewer:
	default:
		writeErr(w, http.StatusBadRequest, "请选择有效的账号角色")
		return
	}
	hash, err := auth.HashPassword(body.Password)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法保存用户密码")
		return
	}
	now := time.Now().UTC()
	u := &domain.User{
		ID: domain.NewID("usr"), Username: body.Username, DisplayName: body.DisplayName,
		PasswordHash: hash, Role: body.Role, DingTalkUserID: strings.TrimSpace(body.DingTalkUserID),
		Active: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.CreateUser(r.Context(), u); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeErr(w, http.StatusConflict, "账号已存在")
		} else {
			writeErr(w, http.StatusInternalServerError, "无法创建账号")
		}
		return
	}
	writeJSON(w, http.StatusCreated, u)
}
