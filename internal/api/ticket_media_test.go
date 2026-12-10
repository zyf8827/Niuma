package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/store"
	ticketstate "niuma/internal/ticket"
)

func TestTicketWorker_UsesEachModelsNativeMediaAndFallbackTools(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	project := &domain.Project{ID: "p1", Key: "TEST", Name: "Test"}
	project.AgentConfig.Models.RoleFallbackProfiles = map[string][]string{"ticket": {"audio", "text"}}
	if err := st.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	ticket := &domain.Ticket{
		ID: "tkt_media", ProjectID: project.ID, Number: "TEST-1", Title: "附件分析",
		Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI,
	}
	created := newTicketEvent(ticket.ID, "status_changed", "system", nil)
	created.AgentTrigger = "ticket.created"
	if err := st.CreateTicket(ctx, ticket, created); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	dir := filepath.Join(cfg.Storage.DataDir, "attachments", ticket.ID)
	if err := os.MkdirAll(filepath.Join(dir, "tech_assist"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"tech_assist/error.png": "image fixture", "recording.mp4": "video fixture", "voice.wav": "audio fixture",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("tech_assist/error.png", filepath.Join(dir, "ignored.png")); err != nil {
		t.Fatal(err)
	}

	var modelsMu sync.Mutex
	var models []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/audio/transcriptions" {
			if err := r.ParseMultipartForm(1 << 20); err != nil || r.FormValue("model") != "speech" {
				t.Errorf("invalid ASR request: %v", err)
			}
			f, _, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
			} else {
				defer f.Close()
				raw, err := io.ReadAll(f)
				if err != nil || string(raw) != "audio fixture" {
					t.Errorf("invalid audio upload: %q, %v", raw, err)
				}
			}
			_, _ = io.WriteString(w, `{"text":"现场报错"}`)
			return
		}

		var req struct {
			Model    string               `json:"model"`
			Messages json.RawMessage      `json:"messages"`
			Tools    []llm.ToolDefinition `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		modelsMu.Lock()
		models = append(models, req.Model)
		modelsMu.Unlock()
		body := string(req.Messages)
		seen := map[string]bool{}
		for _, def := range req.Tools {
			seen[def.Function.Name] = true
		}
		if !seen["visual_similar_search"] || !seen["request_info"] {
			t.Errorf("missing unrelated tools for %s", req.Model)
		}

		switch req.Model {
		case "vision":
			if !seen["ocr_parse"] || seen["video_extract_frames"] || !seen["audio_transcribe"] ||
				!strings.Contains(body, `"url":"data:image/png;base64,aW1hZ2UgZml4dHVyZQ=="`) ||
				!strings.Contains(body, `"url":"data:video/mp4;base64,dmlkZW8gZml4dHVyZQ=="`) ||
				!strings.Contains(body, "tech_assist/error.png") || strings.Contains(body, "ignored.png") ||
				strings.Contains(body, `"type":"input_audio"`) {
				t.Errorf("unexpected image/video request: %s, tools %v", body, seen)
			}
			w.WriteHeader(http.StatusBadRequest)
		case "audio":
			if !seen["ocr_parse"] || !seen["video_extract_frames"] || seen["audio_transcribe"] ||
				!strings.Contains(body, `"input_audio":{"data":"YXVkaW8gZml4dHVyZQ==","format":"wav"}`) ||
				strings.Contains(body, `"type":"image_url"`) || strings.Contains(body, `"type":"video_url"`) {
				t.Errorf("unexpected audio request: %s, tools %v", body, seen)
			}
			w.WriteHeader(http.StatusBadRequest)
		case "text":
			if !seen["ocr_parse"] || !seen["video_extract_frames"] || !seen["audio_transcribe"] ||
				strings.Contains(body, `"type":"input_audio"`) || strings.Contains(body, `"type":"image_url"`) {
				t.Errorf("unexpected text request: %s, tools %v", body, seen)
			}
			if strings.Contains(body, "现场报错") {
				_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"ask","type":"function","function":{"name":"request_info","arguments":"{\"questions\":[\"发生在什么时间？\"]}"}}]}}]}`)
			} else {
				_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"asr","type":"function","function":{"name":"audio_transcribe","arguments":"{\"file_id\":\"voice.wav\"}"}}]}}]}`)
			}
		default:
			t.Errorf("unexpected model %s", req.Model)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: server.URL, APIKey: "test"}
	cfg.LLM.DefaultModelProfile = "vision"
	cfg.LLM.ModelProfiles["vision"] = config.ModelProfile{
		Provider: "test", Model: "vision", InputModalities: []config.InputModality{config.InputImage, config.InputVideo},
	}
	cfg.LLM.ModelProfiles["audio"] = config.ModelProfile{
		Provider: "test", Model: "audio", InputModalities: []config.InputModality{config.InputAudio},
	}
	cfg.LLM.DefaultFallbackProfiles = []string{"audio"}
	cfg.LLM.ModelProfiles["text"] = config.ModelProfile{Provider: "test", Model: "text"}
	cfg.LLM.ModelProfiles["speech"] = config.ModelProfile{Kind: config.ModelKindASR, Provider: "test", Model: "speech"}
	cfg.LLM.RoleDefaultProfiles["asr"] = "speech"
	s := NewServer(cfg, st, nil, nil, nil, nil, slog.Default())
	if err := s.ProcessTicketAgentEvent(ctx); err != nil {
		t.Fatal(err)
	}
	updated, err := st.GetTicket(ctx, ticket.ID)
	modelsMu.Lock()
	firstRun := strings.Join(models, ",")
	modelsMu.Unlock()
	if err != nil || updated.Status != domain.TicketStatusWaitingInfo || firstRun != "vision,audio,text,text" {
		t.Fatalf("expected fallback to stay active through the first run, got ticket %+v, models %s, error %v", updated, firstRun, err)
	}

	if err := ticketstate.Transition(updated, domain.TicketStatusInvestigating, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	supplement := newTicketEvent(updated.ID, "supplement_received", "human:test", map[string]string{"content": "补充现场信息"})
	supplement.AgentTrigger = "ticket.message_appended"
	if err := st.UpdateTicket(ctx, updated, supplement); err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessTicketAgentEvent(ctx); err != nil {
		t.Fatal(err)
	}
	modelsMu.Lock()
	defer modelsMu.Unlock()
	if got := strings.Join(models, ","); got != firstRun+",vision,audio,text" {
		t.Fatalf("expected a new wake to retry the primary, got %s", got)
	}
}

func TestTicketWorker_DedicatedOCRSkipsPreloadingImagesAndUsesOCRProfile(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	project := &domain.Project{ID: "p_ocr", Key: "OCRTEST", Name: "OCR Test"}
	if err := st.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	tk := &domain.Ticket{
		ID: "tkt_ocr_first", ProjectID: project.ID, Number: "OCRTEST-1", Title: "截图报错",
		Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI,
	}
	created := newTicketEvent(tk.ID, "status_changed", "system", nil)
	created.AgentTrigger = "ticket.created"
	if err := st.CreateTicket(ctx, tk, created); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	dir := filepath.Join(cfg.Storage.DataDir, "attachments", tk.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "shot.png"), []byte("png-data"), 0o600); err != nil {
		t.Fatal(err)
	}

	var usedOCR, sawPreloadedImage bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string               `json:"model"`
			Messages json.RawMessage      `json:"messages"`
			Tools    []llm.ToolDefinition `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Model == "dedicated-ocr" {
			usedOCR = true
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"错误码 E_CERT_403"}}]}`)
			return
		}
		body := string(req.Messages)
		if strings.Contains(body, `"type":"image_url"`) {
			sawPreloadedImage = true
		}
		if strings.Contains(body, "E_CERT_403") {
			_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"done","type":"function","function":{"name":"submit_conclusion","arguments":"{\"problem_phenomenon\":\"截图报错 E_CERT_403\",\"summary\":\"证书权限错误\",\"user_advice\":\"请检查证书配置\",\"confidence\":\"high\",\"evidence\":[{\"type\":\"media\",\"file_id\":\"shot.png\",\"excerpt\":\"E_CERT_403\"}]}"}}]}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"ocr1","type":"function","function":{"name":"ocr_parse","arguments":"{\"file_id\":\"shot.png\"}"}}]}}]}`)
	}))
	defer srv.Close()

	cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: srv.URL, APIKey: "k"}
	cfg.LLM.DefaultModelProfile = "main_vl"
	cfg.LLM.ModelProfiles["main_vl"] = config.ModelProfile{
		Provider: "test", Model: "main-vl", InputModalities: []config.InputModality{config.InputImage},
	}
	cfg.LLM.ModelProfiles["ocr_prof"] = config.ModelProfile{
		Kind: config.ModelKindOCR, Provider: "test", Model: "dedicated-ocr",
	}
	cfg.LLM.RoleDefaultProfiles["ocr"] = "ocr_prof"

	s := NewServer(cfg, st, nil, nil, nil, nil, slog.Default())
	if err := s.ProcessTicketAgentEvent(ctx); err != nil {
		t.Fatal(err)
	}
	if !usedOCR || sawPreloadedImage {
		t.Fatalf("expected dedicated OCR without preloading images into chat, usedOCR=%v sawPreloadedImage=%v", usedOCR, sawPreloadedImage)
	}
	updated, err := st.GetTicket(ctx, tk.ID)
	if err != nil || updated.Status != domain.TicketStatusAnswered {
		t.Fatalf("expected answered ticket, got %+v err=%v", updated, err)
	}
}
