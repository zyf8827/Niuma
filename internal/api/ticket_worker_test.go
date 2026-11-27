package api

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mendora/internal/auth"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/harness/memory"
	"mendora/internal/knowledge/builtin"
	"mendora/internal/store"
)

func TestTicketWorker_CreatesRunsAndResumesAfterTechAssist(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	project := &domain.Project{ID: "project", Key: "ERP"}
	if err := st.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	user := &domain.User{ID: "admin", Username: "admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}

	kb := builtin.NewService(t.TempDir())
	const kbPath = "faq/export.md"
	const excerpt = "请从历史记录下载导出文件。"
	if _, err := kb.Write(project.Key, kbPath, "# 导出\n\n"+excerpt, "test", "fixture"); err != nil {
		t.Fatal(err)
	}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		name := "request_tech_assist"
		args := `{"questions":["核对导出文件状态"]}`
		latest := req.Messages[len(req.Messages)-1].Content
		if strings.Contains(latest, "恢复智能体处理") {
			if !strings.Contains(latest, "2 条材料（1 条含文字、1 个附件）") ||
				!strings.Contains(latest, "人工补充已核实") || !strings.Contains(latest, "diagnostic.log") {
				t.Errorf("resume did not receive the full collaboration summary: %s", latest)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []any{map[string]any{
					"finish_reason": "stop", "message": map[string]string{"role": "assistant", "content": "已读取补充"},
				}},
			})
			return
		}
		for _, msg := range req.Messages {
			if msg.Role == "user" && strings.Contains(msg.Content, "已确认文件可下载") {
				if len(req.Messages) < 5 || req.Messages[2].Role != "assistant" || req.Messages[3].Role != "tool" {
					t.Error("follow-up did not restore the earlier tool call and result")
				}
				name = "submit_conclusion"
				citedText := excerpt
				if req.Messages[len(req.Messages)-1].Role != "tool" {
					citedText = "凭空捏造的证据"
				}
				args = `{"summary":"文件可下载","user_advice":"从历史记录下载","confidence":"high","evidence":[{"type":"kb","path":"` + kbPath + `","excerpt":"` + citedText + `"}]}`
				break
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []any{map[string]any{
						"id": "call_1", "type": "function",
						"function": map[string]string{"name": name, "arguments": args},
					}},
				},
			}},
		})
	}))
	defer model.Close()
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	cfg.LLM.DefaultModelProfile = "test"
	cfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: model.URL, APIKey: "test"}
	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, user.Username, "test")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg, st, authSvc, nil, kb, nil, slog.Default())
	router := s.Router()
	post := func(path, body string, status int) []byte {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s returned %d: %s", path, w.Code, w.Body)
		}
		return w.Body.Bytes()
	}
	var tk domain.Ticket
	if err := json.Unmarshal(post("/api/v1/projects/project/tickets", `{"title":"导出文件"}`, http.StatusCreated), &tk); err != nil {
		t.Fatal(err)
	}
	process := func(want domain.TicketStatus) *domain.Ticket {
		t.Helper()
		if err := s.ProcessTicketAgentEvent(context.Background()); err != nil {
			t.Fatal(err)
		}
		current, err := st.GetTicket(ctx, tk.ID)
		if err != nil || current.Status != want || current.HandlingMode != domain.HandlingModeAI {
			t.Fatalf("ticket = %+v, %v, expected %s in AI mode", current, err, want)
		}
		return current
	}
	process(domain.TicketStatusWaitingTechAssist)
	post("/api/v1/tickets/"+tk.ID+"/tech-assist", `{"content_md":"已确认文件可下载"}`, http.StatusOK)
	s = NewServer(cfg, st, authSvc, nil, kb, nil, slog.Default())
	router = s.Router()
	if current := process(domain.TicketStatusAnswered); current.AIConclusion == nil {
		t.Fatal("no documented conclusion")
	}
	runs, err := st.ListAgentRuns(ctx, tk.ID)
	if err != nil || len(runs) != 2 || runs[0].Status != "completed" || runs[1].Status != "completed" {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
	events, err := st.ListAgentEvents(ctx, runs[0].ID)
	if err != nil || len(events) == 0 {
		t.Fatalf("agent events = %+v, %v", events, err)
	}
	blocked := false
	for _, event := range events {
		blocked = blocked || (event.Type == "tool_result" && strings.Contains(string(event.Payload), "证据原文无法"))
	}
	if !blocked {
		t.Fatal("fabricated evidence was not rejected")
	}

	var humanTicket domain.Ticket
	if err := json.Unmarshal(post("/api/v1/projects/project/tickets", `{"title":"人工接管"}`, http.StatusCreated), &humanTicket); err != nil {
		t.Fatal(err)
	}
	post("/api/v1/tickets/"+humanTicket.ID+"/actions", `{"action":"takeover"}`, http.StatusOK)
	if err := s.ProcessTicketAgentEvent(ctx); err != nil {
		t.Fatal(err)
	}
	humanRuns, err := st.ListAgentRuns(ctx, humanTicket.ID)
	if err != nil || len(humanRuns) != 0 {
		t.Fatalf("human ticket started an AI run: %v, %v", humanRuns, err)
	}

	assistURL := "/api/v1/tickets/" + humanTicket.ID + "/tech-assist"
	var response struct {
		Ticket        domain.Ticket `json:"ticket"`
		UploadedFiles []string      `json:"uploaded_files"`
	}
	if err := json.Unmarshal(post(assistURL, `{"content_md":"人工补充已核实"}`, http.StatusOK), &response); err != nil {
		t.Fatal(err)
	}
	if response.Ticket.HandlingMode != domain.HandlingModeHuman || response.Ticket.Status != domain.TicketStatusHumanHandling {
		t.Fatalf("posting material changed human handling: %+v", response.Ticket)
	}
	var upload bytes.Buffer
	form := multipart.NewWriter(&upload)
	file, err := form.CreateFormFile("files", "diagnostic.log")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte("diagnostic output")); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, assistURL, &upload)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("upload failed: %d %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || len(response.UploadedFiles) != 1 {
		t.Fatalf("invalid upload response: %s %v", rec.Body, err)
	}
	attachment := filepath.Join(cfg.Storage.DataDir, "attachments", humanTicket.ID, "tech_assist", response.UploadedFiles[0])
	info, err := os.Stat(attachment)
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("attachment should be readable by sandbox group: %v %v", info, err)
	}
	if err := s.ProcessTicketAgentEvent(ctx); err != nil {
		t.Fatal(err)
	}
	if humanRuns, err := st.ListAgentRuns(ctx, humanTicket.ID); err != nil || len(humanRuns) != 0 {
		t.Fatalf("human collaboration woke the agent: %+v %v", humanRuns, err)
	}
	for i := 0; i < 21; i++ {
		if err := st.AppendTicketEvent(ctx, newTicketEvent(humanTicket.ID, "im_message", "human:test", nil)); err != nil {
			t.Fatal(err)
		}
	}
	var restored domain.Ticket
	if err := json.Unmarshal(post("/api/v1/tickets/"+humanTicket.ID+"/actions", `{"action":"return_to_ai"}`, http.StatusOK), &restored); err != nil {
		t.Fatal(err)
	}
	if restored.Status != domain.TicketStatusInvestigating || restored.HandlingMode != domain.HandlingModeAI {
		t.Fatalf("ticket did not return to AI: %+v", restored)
	}
	if err := s.ProcessTicketAgentEvent(ctx); err != nil {
		t.Fatal(err)
	}
	if humanRuns, err := st.ListAgentRuns(ctx, humanTicket.ID); err != nil || len(humanRuns) != 1 || humanRuns[0].Trigger != "ticket.return_to_ai" {
		t.Fatalf("expected one resume run, got %+v %v", humanRuns, err)
	}

	actionsURL := "/api/v1/tickets/" + humanTicket.ID + "/actions"
	post(actionsURL, `{"action":"close","resolution":"resolved"}`, http.StatusBadRequest)
	var closed domain.Ticket
	if err := json.Unmarshal(post(actionsURL, `{"action":"close","resolution":"unresolved","human_conclusion_md":"未取得复现日志，保留排查记录。"}`, http.StatusOK), &closed); err != nil {
		t.Fatal(err)
	}
	if closed.Status != domain.TicketStatusClosed || closed.Resolution != "unresolved" || closed.HumanConclusionMD != "未取得复现日志，保留排查记录。" {
		t.Fatalf("closure did not persist the outcome: %+v", closed)
	}
}

func TestTicketWorker_StopsAtTicketTokenCapAndProjectConcurrency(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	project := &domain.Project{ID: "project", Key: "ERP"}
	project.AgentConfig.TicketAgent.MaxConcurrent = 1
	project.AgentConfig.TicketAgent.MaxTokensPerTicket = 50
	if err := st.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	user := &domain.User{ID: "admin", Username: "admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	release := make(chan struct{})
	var releaseOnce sync.Once
	stopModel := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(stopModel)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []any{map[string]any{
						"id": "call_1", "type": "function",
						"function": map[string]string{"name": "request_tech_assist", "arguments": `{"questions":["等一下"]}`},
					}},
				},
			}},
		})
	}))
	defer model.Close()
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	cfg.LLM.DefaultModelProfile = "test"
	cfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: model.URL, APIKey: "test"}
	cfg.Sandbox.MaxGlobalConcurrentAgents = 4
	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, user.Username, "test")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg, st, authSvc, nil, nil, nil, slog.Default())
	router := s.Router()
	post := func(path, body string) domain.Ticket {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != http.StatusCreated {
			t.Fatalf("%s returned %d: %s", path, w.Code, w.Body)
		}
		var tk domain.Ticket
		if err := json.Unmarshal(w.Body.Bytes(), &tk); err != nil {
			t.Fatal(err)
		}
		return tk
	}
	capped := post("/api/v1/projects/project/tickets", `{"title":"已花完"}`)
	if err := st.CreateAgentRun(ctx, &domain.AgentRun{
		ID: "arun_spent", ProjectID: project.ID, TicketID: capped.ID, Role: domain.AgentRoleTicket,
		Status: "completed", TokensIn: 40, TokensOut: 20,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessTicketAgentEvent(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatalf("token cap still called the model %d times", calls.Load())
	}
	events, err := st.ListTicketEvents(ctx, capped.ID)
	if err != nil {
		t.Fatal(err)
	}
	seenBudget := false
	for _, ev := range events {
		if ev.Type == "agent_budget_exhausted" {
			seenBudget = true
		}
	}
	if !seenBudget {
		t.Fatal("missing agent_budget_exhausted event")
	}

	project.AgentConfig.TicketAgent.MaxTokensPerTicket = 3000000
	if err := st.UpdateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	first := post("/api/v1/projects/project/tickets", `{"title":"先跑"}`)
	second := post("/api/v1/projects/project/tickets", `{"title":"后跑"}`)
	errCh := make(chan error, 1)
	go func() { errCh <- s.ProcessTicketAgentEvent(context.Background()) }()
	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if calls.Load() == 0 {
		t.Fatal("first ticket never called the model")
	}
	done := make(chan error, 1)
	go func() { done <- s.ProcessTicketAgentEvent(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("second ticket was not deferred by max_concurrent")
	}
	if calls.Load() != 1 {
		t.Fatalf("model calls = %d, want 1 while the first run holds the slot", calls.Load())
	}
	stopModel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first run did not finish")
	}
	runs, err := st.ListAgentRuns(ctx, first.ID)
	if err != nil || len(runs) == 0 {
		t.Fatalf("first ticket runs = %+v, %v", runs, err)
	}
	secondRuns, err := st.ListAgentRuns(ctx, second.ID)
	if err != nil || len(secondRuns) != 0 {
		t.Fatalf("second ticket started: %+v, %v", secondRuns, err)
	}
}

func TestTicketAttachmentInventoryAndZIPLog(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "tech_assist")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "Desktop.zip"))
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	entry, err := z.Create("mic.log.gz")
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(entry)
	const line = "microphone connect timed out"
	if _, err := gz.Write([]byte(line)); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ticketAttachmentInventory(root), "/readonly/attachments/tech_assist/Desktop.zip") {
		t.Fatal("attachment inventory missing sandbox path")
	}
	id := "tech_assist/Desktop.zip!mic.log.gz"
	if !ticketAttachmentExists(root, id) {
		t.Fatal("ZIP log must pass the attachment existence check")
	}
	data, ok := resolveTicketLogEvidence(root, id, 1024)
	if !ok || string(data) != line {
		t.Fatalf("ZIP log = %q, found = %t", data, ok)
	}
	if _, ok := resolveTicketLogEvidence(root, "tech_assist/Desktop.zip!missing.log", 1024); ok {
		t.Fatal("missing entry must not validate")
	}
}

func TestTicketWorker_PreservesCachePrefixAcrossResumeAndAttachmentUpload(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	project := &domain.Project{ID: "project", Key: "ERP", ProfileMD: "ERP 项目档案"}
	if err := st.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	user := &domain.User{ID: "admin", Username: "admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}

	dataDir := t.TempDir()
	kb := builtin.NewService(dataDir)
	mem := memory.NewManager(dataDir)

	type capturedCall struct {
		system    string
		toolNames []string
		lastUser  string
	}
	var mu sync.Mutex
	var calls []capturedCall

	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		names := make([]string, 0, len(req.Tools))
		for _, td := range req.Tools {
			names = append(names, td.Function.Name)
		}
		mu.Lock()
		calls = append(calls, capturedCall{
			system:    req.Messages[0].Content,
			toolNames: names,
			lastUser:  req.Messages[len(req.Messages)-1].Content,
		})
		callNum := len(calls)
		mu.Unlock()

		name := "request_tech_assist"
		args := `{"questions":["请提供报错日志"]}`
		if callNum > 1 {
			name = "request_escalation"
			args = `{"reason":"已收到日志，转人工确认"}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []any{map[string]any{
						"id": "call_1", "type": "function",
						"function": map[string]string{"name": name, "arguments": args},
					}},
				},
			}},
		})
	}))
	defer model.Close()

	cfg := config.Default()
	cfg.Storage.DataDir = dataDir
	cfg.LLM.DefaultModelProfile = "test"
	cfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: model.URL, APIKey: "test"}
	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, user.Username, "test")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg, st, authSvc, mem, kb, nil, slog.Default())
	router := s.Router()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/project/tickets", strings.NewReader(`{"title":"登录超时","summary":"点击登录卡住"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create ticket returned %d: %s", rec.Code, rec.Body)
	}
	var tk domain.Ticket
	if err := json.Unmarshal(rec.Body.Bytes(), &tk); err != nil {
		t.Fatal(err)
	}

	// Run 1: no attachments yet.
	if err := s.ProcessTicketAgentEvent(ctx); err != nil {
		t.Fatal(err)
	}

	// Mutate Role Memory before Run 2 and upload an attachment via tech-assist.
	updatedMem := memory.Render(domain.AgentRoleTicket, 4000, "- 新置顶规则", "- 新沉淀经验", time.Now().UTC().Add(24*time.Hour))
	if _, err := mem.SaveHuman(ctx, project.Key, domain.AgentRoleTicket, updatedMem, "admin", "update memory"); err != nil {
		t.Fatal(err)
	}
	var upload bytes.Buffer
	form := multipart.NewWriter(&upload)
	if err := form.WriteField("content_md", "已上传服务端日志"); err != nil {
		t.Fatal(err)
	}
	fw, err := form.CreateFormFile("files", "server.log")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write([]byte("timeout error")); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	assistReq := httptest.NewRequest(http.MethodPost, "/api/v1/tickets/"+tk.ID+"/tech-assist", &upload)
	assistReq.Header.Set("Content-Type", form.FormDataContentType())
	assistReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	assistRec := httptest.NewRecorder()
	router.ServeHTTP(assistRec, assistReq)
	if assistRec.Code != http.StatusOK {
		t.Fatalf("tech-assist upload returned %d: %s", assistRec.Code, assistRec.Body)
	}

	// Run 2: resumes with attachment now present and memory mutated.
	if err := s.ProcessTicketAgentEvent(ctx); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("expected 2 LLM calls, got %d", len(calls))
	}
	if strings.Contains(calls[0].system, "updated_at:") {
		t.Fatalf("system prompt must not contain updated_at metadata: %s", calls[0].system)
	}
	if calls[0].system != calls[1].system {
		t.Fatalf("system prompt drifted across resume:\nrun1=%s\nrun2=%s", calls[0].system, calls[1].system)
	}
	if !reflect.DeepEqual(calls[0].toolNames, calls[1].toolNames) {
		t.Fatalf("tool list drifted after attachment upload:\nrun1=%v\nrun2=%v", calls[0].toolNames, calls[1].toolNames)
	}
	if strings.Contains(calls[1].lastUser, "每项证据必须提供可核对的原文") {
		t.Fatalf("resume user prompt should not repeat static first-turn boilerplate: %s", calls[1].lastUser)
	}
	if !strings.Contains(calls[1].lastUser, "server.log") || !strings.Contains(calls[1].lastUser, "已上传服务端日志") {
		t.Fatalf("resume user prompt missing new attachment or tech-assist note: %s", calls[1].lastUser)
	}
}
