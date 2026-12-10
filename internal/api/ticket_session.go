package api

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"niuma/internal/harness/llm"
)

type ticketAgentSession struct {
	PromptVersion int             `json:"prompt_version,omitempty"`
	System        string          `json:"system,omitempty"`
	Messages      []llm.Message   `json:"messages"`
	LastEventID   string          `json:"last_event_id"`
	TriggerID     string          `json:"trigger_id"`
	Steering      map[string]bool `json:"steering,omitempty"`
}

func loadTicketAgentSession(path string) (ticketAgentSession, error) {
	var session ticketAgentSession
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return session, nil
	}
	if err != nil {
		return session, err
	}
	if err := json.Unmarshal(data, &session); err != nil {
		return ticketAgentSession{}, err
	}
	return session, nil
}

func saveTicketAgentSession(path string, session ticketAgentSession) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".session-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := json.NewEncoder(f).Encode(session); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
