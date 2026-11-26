package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"mendora/internal/channel/dingtalk"
)

func (s *Server) handleGetDwsStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	client := s.dwsClient()
	st, err := client.Status(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法检查 dws 登录状态: "+err.Error())
		return
	}
	if st.Installed {
		if st.Authenticated {
			s.dingtalk.setDWSAuthError("")
		} else if st.Message != "" {
			s.dingtalk.setDWSAuthError(st.Message)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        st,
		"login_session": s.dingtalk.dwsLogin.Snapshot(),
	})
}

func (s *Server) handleListDwsGroups(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	groups, err := s.dwsClient().ListGroups(ctx)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "读取 dws 群列表失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": groups})
}

func (s *Server) handleStartDwsDeviceLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Intl      bool   `json:"intl"`
		Recommend bool   `json:"recommend"`
		ConfigDir string `json:"config_dir"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}

	if dir := strings.TrimSpace(body.ConfigDir); dir != "" {
		s.cfgMu.Lock()
		s.cfg.Channel.DwsConfigDir = dir
		s.cfgMu.Unlock()
		s.dingtalk.setDWSConfigDir(dir)
	}

	configDir := s.effectiveDwsConfigDir()
	bin := s.dingtalk.dwsBinaryName()
	if _, err := s.dingtalk.dwsLogin.Start(bin, configDir, body.Intl, body.Recommend, func() {
		s.dingtalk.setDWSAuthError("")
	}); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	sess := s.dingtalk.dwsLogin.WaitForCode(1500 * time.Millisecond)
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) handleGetDwsDeviceLogin(w http.ResponseWriter, r *http.Request) {
	sess := s.dingtalk.dwsLogin.Snapshot()
	var st *dingtalk.DwsAuthStatus
	if sess != nil && sess.Status == "completed" {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		st, _ = s.dwsClient().Status(ctx)
		if st != nil && st.Authenticated {
			s.dingtalk.setDWSAuthError("")
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"login_session": sess,
		"status":        st,
	})
}

func (s *Server) handleCancelDwsDeviceLogin(w http.ResponseWriter, _ *http.Request) {
	sess := s.dingtalk.dwsLogin.Cancel()
	writeJSON(w, http.StatusOK, map[string]any{
		"login_session": sess,
	})
}

func (s *Server) handleLogoutDws(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Profile string `json:"profile"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	client := s.dwsClient()
	if err := client.Logout(ctx, body.Profile); err != nil {
		writeErr(w, http.StatusInternalServerError, "退出 dws 登录失败: "+err.Error())
		return
	}
	st, err := client.Status(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "刷新 dws 状态失败: "+err.Error())
		return
	}
	if !st.Authenticated {
		s.dingtalk.setDWSAuthError("dws 助理账号未登录")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": st,
	})
}
