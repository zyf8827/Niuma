package api

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/go-chi/chi/v5"

	"niuma/internal/auth"
	"niuma/internal/domain"
	"niuma/internal/harness/sandbox"
)

func (s *Server) editTicketSymptom(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := chi.URLParam(r, "id")
	var body struct {
		Text      string   `json:"text"`
		SourceIDs []string `json:"source_event_ids"`
		Reason    string   `json:"reason"`
		Version   *int64   `json:"expected_symptom_version"`
		RequestID string   `json:"client_request_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.Version == nil || body.RequestID == "" ||
		strings.TrimSpace(body.Text) == "" ||
		len(body.SourceIDs) > 32 || len([]rune(body.Text)) > 1600 {
		writeErr(w, 400, "请填写有效的问题描述")
		return
	}
	actor := auth.CurrentUser(ctx)
	raw, _ := json.Marshal(body)
	key := &domain.RequestKey{Actor: actor.ID, Operation: "symptom", ClientRequestID: body.RequestID, Hash: requestHash(string(raw))}
	view, err := s.store.ApplySymptomRevision(ctx, domain.SymptomRevision{
		TicketID: id, ExpectedVersion: *body.Version, Decision: "revise", Text: body.Text, Reason: body.Reason,
		SourceEventIDs: body.SourceIDs, Actor: "human:" + actor.Username, Request: key,
	})
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, 200, view)
}

func (s *Server) ticketEvidenceMounts(prj *domain.Project, tk *domain.Ticket) sandbox.MountSpec {
	s.cfgMu.RLock()
	dir := s.cfg.Storage.DataDir
	s.cfgMu.RUnlock()
	var mounts sandbox.MountSpec
	mounts.AttachDir = filepath.Join(dir, "attachments", tk.ID)
	if s.repos != nil {
		mounts.ReposDir = s.repos.WorktreeRoot(prj.Key)
	}
	return mounts
}
