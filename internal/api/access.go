package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"mendora/internal/auth"
	"mendora/internal/domain"
	"mendora/internal/store"
)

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
	case domain.RoleSuperAdmin:
	case "", domain.RoleProjectAdmin, domain.RoleEngineer, domain.RoleViewer:
		body.Role = domain.RoleEngineer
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
		ID: domain.NewID("usr"), Username: body.Username, DisplayName: body.DisplayName, AuthSource: domain.AuthLocal,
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
