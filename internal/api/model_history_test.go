package api

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/store"
)

func TestModelCallHistory_OptInRecordsStreamingBodyWithoutCredentials(t *testing.T) {
	const secret = "private-test-key"
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"完整回复 "+secret+"\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer model.Close()
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: model.URL, APIKey: secret}
	cfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "fixture"}
	st := store.NewMemoryStore()
	if err := st.CreateTicket(t.Context(), &domain.Ticket{ID: "tkt_history", Number: "TJ-3"}); err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg, st, nil, nil, nil, nil, nil)
	gateway := s.llmGateway(cfg.LLM)
	ctx := llm.WithCallAttr(t.Context(), llm.CallAttr{TicketID: "tkt_history", RunID: "run-1", Role: "ticket"})
	request := llm.ChatRequest{ProfileName: "test", Messages: []llm.Message{{Role: "user", Content: "完整输入 " + secret}}}
	dir := filepath.Join(cfg.Storage.DataDir, "llm_history")
	if _, err := gateway.Chat(ctx, request); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("disabled history created a directory: %v", err)
	}
	s.cfgMu.Lock()
	s.cfg.Harness.LogLLMCallDetails = true
	s.cfgMu.Unlock()
	if _, err := gateway.Chat(ctx, request); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, time.Now().UTC().Format("2006-01-02")+".jsonl.gz")
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	var entry struct {
		Request      string                `json:"request"`
		RequestRef   *llmHistoryRequestRef `json:"request_ref"`
		Response     string                `json:"response"`
		RunID        string                `json:"run_id"`
		CallID       string                `json:"call_id"`
		TicketNumber string                `json:"ticket_number"`
	}
	if err := json.Unmarshal(raw, &entry); err != nil || entry.RunID != "run-1" || entry.CallID == "" || entry.TicketNumber != "TJ-3" ||
		strings.Contains(string(raw), secret) ||
		entry.Request != "" || entry.RequestRef == nil || len(entry.RequestRef.Messages) != 1 ||
		!strings.Contains(entry.Response, "完整回复 [REDACTED]") ||
		!strings.Contains(entry.Response, "data: [DONE]") {
		t.Fatalf("unexpected diagnostic record: %s, %v", raw, err)
	}
	block, err := os.ReadFile(filepath.Join(dir, "blocks", entry.RequestRef.Messages[0].Body+".json"))
	if err != nil || !strings.Contains(string(block), "完整输入 [REDACTED]") || strings.Contains(string(block), secret) {
		t.Fatalf("unexpected model history block: %s, %v", block, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("history file permissions: %v, %v", info, err)
	}
}

func TestModelCallHistory_ReusesPrefixAndMediaAcrossRequests(t *testing.T) {
	dir := t.TempDir()
	const attachment = `{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}}`
	const prefix = `{"role":"system","content":"rules"}`
	first, err := storeLLMHistoryRequest(dir, `{"model":"fixture","messages":[`+prefix+`,{"role":"user","content":[{"type":"text","text":"first"},`+attachment+`]}]}`)
	if err != nil || first == nil {
		t.Fatalf("store first request: %v", err)
	}
	second, err := storeLLMHistoryRequest(dir, `{"model":"fixture","messages":[`+prefix+`,{"role":"user","content":[{"type":"text","text":"second"},`+attachment+`]}]}`)
	if err != nil || second == nil {
		t.Fatalf("store second request: %v", err)
	}
	if first.Shape != second.Shape || first.Messages[0].Body != second.Messages[0].Body ||
		first.Messages[1].Parts[0] == second.Messages[1].Parts[0] || first.Messages[1].Parts[1] != second.Messages[1].Parts[1] {
		t.Fatalf("unexpected block reuse: %+v, %+v", first, second)
	}
	files, err := os.ReadDir(filepath.Join(dir, "blocks"))
	if err != nil || len(files) != 6 {
		t.Fatalf("expected six unique blocks, got %d, %v", len(files), err)
	}
}

func TestLLMHistory_AppendsEachRecordAsItsOwnGzipMember(t *testing.T) {
	dir := t.TempDir()
	first := []byte(`{"call_id":"lchat_1"}`)
	second := []byte(`{"call_id":"lchat_2"}`)
	if err := appendLLMHistory(dir, "2026-12-10.jsonl.gz", first); err != nil {
		t.Fatal(err)
	}
	if err := appendLLMHistory(dir, "2026-12-10.jsonl.gz", second); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(filepath.Join(dir, "2026-12-10.jsonl.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(reader)
	if err != nil || string(raw) != string(first)+"\n"+string(second)+"\n" {
		t.Fatalf("unexpected history content: %q, %v", raw, err)
	}
}
