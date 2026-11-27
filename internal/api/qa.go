package api

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
)

func (s *Server) handleListQARecords(w http.ResponseWriter, r *http.Request) {
	const pageSize = 20
	projectID := chi.URLParam(r, "id")
	if _, err := s.store.GetProject(r.Context(), projectID); err != nil {
		writeErr(w, http.StatusNotFound, "项目不存在")
		return
	}
	page := 1
	if value := r.URL.Query().Get("page"); value != "" {
		var err error
		page, err = strconv.Atoi(value)
		if err != nil || page < 1 || page > 1000000 {
			writeErr(w, http.StatusBadRequest, "页码无效")
			return
		}
	}
	items, err := s.store.ListQARecords(r.Context(), projectID, pageSize+1, (page-1)*pageSize)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取问答记录")
		return
	}
	hasMore := len(items) > pageSize
	if hasMore {
		items = items[:pageSize]
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "has_more": hasMore})
}
