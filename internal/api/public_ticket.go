package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"niuma/internal/channel"
	"niuma/internal/domain"
	"niuma/internal/store"
	"niuma/internal/ticket"
)

func loadTicketLinkKey(dataDir string) ([]byte, error) {
	path := filepath.Join(dataDir, "ticket-link.key")
	if key, err := readTicketLinkKey(path); !errors.Is(err, os.ErrNotExist) {
		return key, err
	}
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(dataDir, ".ticket-link-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	key := make([]byte, 32)
	rand.Read(key)
	_, writeErr := file.Write(key)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return nil, err
	}
	// Publish the complete key without replacing a key created by another process.
	if err := os.Link(file.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	return readTicketLinkKey(path)
}

func readTicketLinkKey(path string) ([]byte, error) {
	key, err := os.ReadFile(path)
	if err == nil && len(key) != 32 {
		return nil, fmt.Errorf("invalid ticket link key length")
	}
	return key, err
}

func ticketLinkSignature(key []byte, id string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// ticketSignatureAlphabet is the base64url alphabet ticketLinkSignature uses.
const ticketSignatureAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"

// trimTicketSignature drops everything from the first character outside the
// signature alphabet. IM clients frequently auto-link the markdown trailer
// "[查看工单](<url>)" as plain text and keep the closing parenthesis, so
// links must survive such trailing punctuation.
func trimTicketSignature(signature string) string {
	return strings.TrimRightFunc(signature, func(r rune) bool {
		return !strings.ContainsRune(ticketSignatureAlphabet, r)
	})
}

func (s *Server) publicTicketURL(id string) string {
	base := s.publicBaseURL()
	if id == "" || base == "" {
		return ""
	}
	key, err := s.ticketLinkKey()
	if err != nil {
		s.logger.Error("public ticket link key unavailable", "error", err)
		return ""
	}
	return base + "/public/tickets/" + url.PathEscape(id) + "/" + ticketLinkSignature(key, id)
}

type publicTicketReply struct {
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"created_at"`
}

type publicTicket struct {
	Source            ticketSource        `json:"source"`
	Number            string              `json:"number"`
	Title             string              `json:"title"`
	Status            domain.TicketStatus `json:"status"`
	Priority          string              `json:"priority"`
	CreatedAt         time.Time           `json:"created_at"`
	UpdatedAt         time.Time           `json:"updated_at"`
	HumanConclusionMD string              `json:"human_conclusion_md,omitempty"`
	UserAdvice        string              `json:"user_advice,omitempty"`
	Resolution        string              `json:"resolution,omitempty"`
	FixedVersion      string              `json:"fixed_version,omitempty"`
	PendingQuestions  []string            `json:"pending_questions,omitempty"`
	LatestReply       *publicTicketReply  `json:"latest_reply,omitempty"`
	ProblemPhenomenon string              `json:"problem_phenomenon,omitempty"`
	SymptomText       string              `json:"symptom_text,omitempty"`
	SymptomImages     []string            `json:"symptom_images,omitempty"`
	LatestFinding     *ticket.Milestone   `json:"latest_finding,omitempty"`
	Milestones        []ticket.Milestone  `json:"milestones"`
}

func (s *Server) publicTicketLinkID(w http.ResponseWriter, r *http.Request) (string, string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	id := chi.URLParam(r, "id")
	signature := chi.URLParam(r, "signature")
	// The public page forwards the signature percent-encoded; decode before validating.
	if unescaped, err := url.PathUnescape(signature); err == nil {
		signature = unescaped
	}
	signature = trimTicketSignature(signature)
	if len(signature) != base64.RawURLEncoding.EncodedLen(sha256.Size) {
		writeErr(w, http.StatusNotFound, "工单链接无效")
		return "", ""
	}
	key, err := s.ticketLinkKey()
	if err != nil {
		s.logger.Error("public ticket link key unavailable", "error", err)
		writeErr(w, http.StatusServiceUnavailable, "暂时无法读取工单")
		return "", ""
	}
	if !hmac.Equal([]byte(signature), []byte(ticketLinkSignature(key, id))) {
		writeErr(w, http.StatusNotFound, "工单链接无效")
		return "", ""
	}
	return id, signature
}

func (s *Server) handlePublicTicket(w http.ResponseWriter, r *http.Request) {
	id, signature := s.publicTicketLinkID(w, r)
	if id == "" {
		return
	}
	tk, err := s.store.GetTicket(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "工单链接无效")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "暂时无法读取工单")
		return
	}
	events, err := s.store.ListTicketEvents(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "暂时无法读取工单")
		return
	}
	tk = domain.CloneNormalizedTicket(tk)
	view := publicTicket{
		Source: s.ticketSource(r.Context(), tk, events), Number: tk.Number, Title: tk.Title, Status: tk.Status, Priority: tk.Priority,
		CreatedAt: tk.CreatedAt, UpdatedAt: tk.UpdatedAt, FixedVersion: tk.FixedVersion, Resolution: tk.Resolution,
		HumanConclusionMD: strings.TrimSpace(tk.HumanConclusionMD),
		Milestones:        []ticket.Milestone{},
	}
	if symptom, err := s.store.GetSymptom(r.Context(), id); err == nil && symptom != nil {
		view.SymptomText = domain.NormalizeModelText(symptom.Text)
	}
	view.SymptomImages = s.ticketSymptomImageURLs(id, "/api/v1/public/tickets/"+url.PathEscape(id)+"/"+signature+"/symptom-images/")
	view.Milestones = ticket.ProjectMilestones(events)
	view.LatestFinding = ticket.LatestFindingMilestone(view.Milestones)
	guard := channel.NewOutboundGuard()
	switch tk.Status {
	case domain.TicketStatusAnswered, domain.TicketStatusConfirmedIssue, domain.TicketStatusClosed:
		if tk.AIConclusion != nil {
			view.ProblemPhenomenon, _ = domain.CleanPublicText(tk.AIConclusion.ProblemPhenomenon)
			if guard.Check(nil, view.ProblemPhenomenon, false) != nil {
				view.ProblemPhenomenon = ""
			}
		}
		if view.HumanConclusionMD == "" && tk.AIConclusion != nil && guard.Check(nil, tk.AIConclusion.UserAdvice, false) == nil {
			view.UserAdvice = strings.TrimSpace(tk.AIConclusion.UserAdvice)
		}
	case domain.TicketStatusWaitingInfo:
		for _, question := range waitingInfoQuestions(domain.IMStatusEvent(tk.Status, events)) {
			if guard.Check(nil, question, false) == nil {
				view.PendingQuestions = append(view.PendingQuestions, question)
			}
		}
	}
	for i := len(events) - 1; i >= 0; i-- {
		event := events[i]
		if event.Type != "human_relay_sent" {
			continue
		}
		var reply publicTicketReply
		if json.Unmarshal(event.Payload, &reply) == nil && strings.TrimSpace(reply.Content) != "" {
			reply.CreatedAt = event.CreatedAt
			view.LatestReply = &reply
			break
		}
	}
	writeJSON(w, http.StatusOK, view)
}
