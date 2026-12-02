package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"niuma/internal/auth"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/knowledge/builtin"
	"niuma/internal/knowledge/sources"
	"niuma/internal/store"
)

func TestSourcesMediaAndUpdateSummaryWiring(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()

	// Verify MCP AllowTools enforcement at CallTool time.
	mcpDirect := sources.NewMCPSource(sources.MCPSourceConfig{
		ID:         "src_direct",
		Name:       "ops",
		Endpoint:   "http://127.0.0.1:0",
		AllowTools: []string{"get_status"},
	})
	if _, err := mcpDirect.CallTool(ctx, "delete_db", nil); err == nil || !strings.Contains(err.Error(), "allow_tools") {
		t.Fatalf("expected CallTool to reject unlisted tool, got %v", err)
	}

	// Mock Streamable HTTP MCP server.
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer mcp-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var rpc struct {
			Method string `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		switch rpc.Method {
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"tools": []any{map[string]any{"name": "get_order"}}}})
		case "tools/call":
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"order_id": "ORD-9", "status": "stuck"}})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer mcpSrv.Close()

	prj := &domain.Project{ID: "prj_ext", Key: "EXT", Name: "外部源测试", Status: "active"}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("testpass")
	if err != nil {
		t.Fatal(err)
	}
	user := &domain.User{ID: "admin", Username: "admin", DisplayName: "Admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}

	dataDir := t.TempDir()
	kb := builtin.NewService(dataDir)
	const kbPath = "runbooks/order.md"
	const kbExcerpt = "订单卡住需核对状态。"
	if _, err := kb.Write(prj.Key, kbPath, "# 订单\n\n"+kbExcerpt, "test", "fixture"); err != nil {
		t.Fatal(err)
	}

	step := 0
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []llm.Message        `json:"messages"`
			Tools    []llm.ToolDefinition `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		step++
		toolNames := map[string]bool{}
		for _, td := range req.Tools {
			toolNames[td.Function.Name] = true
		}
		for _, want := range []string{"mcp_erp_api", "ocr_parse", "video_extract_frames", "visual_similar_search", "update_summary"} {
			if !toolNames[want] {
				t.Errorf("expected tool %s mounted, got %+v", want, toolNames)
			}
		}
		var name, args string
		switch step {
		case 1:
			name = "mcp_erp_api"
			args = `{"tool":"get_order","arguments":{"id":"ORD-9"}}`
		case 2:
			last := req.Messages[len(req.Messages)-1]
			if !strings.Contains(last.Content, "ORD-9") {
				t.Errorf("expected MCP tool result, got %+v", last)
			}
			name = "update_summary"
			args = `{"summary":"订单 ORD-9 状态异常卡滞"}`
		default:
			name = "submit_conclusion"
			args = `{"problem_phenomenon":"操作时出现异常","summary":"订单卡滞","user_advice":"请联系管理员刷新订单状态","confidence":"high","evidence":[{"type":"kb","path":"` + kbPath + `","excerpt":"` + kbExcerpt + `"}]}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []any{map[string]any{
						"id": "c_1", "type": "function",
						"function": map[string]string{"name": name, "arguments": args},
					}},
				},
			}},
		})
	}))
	defer modelSrv.Close()

	sysCfg := config.Default()
	sysCfg.Storage.DataDir = dataDir
	sysCfg.LLM.DefaultModelProfile = "test"
	sysCfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	sysCfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: modelSrv.URL, APIKey: "secret-key"}

	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, user.Username, "testpass")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(sysCfg, st, authSvc, nil, kb, nil, slog.Default())
	router := s.Router()

	// Configure external MCP source via API -> headers must be redacted in response and preserved on next PUT.
	cfgPayload := `{
		"external_sources": [{
			"id": "src_mcp_1",
			"kind": "mcp",
			"name": "erp_api",
			"description": "订单查询",
			"enabled": true,
			"endpoint": "` + mcpSrv.URL + `",
			"headers": {"Authorization": "Bearer mcp-secret"},
			"allow_tools": ["get_order"]
		}]
	}`
	putReq := httptest.NewRequest(http.MethodPut, "/api/v1/projects/"+prj.ID+"/agent-config", strings.NewReader(cfgPayload))
	putReq.Header.Set("Content-Type", "application/json")
	putReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	putResp := httptest.NewRecorder()
	router.ServeHTTP(putResp, putReq)
	if putResp.Code != http.StatusOK {
		t.Fatalf("update agent config failed: %d %s", putResp.Code, putResp.Body)
	}
	if strings.Contains(putResp.Body.String(), "mcp-secret") {
		t.Fatalf("secret header leaked in API response: %s", putResp.Body.String())
	}

	// Test external source connectivity endpoint.
	testReq := httptest.NewRequest(http.MethodPost, "/api/v1/projects/"+prj.ID+"/external-sources/test",
		strings.NewReader(`{"id":"src_mcp_1","kind":"mcp","name":"erp_api","endpoint":"`+mcpSrv.URL+`"}`))
	testReq.Header.Set("Content-Type", "application/json")
	testReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	testResp := httptest.NewRecorder()
	router.ServeHTTP(testResp, testReq)
	if testResp.Code != http.StatusOK || !strings.Contains(testResp.Body.String(), `"ok":true`) {
		t.Fatalf("external source test failed: %d %s", testResp.Code, testResp.Body.String())
	}

	// Create ticket + attachment dir so media toolset is also mounted.
	tkReq := httptest.NewRequest(http.MethodPost, "/api/v1/projects/"+prj.ID+"/tickets", strings.NewReader(`{"title":"订单卡住"}`))
	tkReq.Header.Set("Content-Type", "application/json")
	tkReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	tkResp := httptest.NewRecorder()
	router.ServeHTTP(tkResp, tkReq)
	if tkResp.Code != http.StatusCreated {
		t.Fatalf("create ticket failed: %d %s", tkResp.Code, tkResp.Body)
	}
	var tk domain.Ticket
	_ = json.Unmarshal(tkResp.Body.Bytes(), &tk)
	attachDir := filepath.Join(dataDir, "attachments", tk.ID)
	if err := os.MkdirAll(attachDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := s.ProcessTicketAgentEvent(context.Background()); err != nil {
		t.Fatal(err)
	}
	updated, err := st.GetTicket(ctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Status != domain.TicketStatusAnswered || updated.Summary != "订单 ORD-9 状态异常卡滞" {
		t.Fatalf("expected ticket answered with updated summary, got %+v", updated)
	}
}

func TestResolveAttachmentContainerPath(t *testing.T) {
	attachDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(attachDir, "tech_assist"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"tech_assist/dtatt_1.jfif", "photo.png"} {
		if err := os.WriteFile(filepath.Join(attachDir, filepath.FromSlash(rel)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Explicit paths map under the sandbox's read-only attachment mount.
	p, err := resolveAttachmentContainerPath(attachDir, "tech_assist/dtatt_1.jfif")
	if err != nil || p != "/readonly/attachments/tech_assist/dtatt_1.jfif" {
		t.Fatalf("expected the sandbox attachment path, got %q, %v", p, err)
	}
	// Bare IDs fall back to tech_assist/, exactly like resolveAttachmentHostPath.
	p, err = resolveAttachmentContainerPath(attachDir, "dtatt_1.jfif")
	if err != nil || p != "/readonly/attachments/tech_assist/dtatt_1.jfif" {
		t.Fatalf("expected the tech_assist fallback, got %q, %v", p, err)
	}
	if p, err = resolveAttachmentContainerPath(attachDir, "photo.png"); err != nil || p != "/readonly/attachments/photo.png" {
		t.Fatalf("expected a root attachment, got %q, %v", p, err)
	}
	// The host and sandbox resolvers must agree on what exists.
	if _, err = resolveAttachmentHostPath(attachDir, "dtatt_1.jfif"); err != nil {
		t.Fatalf("host resolver should accept what the sandbox resolver accepts: %v", err)
	}

	for _, bad := range []string{"", ".", "../../etc/passwd", "tech_assist/../../x", "missing.png", "tech_assist"} {
		if got, err := resolveAttachmentContainerPath(attachDir, bad); err == nil {
			t.Fatalf("file_id %q must be rejected, got %q", bad, got)
		}
	}
	if _, err := resolveAttachmentContainerPath("", "photo.png"); err == nil {
		t.Fatal("a ticket without attachments must not resolve anything")
	}
}
