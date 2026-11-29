package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"niuma/internal/channel/dingtalk"
)

func (s *Server) handleGetDwsStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	client := s.dwsClient()
	st, err := client.Status(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法检查 dws 登录状态，请检查配置目录")
		return
	}
	if st.Installed {
		if st.Authenticated {
			s.dingtalk.setDWSAuthError("")
		} else if st.Message != "" {
			s.dingtalk.setDWSAuthError(st.Message)
		}
	}
	sess := s.dingtalk.dwsLogin.Snapshot()
	if sess != nil && (sess.Status == "completed" && !st.Authenticated ||
		st.Authenticated && (sess.Status == "failed" || sess.Status == "cancelled")) {
		sess = nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": st, "login_session": sess})
}

func (s *Server) handleListDwsGroups(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	groups, err := s.dwsClient().ListGroups(ctx)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "无法读取钉钉群列表，请检查 dws 登录状态和群权限")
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

	dir := strings.TrimSpace(body.ConfigDir)
	configDir := dir
	if configDir == "" {
		configDir = s.effectiveDwsConfigDir()
	}
	bin := s.dingtalk.dwsBinaryName()
	if _, err := s.dingtalk.dwsLogin.Start(bin, configDir, body.Intl, body.Recommend, func() {
		s.dingtalk.setDWSAuthError("")
	}); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if dir != "" {
		s.cfgMu.Lock()
		s.cfg.Channel.DwsConfigDir = dir
		s.cfgMu.Unlock()
	}
	sess := s.dingtalk.dwsLogin.WaitForCode(1500 * time.Millisecond)
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) handleGetDwsDeviceLogin(w http.ResponseWriter, r *http.Request) {
	sess := s.dingtalk.dwsLogin.Snapshot()
	var st *dingtalk.DwsAuthStatus
	if sess != nil && (sess.Status == "completed" || sess.Status == "failed") {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		st, _ = s.dwsClient().Status(ctx)
		if st != nil && st.Authenticated {
			s.dingtalk.setDWSAuthError("")
		} else if sess.Status == "completed" {
			sess.Status, sess.Error = "failed", "无法验证 dws 授权，请重新登录"
			if st != nil && st.Message != "" {
				sess.Error = st.Message
			}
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
		writeErr(w, http.StatusInternalServerError, "无法退出 dws，请检查配置目录")
		return
	}
	st, err := client.Status(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法刷新 dws 登录状态")
		return
	}
	if !st.Authenticated {
		s.dingtalk.setDWSAuthError("dws 助理账号未登录")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": st,
	})
}
