package api

import (
	"errors"
	"net/http"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"mendora/internal/channel/dingtalk"
	"mendora/internal/store"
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
	if s == nil || s.dingtalk == nil || s.dingtalk.debug == nil {
		return
	}
	redacted, truncated := dingtalk.RedactCallbackRaw(raw)
	msg := parsed.Message
	entry := dingtalk.DebugEntry{
		Source:            source,
		OK:                cause == nil,
		MsgID:             msg.PlatformMsgID,
		MsgType:           msg.Kind,
		ConversationID:    msg.ConvPlatformID,
		ConversationType:  string(msg.ConvType),
		ConversationTitle: parsed.ConversationTitle,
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

func (s *Server) handleListDingTalkDebug(w http.ResponseWriter, r *http.Request) {
	prj, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "project not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取项目")
		return
	}
	includeUnrouted := prj.AgentConfig.DingTalkBot == nil || !prj.AgentConfig.DingTalkBot.Enabled
	items := []dingtalk.DebugEntry{}
	if s.dingtalk != nil && s.dingtalk.debug != nil {
		items = s.dingtalk.debug.List(prj.ID, includeUnrouted)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleClearDingTalkDebug(w http.ResponseWriter, r *http.Request) {
	prj, err := s.store.GetProject(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "project not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取项目")
		return
	}
	includeUnrouted := prj.AgentConfig.DingTalkBot == nil || !prj.AgentConfig.DingTalkBot.Enabled
	n := 0
	if s.dingtalk != nil && s.dingtalk.debug != nil {
		n = s.dingtalk.debug.Clear(prj.ID, includeUnrouted)
	}
	writeJSON(w, http.StatusOK, map[string]any{"cleared": n})
}
