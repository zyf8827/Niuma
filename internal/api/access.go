package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"niuma/internal/auth"
	"niuma/internal/domain"
	"niuma/internal/store"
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
	if body.Username == "" || body.DisplayName == "" || len(body.Password) < 6 || len(body.Password) > 72 {
		writeErr(w, http.StatusBadRequest, "请填写账号和姓名，密码须为 6 至 72 字节")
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

// countOtherActiveAdmins counts active admins other than excludeID that can log in without
// LDAP. One of them must always remain so the backend stays reachable when LDAP is unavailable.
func (s *Server) countOtherActiveAdmins(ctx context.Context, excludeID string) (int, error) {
	users, err := s.store.ListUsers(ctx)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, u := range users {
		if u.ID != excludeID && u.Active && u.Role == domain.RoleSuperAdmin && u.AuthSource == domain.AuthLocal {
			count++
		}
	}
	return count, nil
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	target, err := s.store.GetUserByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "账号不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取账号信息")
		return
	}

	var body struct {
		DisplayName    *string          `json:"display_name"`
		Password       *string          `json:"password"`
		Role           *domain.UserRole `json:"role"`
		DingTalkUserID *string          `json:"dingtalk_user_id"`
		Active         *bool            `json:"active"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "用户信息格式有误")
		return
	}

	actor := auth.CurrentUser(r.Context())
	nextRole := target.Role
	if body.Role != nil {
		switch *body.Role {
		case domain.RoleSuperAdmin:
			nextRole = domain.RoleSuperAdmin
		case "", domain.RoleProjectAdmin, domain.RoleEngineer, domain.RoleViewer:
			nextRole = domain.RoleEngineer
		default:
			writeErr(w, http.StatusBadRequest, "请选择有效的账号角色")
			return
		}
	}
	nextActive := target.Active
	if body.Active != nil {
		nextActive = *body.Active
	}

	if actor != nil && actor.ID == target.ID {
		if !nextActive {
			writeErr(w, http.StatusBadRequest, "不能停用当前登录的管理员账号")
			return
		}
		if nextRole != domain.RoleSuperAdmin {
			writeErr(w, http.StatusBadRequest, "不能取消当前登录账号的管理员权限")
			return
		}
	}
	if target.Role == domain.RoleSuperAdmin && target.Active && (nextRole != domain.RoleSuperAdmin || !nextActive) {
		others, err := s.countOtherActiveAdmins(r.Context(), target.ID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "无法校验管理员数量")
			return
		}
		if others == 0 {
			writeErr(w, http.StatusBadRequest, "系统至少需要保留一个启用中的内部管理员账号")
			return
		}
	}

	if body.DisplayName != nil {
		name := strings.TrimSpace(*body.DisplayName)
		if name == "" {
			writeErr(w, http.StatusBadRequest, "姓名不能为空")
			return
		}
		target.DisplayName = name
	}
	if body.DingTalkUserID != nil {
		target.DingTalkUserID = strings.TrimSpace(*body.DingTalkUserID)
	}
	if body.Password != nil && *body.Password != "" {
		if target.AuthSource == domain.AuthLDAP {
			writeErr(w, http.StatusBadRequest, "LDAP 账号不支持在此修改密码")
			return
		}
		if len(*body.Password) < 6 || len(*body.Password) > 72 {
			writeErr(w, http.StatusBadRequest, "密码须为 6 至 72 字节")
			return
		}
		hash, err := auth.HashPassword(*body.Password)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "无法保存用户密码")
			return
		}
		target.PasswordHash = hash
	}

	target.Role = nextRole
	target.Active = nextActive
	target.UpdatedAt = time.Now().UTC()

	if err := s.store.UpdateUser(r.Context(), target); err != nil {
		writeErr(w, http.StatusInternalServerError, "无法更新账号")
		return
	}
	writeJSON(w, http.StatusOK, target)
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	target, err := s.store.GetUserByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "账号不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取账号信息")
		return
	}
	if actor := auth.CurrentUser(r.Context()); actor != nil && actor.ID == target.ID {
		writeErr(w, http.StatusBadRequest, "不能删除当前登录账号")
		return
	}
	if target.Role == domain.RoleSuperAdmin && target.Active {
		others, err := s.countOtherActiveAdmins(r.Context(), target.ID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "无法校验管理员数量")
			return
		}
		if others == 0 {
			writeErr(w, http.StatusBadRequest, "不能删除最后一个启用中的内部管理员账号")
			return
		}
	}
	if err := s.store.DeleteUser(r.Context(), id); err != nil {
		writeErr(w, http.StatusInternalServerError, "无法删除账号")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}
