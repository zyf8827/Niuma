package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"niuma/internal/store"
)

func (s *Server) handleRenameProject(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.Name) == "" {
		writeErr(w, http.StatusBadRequest, "请输入项目名称")
		return
	}
	err := s.store.RenameProject(r.Context(), chi.URLParam(r, "id"), strings.TrimSpace(body.Name))
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "项目不存在")
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "项目改名失败")
	default:
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

func (s *Server) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Confirmation string `json:"confirmation"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Confirmation == "" {
		writeErr(w, http.StatusBadRequest, "请输入删除确认文本")
		return
	}
	err := s.store.DeleteProject(r.Context(), chi.URLParam(r, "id"), body.Confirmation)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "项目不存在")
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, "确认文本与当前项目的代号和名称不符，请核对后重试")
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "删除项目失败")
	default:
		s.reconfigureDingTalk()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}
