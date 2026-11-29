package api

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/go-chi/chi/v5"

	"niuma/internal/auth"
	"niuma/internal/channel"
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
		strings.TrimSpace(body.Text) == "" || strings.TrimSpace(body.Reason) == "" || len(body.SourceIDs) == 0 ||
		len(body.SourceIDs) > 32 || len([]rune(body.Text)) > 1600 {
		writeErr(w, 400, "请填写现象、更正原因及本单依据")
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

func (s *Server) editTicketFinding(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := chi.URLParam(r, "id")
	var body struct {
		Text       string            `json:"public_text"`
		Evidence   []domain.Evidence `json:"evidence"`
		Supersedes string            `json:"supersedes_event_id"`
		Revision   *int64            `json:"expected_revision"`
		RequestID  string            `json:"client_request_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.Revision == nil || body.RequestID == "" || len(body.Evidence) == 0 ||
		len(body.Evidence) > 16 || len([]rune(body.Text)) > 1600 {
		writeErr(w, 400, "请填写公开研判及本单依据")
		return
	}
	clean, safe := domain.CleanPublicText(body.Text)
	if !safe || channel.NewOutboundGuard().Check(nil, clean, false) != nil {
		writeErr(w, 400, "请移除研判中的内部技术信息")
		return
	}
	tk, err := s.store.GetTicket(ctx, id)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	prj, err := s.store.GetProject(ctx, tk.ProjectID)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	events, err := s.store.ListTicketEvents(ctx, id)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	mounts := s.ticketEvidenceMounts(prj, tk)
	for _, e := range body.Evidence {
		if e.Type == "reported_observation" {
			valid := false
			for _, ev := range events {
				if ev.ID == e.Source && domain.IsSymptomSource(ev.Type) &&
					strings.TrimSpace(e.Excerpt) != "" && strings.Contains(domain.EventMaterialText(ev), e.Excerpt) {
					valid = true
					break
				}
			}
			if valid && strings.Contains(clean, "反馈") {
				continue
			}
		}
		if !domain.EvidenceCanSupportFinding(e) || !s.verifyTicketEvidence(prj.Key, events, mounts, e) {
			writeErr(w, 400, "研判依据无法核验")
			return
		}
	}
	actor := auth.CurrentUser(ctx)
	raw, _ := json.Marshal(body)
	key := &domain.RequestKey{Actor: actor.ID, Operation: "finding", ClientRequestID: body.RequestID, Hash: requestHash(string(raw))}
	event, err := s.store.PublishHumanFinding(ctx, domain.HumanFinding{
		TicketID: id, PublicText: clean, Evidence: body.Evidence, SupersedesEventID: body.Supersedes,
		ExpectedRevision: *body.Revision, Actor: "human:" + actor.Username, Request: key,
	})
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, 201, event)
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
