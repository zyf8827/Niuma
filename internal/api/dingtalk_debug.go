package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"niuma/internal/channel"
	"niuma/internal/channel/dingtalk"
	"niuma/internal/domain"
	"niuma/internal/store"
)

const dingTalkDebugTextMax = 4000

func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	runes := []rune(s)
	return string(runes[:n]) + "…"
}

func (s *Server) recordDingTalkInbound(projectID, source string, raw []byte, parsed dingtalk.ParsedCallback, cause error) {
	s.recordIMDebug(projectID, source, parsed.Message, parsed.ConversationTitle, raw, cause)
}

func (s *Server) recordIMDebug(projectID, source string, msg channel.InboundMessage, conversationTitle string, raw []byte, cause error) {
	if s == nil || s.dingtalk == nil || s.dingtalk.debug == nil {
		return
	}
	redacted, truncated := dingtalk.RedactCallbackRaw(raw)
	entry := dingtalk.DebugEntry{
		Source:            source,
		AccountID:         msg.AccountID,
		OK:                cause == nil,
		MsgID:             msg.PlatformMsgID,
		MsgType:           msg.Kind,
		ConversationID:    msg.ConvPlatformID,
		ConversationType:  string(msg.ConvType),
		ConversationTitle: conversationTitle,
		SenderID:          msg.SenderID,
		SenderName:        msg.SenderName,
		Text:              clipRunes(msg.Text, dingTalkDebugTextMax),
		MentionsBot:       msg.MentionsBot,
		Raw:               redacted,
		RawTruncated:      truncated,
	}
	if cause != nil {
		entry.Error = cause.Error()
	}
	s.dingtalk.debug.Add(projectID, entry)
}

func (s *Server) recordExternalIMDebug(a domain.IMAccount, msg channel.InboundMessage, kind string, cause error) {
	msg.AccountID = a.ID
	if msg.Kind == "" {
		msg.Kind = kind
	}
	var raw []byte
	if msg.PlatformMsgID != "" {
		raw, _ = json.Marshal(map[string]string{
			"platform": a.Platform, "message_id": msg.PlatformMsgID, "conversation_id": msg.ConvPlatformID,
			"conversation_type": string(msg.ConvType), "message_type": msg.Kind, "sender_id": msg.SenderID,
			"text": clipRunes(msg.Text, dingTalkDebugTextMax),
		})
	}
	s.recordIMDebug(a.ProjectID, "http", msg, "", raw, cause)
}

func (s *Server) handleIMAccountDebug(w http.ResponseWriter, r *http.Request) {
	projectID, accountID := chi.URLParam(r, "id"), chi.URLParam(r, "account_id")
	if _, err := s.imAccount(r.Context(), projectID, accountID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "接入账号不存在")
		} else {
			writeErr(w, http.StatusInternalServerError, "无法读取接入账号")
		}
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodDelete {
		writeJSON(w, http.StatusOK, map[string]int{"cleared": s.dingtalk.debug.ClearAccount(projectID, accountID)})
		return
	}
	blocked, err := s.store.HasBlockedIMInbound(r.Context(), accountID)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "无法读取机器人调度状态")
		return
	}
	items := s.dingtalk.debug.ListAccount(projectID, accountID)
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "dispatcher_model_blocked": blocked})
}
