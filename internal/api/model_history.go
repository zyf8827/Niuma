package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"niuma/internal/harness/llm"
)

var llmHistoryCredentials = regexp.MustCompile(`(?i)(\bBearer\s+)[^\s"\\]+|((?:"?(?:api[_-]?key|password|secret|access_token|webhook_secret)"?)\s*[:=]\s*"?)[^\s"&\\,}]+`)
var llmHistoryCredentialFields = regexp.MustCompile(`(?i)("(?:api[_-]?key|password|secret|access_token|webhook_secret)"\s*:\s*)"(?:[^"\\]|\\.)*"`)
var llmHistoryDatabaseCredentials = regexp.MustCompile(`(?i)(postgres(?:ql)?|mysql|mongodb(?:\+srv)?)://[^\s"/\\@]+:[^\s"/\\@]+@`)

func (s *Server) llmDetailRecorder() func(llm.ChatDetail) {
	s.cfgMu.RLock()
	if !s.cfg.Harness.LogLLMCallDetails {
		s.cfgMu.RUnlock()
		return nil
	}
	dir := filepath.Join(s.cfg.Storage.DataDir, "llm_history")
	databaseURL := s.cfg.Database.URL
	secrets := []string{databaseURL, s.cfg.Server.SessionSecret, s.cfg.Notify.SMTPPassword, s.cfg.LDAP.BindPassword}
	for _, provider := range s.cfg.LLM.Providers {
		secrets = append(secrets, provider.APIKey)
	}
	s.cfgMu.RUnlock()
	if parsed, err := url.Parse(databaseURL); err == nil && parsed.User != nil {
		password, _ := parsed.User.Password()
		secrets = append(secrets, password)
	}
	var substitutions []string
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		encoded, _ := json.Marshal(secret)
		substitutions = append(substitutions, secret, "[REDACTED]", string(encoded[1:len(encoded)-1]), "[REDACTED]")
	}
	replacer := strings.NewReplacer(substitutions...)
	return func(detail llm.ChatDetail) {
		detail.Request = redactLLMHistory(replacer.Replace(detail.Request))
		detail.Response = redactLLMHistory(replacer.Replace(detail.Response))
		number := ""
		if detail.TicketID != "" {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			if tk, err := s.store.GetTicket(ctx, detail.TicketID); err == nil {
				number = tk.Number
			}
			cancel()
		}
		entry := struct {
			llm.ChatDetail
			RequestRef   *llmHistoryRequestRef `json:"request_ref,omitempty"`
			ProjectID    string                `json:"project_id,omitempty"`
			TicketID     string                `json:"ticket_id,omitempty"`
			TicketNumber string                `json:"ticket_number,omitempty"`
			RunID        string                `json:"run_id,omitempty"`
			Role         string                `json:"role,omitempty"`
		}{detail, nil, detail.ProjectID, detail.TicketID, number, detail.RunID, detail.Role}
		ref, storeErr := storeLLMHistoryRequest(dir, detail.Request)
		if storeErr != nil && s.logger != nil {
			s.logger.Warn("store llm request blocks failed", "error", storeErr)
		}
		if ref != nil {
			entry.RequestRef = ref
			entry.Request = ""
		}
		raw, err := json.Marshal(entry)
		if err == nil {
			err = appendLLMHistory(dir, detail.StartedAt.Format("2006-01-02")+".jsonl.gz", raw)
		}
		if err != nil && s.logger != nil {
			s.logger.Warn("write llm call history failed", "error", err)
		}
	}
}

func redactLLMHistory(body string) string {
	body = llmHistoryCredentialFields.ReplaceAllString(body, "${1}\"[REDACTED]\"")
	body = llmHistoryCredentials.ReplaceAllString(body, "${1}${2}[REDACTED]")
	return llmHistoryDatabaseCredentials.ReplaceAllString(body, "${1}://[REDACTED]@")
}

// appendLLMHistory stores one record as a gzip member of the named day file. Members are
// independent, so stopping the process can only truncate the last record and concurrent callers
// keep the single-append guarantee of a plain line. Raw stream bodies are so redundant that this
// shrinks a day of history about fortyfold.
func appendLLMHistory(dir, name string, raw []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var member bytes.Buffer
	writer, err := gzip.NewWriterLevel(&member, gzip.DefaultCompression)
	if err != nil {
		return err
	}
	if _, err = writer.Write(append(raw, '\n')); err != nil {
		return err
	}
	if err = writer.Close(); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = file.Write(member.Bytes())
	return err
}
