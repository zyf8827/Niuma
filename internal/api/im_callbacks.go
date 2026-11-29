package api

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"niuma/internal/channel"
	"niuma/internal/channel/imhttp"
	"niuma/internal/domain"
	"niuma/internal/store"
)

func (s *Server) handleExternalIMCallback(w http.ResponseWriter, r *http.Request) {
	platform := chi.URLParam(r, "platform")
	if platform != domain.IMFeishu && platform != domain.IMWeCom || platform != domain.IMWeCom && r.Method == http.MethodGet {
		writeErr(w, http.StatusNotFound, "接入账号不可用")
		return
	}
	ctx := r.Context()
	a, err := s.imAccount(ctx, "", chi.URLParam(r, "account_id"))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusServiceUnavailable, "暂时无法读取接入账号")
		return
	}
	if err != nil || !a.Enabled || a.Platform != platform || a.Mode != "http" {
		writeErr(w, http.StatusNotFound, "接入账号不可用")
		return
	}
	var msg channel.InboundMessage
	kind := "回调事件"
	fail := func(status int, description string) {
		s.recordExternalIMDebug(a, msg, kind, errors.New(description))
		writeErr(w, status, description)
	}
	now := time.Now().UTC()
	if r.Method == http.MethodGet {
		kind = "URL 验证"
		clear, err := imhttp.WeComChallenge(a, r.URL.Query(), now)
		if err != nil {
			fail(http.StatusUnauthorized, "回调验证失败")
			return
		}
		s.recordExternalIMDebug(a, msg, kind, nil)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(clear)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	if err != nil {
		fail(http.StatusBadRequest, "无法读取回调")
		return
	}
	var challenge string
	if platform == domain.IMFeishu {
		msg, challenge, err = imhttp.FeishuEvent(a, r.Header, raw, now)
	} else {
		msg, err = imhttp.WeComEvent(a, r.URL.Query(), raw, now)
	}
	if errors.Is(err, imhttp.ErrUnauthorized) {
		fail(http.StatusUnauthorized, "回调验证失败")
		return
	}
	if err != nil {
		fail(http.StatusBadRequest, "回调格式无效")
		return
	}
	if challenge != "" {
		s.recordExternalIMDebug(a, msg, "URL 验证", nil)
		writeJSON(w, http.StatusOK, map[string]string{"challenge": challenge})
		return
	}
	if msg.Kind != "" {
		if msg.PlatformMsgID == "" || msg.ConvPlatformID == "" || msg.SenderID == "" || len(msg.PlatformMsgID) > 512 || len(msg.ConvPlatformID) > 512 || len(msg.SenderID) > 512 {
			fail(http.StatusBadRequest, "消息缺少有效的来源")
			return
		}
		if strings.TrimSpace(msg.Text) != "" {
			if err := s.acceptIMMessage(ctx, a, msg); err != nil {
				fail(http.StatusServiceUnavailable, "暂时无法受理消息")
				return
			}
		}
	}
	s.recordExternalIMDebug(a, msg, kind, nil)
	if platform == domain.IMWeCom {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "success")
	} else {
		writeJSON(w, http.StatusOK, map[string]bool{"accepted": true})
	}
}
