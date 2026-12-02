package api

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"

	"niuma/internal/auth"
	"niuma/internal/domain"
	"niuma/internal/store"
)

func (s *Server) handleTicketDuplicates(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := chi.URLParam(r, "id")
	if _, err := s.store.GetTicket(ctx, id); err != nil {
		writeErr(w, http.StatusNotFound, "工单不存在")
		return
	}
	forward, reverse, err := s.store.TicketDuplicates(ctx, id)
	if err != nil {
		writeErr(w, 500, "无法读取重复工单")
		return
	}
	total := len(reverse)
	activeCount := 0
	var latestReport *time.Time
	for _, relation := range reverse {
		if relation.State != "active" {
			continue
		}
		activeCount++
		if item, err := s.store.GetTicket(ctx, relation.TicketID); err == nil && (latestReport == nil || item.CreatedAt.After(*latestReport)) {
			v := item.CreatedAt
			latestReport = &v
		}
	}
	if cursor := r.URL.Query().Get("cursor"); cursor != "" {
		reverse = slices.DeleteFunc(reverse, func(rel domain.TicketDuplicate) bool { return rel.TicketID <= cursor })
	}
	var next string
	if len(reverse) > 50 {
		reverse = reverse[:50]
		next = reverse[49].TicketID
	}
	type entry struct {
		domain.TicketDuplicate
		Number string `json:"number"`
		Title  string `json:"title"`
	}
	items := make([]entry, 0, len(reverse))
	for _, rel := range reverse {
		tk, err := s.store.GetTicket(ctx, rel.TicketID)
		if err != nil {
			writeErr(w, 500, "无法读取关联工单")
			return
		}
		items = append(items, entry{rel, tk.Number, tk.Title})
	}
	var original *entry
	if forward != nil {
		tk, err := s.store.GetTicket(ctx, forward.TargetID)
		if err != nil {
			writeErr(w, 500, "无法读取目标工单")
			return
		}
		original = &entry{*forward, tk.Number, tk.Title}
	}
	out := map[string]any{"duplicate_of": original, "duplicates": items, "total": total, "next_cursor": next, "active_count": activeCount, "last_report_at": latestReport}
	if review, err := s.store.GetTicketKBReview(ctx, id); err == nil {
		out["knowledge_review"] = review
	} else if !errors.Is(err, store.ErrNotFound) {
		writeErr(w, 500, "无法读取知识复盘")
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleChangeTicketDuplicate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := chi.URLParam(r, "id")
	tk, err := s.store.GetTicket(ctx, id)
	if err != nil {
		writeErr(w, 404, "工单不存在")
		return
	}
	var body struct {
		TargetID         *string `json:"target_id"`
		ExpectedRevision *int64  `json:"expected_revision"`
		RequestID        string  `json:"client_request_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ExpectedRevision == nil {
		writeErr(w, 400, "缺少当前工单版本")
		return
	}
	tk.Revision = *body.ExpectedRevision
	user := auth.CurrentUser(ctx)
	rel := domain.TicketDuplicate{TicketID: id, Actor: "human:" + user.Username, State: "active", UpdatedAt: time.Now().UTC()}
	if body.RequestID != "" {
		raw, _ := json.Marshal(body)
		rel.Request = &domain.RequestKey{Actor: rel.Actor, Operation: "duplicate", ClientRequestID: body.RequestID, Hash: fmt.Sprintf("%x", sha256.Sum256(raw))}
	}
	if body.TargetID != nil {
		if *body.TargetID == "" {
			writeErr(w, 400, "请填写目标工单 ID")
			return
		}
		target, err := s.store.GetTicket(ctx, *body.TargetID)
		if err != nil || target.ProjectID != tk.ProjectID {
			writeErr(w, 404, "目标工单不存在")
			return
		}
		rel.TargetID, rel.TargetRevision = target.ID, target.Revision
	}
	if err := s.store.ChangeTicketDuplicate(ctx, tk, rel); err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeErr(w, 404, "目标工单不存在")
		case errors.Is(err, store.ErrConflict):
			writeErr(w, 409, "工单已更新，或目标工单无法建立关联")
		default:
			writeErr(w, 500, "无法保存工单关联")
		}
		return
	}
	s.handleTicketDuplicates(w, r)
}
