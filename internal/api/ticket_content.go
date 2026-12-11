package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"niuma/internal/auth"
	"niuma/internal/domain"
	"niuma/internal/harness/sandbox"
	"niuma/internal/store"
	"niuma/internal/ticket"
)

type ticketDetail struct {
	Source ticketSource `json:"source"`
	*domain.Ticket
	SymptomText     string            `json:"symptom_text,omitempty"`
	SymptomImages   []string          `json:"symptom_images,omitempty"`
	SymptomVersion  int64             `json:"symptom_version,omitempty"`
	ActiveAssistID  string            `json:"active_assist_id,omitempty"`
	LatestFinding   *ticket.Milestone `json:"latest_finding,omitempty"`
	CanMarkResolved bool              `json:"can_mark_resolved"`
	Revision        int64             `json:"revision"`
}

func (s *Server) presentTicket(ctx context.Context, tk *domain.Ticket) ticketDetail {
	tk = domain.CloneNormalizedTicket(tk)
	events, eventsErr := s.store.ListTicketEvents(ctx, tk.ID)
	view := ticketDetail{Ticket: tk, Source: s.ticketSource(ctx, tk, events), ActiveAssistID: tk.ActiveAssistID, Revision: tk.Revision, CanMarkResolved: ticket.CanMarkResolved(tk)}
	view.SymptomImages = s.ticketSymptomImageURLs(tk.ID, "/api/v1/tickets/"+url.PathEscape(tk.ID)+"/symptom-images/")
	if item, err := s.store.GetSymptom(ctx, tk.ID); err == nil && item != nil {
		view.SymptomText = domain.NormalizeModelText(item.Text)
		view.SymptomVersion = item.Version
	}
	if eventsErr == nil {
		view.LatestFinding = ticket.LatestFindingMilestone(ticket.ProjectMilestones(events))
	}
	return view
}

func requestHash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func (s *Server) handleSupplement(w http.ResponseWriter, r *http.Request) {
	s.handleCollaboration(w, r, false)
}

func (s *Server) handleTechAssistReply(w http.ResponseWriter, r *http.Request) {
	s.handleCollaboration(w, r, true)
}

func (s *Server) handleCollaboration(w http.ResponseWriter, r *http.Request, assist bool) {
	ctx := r.Context()
	id := chi.URLParam(r, "id")
	tk, err := s.store.GetTicket(ctx, id)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	material, err := s.readMaterial(w, r, id)
	defer material.cleanup()
	if err != nil {
		return
	}
	if strings.TrimSpace(material.content) == "" && len(material.files) == 0 {
		writeErr(w, 400, "请填写补充说明或上传文件")
		return
	}
	explicit := assist && (material.assistID != "" || material.revision != nil)
	if (!assist || explicit) && material.clientID == "" {
		writeErr(w, 400, "缺少 client_request_id")
		return
	}
	u := auth.CurrentUser(ctx)
	operation, typ := "supplement", "supplement_received"
	if assist {
		operation, typ = "tech_assist_reply", "tech_assist_replied"
	}
	var key *domain.RequestKey
	if material.clientID != "" {
		key = &domain.RequestKey{Actor: u.ID, Operation: operation, ClientRequestID: material.clientID,
			Hash: requestHash(operation, material.assistID, material.content, material.filesHash)}
		if prior, found, e := s.store.LookupTicketWrite(ctx, id, *key); e != nil {
			writeStoreErr(w, e)
			return
		} else if found {
			writeTicketResult(w, prior)
			return
		}
	}
	now := time.Now().UTC()
	resumes := false
	switch {
	case explicit:
		if tk.Status != domain.TicketStatusWaitingTechAssist || tk.HandlingMode != domain.HandlingModeAI ||
			material.assistID == "" || material.assistID != tk.ActiveAssistID || material.revision == nil || *material.revision != tk.Revision {
			writeErr(w, 409, "协助请求已变化，请刷新后重试")
			return
		}
		if err := ticket.ApplyTechAssistReply(tk, now); err != nil {
			writeErr(w, 409, err.Error())
			return
		}
		resumes = true
	case tk.Status == domain.TicketStatusClosed:
		writeErr(w, 400, "已关闭的工单不能补充")
		return
	case !assist && (tk.HandlingMode == domain.HandlingModeHuman || tk.Status == domain.TicketStatusWaitingTechAssist):
		tk.UpdatedAt = now
	default:
		if err := ticket.ApplyCollaboration(tk, now); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		resumes = tk.HandlingMode == domain.HandlingModeAI && tk.Status == domain.TicketStatusInvestigating
	}
	if resumes {
		tk.TechAssistPrompt = ""
	}
	ev := newTicketEvent(id, typ, "human:"+u.Username, map[string]any{"user_name": u.DisplayName, "content_md": material.content,
		"files": material.files, "resumes_agent": resumes, "assist_request_id": material.assistID})
	ev.SourceKey = domain.SourceKey(operation, material.clientID)
	if resumes {
		ev.AgentTrigger = "ticket.message_appended"
		if assist {
			ev.AgentTrigger = "ticket.tech_assist_replied"
		}
	}
	message := "材料已收到"
	if resumes {
		message = "已提交补充并安排智能体继续排查"
	}
	view := s.presentTicket(ctx, tk)
	view.Revision++
	result, err := s.store.CommitTicketWrite(ctx, tk, key, 200, []*domain.TicketEvent{ev}, func() ([]byte, error) {
		return json.Marshal(map[string]any{"ticket": view, "uploaded_files": material.files, "message": message})
	})
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	material.committed = !result.Replayed
	writeTicketResult(w, result)
}

func writeTicketResult(w http.ResponseWriter, result store.WriteResult) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(result.Status)
	_, _ = w.Write(result.Body)
}

func writeStoreErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, "工单已更新，请刷新后重试")
	case errors.Is(err, store.ErrDuplicate):
		writeErr(w, http.StatusConflict, "这份材料已经收到")
	case errors.Is(err, store.ErrInvalidInput):
		writeErr(w, http.StatusBadRequest, "补充内容无法保存")
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "ticket not found")
	default:
		writeErr(w, http.StatusInternalServerError, "保存工单失败")
	}
}

type collaborationMaterial struct {
	content, clientID, assistID, filesHash string
	files, saved                           []string
	revision                               *int64
	committed                              bool
}

func (m *collaborationMaterial) cleanup() {
	if !m.committed {
		for _, path := range m.saved {
			_ = os.Remove(path)
		}
	}
}

func (s *Server) readMaterial(w http.ResponseWriter, r *http.Request, ticketID string) (*collaborationMaterial, error) {
	m := &collaborationMaterial{}
	fail := func() (*collaborationMaterial, error) { return m, errors.New("response written") }
	s.cfgMu.RLock()
	dataDir := s.cfg.Storage.DataDir
	s.cfgMu.RUnlock()
	r.Body = http.MaxBytesReader(w, r.Body, 64<<20)
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		var body struct {
			ContentMD       string   `json:"content_md"`
			Files           []string `json:"files,omitempty"`
			ClientRequestID string   `json:"client_request_id"`
			AssistID        string   `json:"assist_request_id"`
			Revision        *int64   `json:"expected_revision"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid body")
			return fail()
		}
		for _, name := range body.Files {
			file, _, openErr := openTechAssistFile(dataDir, ticketID, name)
			if openErr != nil {
				writeErr(w, http.StatusBadRequest, "附件不存在或不属于此工单")
				return fail()
			}
			_ = file.Close()
			m.files = append(m.files, name)
		}
		m.content, m.clientID, m.assistID, m.revision = strings.TrimSpace(body.ContentMD), strings.TrimSpace(body.ClientRequestID), body.AssistID, body.Revision
		m.filesHash = requestHash(m.files...)
		return m, nil
	}
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, "协助内容超过 64 MiB")
		} else {
			writeErr(w, http.StatusBadRequest, "无法解析协助附件")
		}
		return fail()
	}
	defer r.MultipartForm.RemoveAll()
	m.clientID = strings.TrimSpace(r.FormValue("client_request_id"))
	m.assistID = strings.TrimSpace(r.FormValue("assist_request_id"))
	revision, err := formRevision(r.FormValue("expected_revision"))
	if err != nil {
		writeErr(w, 400, "工单版本格式有误")
		return fail()
	}
	m.revision = revision
	var fileHashes []string
	m.content = strings.TrimSpace(r.FormValue("content_md"))
	assistDir := filepath.Join(dataDir, "attachments", ticketID, "tech_assist")
	for _, fh := range r.MultipartForm.File["files"] {
		if err := os.MkdirAll(assistDir, 0o755); err != nil {
			writeErr(w, http.StatusInternalServerError, "无法创建协助附件目录")
			return fail()
		}
		if !validSinglePathName(fh.Filename) {
			writeErr(w, http.StatusBadRequest, "无效的附件名称")
			return fail()
		}
		src, err := fh.Open()
		if err != nil {
			writeErr(w, http.StatusBadRequest, "无法读取协助附件")
			return fail()
		}
		name := domain.NewID("file") + "_" + filepath.Base(fh.Filename)
		path := filepath.Join(assistDir, name)
		dst, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			_ = src.Close()
			writeErr(w, http.StatusInternalServerError, "无法保存协助附件")
			return fail()
		}
		m.saved = append(m.saved, path)
		hash := sha256.New()
		_, copyErr := io.Copy(io.MultiWriter(dst, hash), src)
		fileHashes = append(fileHashes, fh.Filename, hex.EncodeToString(hash.Sum(nil)))
		permissionErr := dst.Chown(-1, sandbox.SharedGroupID())
		if permissionErr == nil {
			permissionErr = dst.Chmod(0o640)
		}
		closeErr := dst.Close()
		_ = src.Close()
		if copyErr != nil || permissionErr != nil || closeErr != nil {
			writeErr(w, http.StatusInternalServerError, "无法写入协助附件")
			return fail()
		}
		m.files = append(m.files, name)
	}
	m.filesHash = requestHash(fileHashes...)
	return m, nil
}

func (s *Server) ReviseSymptoms(ctx context.Context) error { return s.processSymptomJob(ctx) }

func (s *Server) PublishFindings(ctx context.Context) error { return s.processFindingJob(ctx) }

func formRevision(raw string) (*int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, err
	}
	return &n, nil
}
