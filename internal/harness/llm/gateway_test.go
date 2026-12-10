package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"niuma/internal/config"
	"niuma/internal/domain"
)

func TestResolveModel_Inheritance(t *testing.T) {
	sys := config.Default().LLM

	// 1. Project role override wins
	res, err := ResolveModel(domain.AgentRoleDispatcher, domain.ProjectModelConfig{
		Default:    "strong",
		Dispatcher: "strong",
	}, sys)
	if err != nil || res.ProfileName != "strong" || res.Source != "project_role" {
		t.Fatalf("expected project_role strong, got %+v err=%v", res, err)
	}

	// 2. Project default overrides system role default
	res, err = ResolveModel(domain.AgentRoleDispatcher, domain.ProjectModelConfig{
		Default: "strong",
	}, sys)
	if err != nil || res.ProfileName != "strong" || res.Source != "project_default" {
		t.Fatalf("expected project_default strong, got %+v err=%v", res, err)
	}

	// 3. System role default when project leaves blank
	res, err = ResolveModel(domain.AgentRoleDispatcher, domain.ProjectModelConfig{}, sys)
	if err != nil || res.ProfileName != "fast" || res.Source != "system_role" {
		t.Fatalf("expected system_role fast, got %+v err=%v", res, err)
	}

	// 4. System global default when both project and system role are blank
	res, err = ResolveModel(domain.AgentRoleTicket, domain.ProjectModelConfig{}, sys)
	if err != nil || res.ProfileName != "strong" || res.Source != "system_default" {
		t.Fatalf("expected system_default strong, got %+v err=%v", res, err)
	}
}

func TestResolveModel_KnowledgeMigrationFollowsCuratorUntilOverridden(t *testing.T) {
	sys := config.Default().LLM

	// 1. The project's kb_migrator slot wins
	res, err := ResolveModel(domain.AgentRoleKBMigrator, domain.ProjectModelConfig{
		Curator:    "fast",
		KBMigrator: "strong",
	}, sys)
	if err != nil || res.ProfileName != "strong" || res.Source != "project_role" {
		t.Fatalf("expected project_role strong, got %+v err=%v", res, err)
	}

	// 2. Empty, it resolves to whatever the curator gets: here the curator's project slot
	res, err = ResolveModel(domain.AgentRoleKBMigrator, domain.ProjectModelConfig{Curator: "fast"}, sys)
	if err != nil || res.ProfileName != "fast" || res.Source != "project_role" {
		t.Fatalf("expected the curator's fast, got %+v err=%v", res, err)
	}

	// 3. ... there the project default
	res, err = ResolveModel(domain.AgentRoleKBMigrator, domain.ProjectModelConfig{Default: "strong"}, sys)
	if err != nil || res.ProfileName != "strong" || res.Source != "project_default" {
		t.Fatalf("expected project_default strong, got %+v err=%v", res, err)
	}

	// 4. ... and with nothing set, the system default
	res, err = ResolveModel(domain.AgentRoleKBMigrator, domain.ProjectModelConfig{}, sys)
	if err != nil || res.ProfileName != "strong" || res.Source != "system_default" {
		t.Fatalf("expected system_default strong, got %+v err=%v", res, err)
	}
}

func TestResolveModel_KnowledgeMigrationUsesSystemRoleOverride(t *testing.T) {
	sys := config.Default().LLM
	sys.RoleDefaultProfiles["kb_migrator"] = "fast"
	res, err := ResolveModel(domain.AgentRoleKBMigrator, domain.ProjectModelConfig{Curator: "strong"}, sys)
	if err != nil || res.ProfileName != "fast" || res.Source != "system_role" {
		t.Fatalf("expected explicit system migration model, got %+v, %v", res, err)
	}
}

func TestResolveCapability_DefaultFallbacks(t *testing.T) {
	sys := config.Default().LLM
	proj := domain.ProjectModelConfig{}

	vis, err := ResolveCapability(config.ModelKindVision, proj, sys)
	if err != nil || vis.Mode != CapabilityModeFallbackLLM || vis.ProfileName != "strong" {
		t.Fatalf("expected vision fallback to main llm strong, got %+v err=%v", vis, err)
	}

	ocr, err := ResolveCapability(config.ModelKindOCR, proj, sys)
	if err != nil || ocr.Mode != CapabilityModeBuiltin {
		t.Fatalf("expected ocr builtin mode, got %+v err=%v", ocr, err)
	}

	for _, kind := range []config.ModelKind{config.ModelKindASR, config.ModelKindEmbedding, config.ModelKindRerank} {
		capRes, err := ResolveCapability(kind, proj, sys)
		if err != nil || capRes.Mode != CapabilityModeDisabled {
			t.Fatalf("expected %s disabled by default, got %+v err=%v", kind, capRes, err)
		}
	}
}

func TestGateway_ChatMergesArbitraryParamsAndProtectsCoreFields(t *testing.T) {
	var captured map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"qwen3-max","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
	}))
	defer ts.Close()

	cfg := config.LLMConfig{
		Providers: map[string]config.ProviderConfig{
			"mock": {BaseURL: ts.URL, APIKey: "k"},
		},
		ModelProfiles: map[string]config.ModelProfile{
			"qwen_think": {
				Kind:     config.ModelKindLLM,
				Provider: "mock",
				Model:    "qwen3-max",
				Params: map[string]any{
					"model":           "should-not-override",
					"temperature":     0.25,
					"enable_thinking": true,
					"thinking_budget": 4096,
				},
			},
		},
	}
	gw := NewGateway(cfg, nil)
	_, err := gw.Chat(context.Background(), ChatRequest{
		ProfileName: "qwen_think",
		Messages:    []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Chat failed: %v", err)
	}
	if captured["model"] != "qwen3-max" {
		t.Fatalf("protected model field was overwritten: %v", captured["model"])
	}
	if captured["temperature"] != 0.25 || captured["enable_thinking"] != true || captured["thinking_budget"] != float64(4096) {
		t.Fatalf("expected params merged into payload, got %+v", captured)
	}
}

type captureUsage struct {
	items []CallUsage
}

func (c *captureUsage) RecordLLMCall(_ context.Context, usage CallUsage) {
	c.items = append(c.items, usage)
}

func TestGateway_RecordsAttributedChatOnce(t *testing.T) {
	attempts := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"qwen3-max","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
	}))
	defer ts.Close()

	cfg := config.LLMConfig{
		Providers:     map[string]config.ProviderConfig{"mock": {BaseURL: ts.URL, APIKey: "k"}},
		ModelProfiles: map[string]config.ModelProfile{"strong": {Kind: config.ModelKindLLM, Provider: "mock", Model: "qwen3-max"}},
	}
	gw := NewGateway(cfg, nil)
	got := &captureUsage{}
	gw.SetUsageRecorder(got)

	ctx := WithCallAttr(context.Background(), CallAttr{ProjectID: "p1", TicketID: "t1", RunID: "r1", Role: "ticket"})
	if _, err := gw.Chat(ctx, ChatRequest{ProfileName: "strong", Messages: []Message{{Role: "user", Content: "hi"}}}); err != nil {
		t.Fatalf("Chat failed: %v", err)
	}
	if _, err := gw.Chat(context.Background(), ChatRequest{ProfileName: "strong", Messages: []Message{{Role: "user", Content: "probe"}}}); err != nil {
		t.Fatalf("unattributed Chat failed: %v", err)
	}
	if len(got.items) != 1 {
		t.Fatalf("recorded %d calls, want 1 (retry and probe excluded)", len(got.items))
	}
	item := got.items[0]
	if item.Model != "qwen3-max" || item.TokensIn != 10 || item.TokensOut != 5 || item.Role != "ticket" || item.TicketID != "t1" || item.Profile != "strong" {
		t.Fatalf("usage %+v", item)
	}
}

func TestGateway_RetriesAndFallsBack(t *testing.T) {
	primaryAttempts := 0
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		primaryAttempts++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer primarySrv.Close()

	fallbackCalls := 0
	fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fallbackCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"qwen-max","choices":[{"message":{"role":"assistant","content":"ok-from-fallback"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3}}`))
	}))
	defer fallbackSrv.Close()

	cfg := config.LLMConfig{
		Providers: map[string]config.ProviderConfig{
			"primary": {BaseURL: primarySrv.URL, APIKey: "k1"},
			"backup":  {BaseURL: fallbackSrv.URL, APIKey: "k2"},
		},
		ModelProfiles: map[string]config.ModelProfile{
			"strong": {
				Kind:     config.ModelKindLLM,
				Provider: "primary",
				Model:    "deepseek-chat",
				Fallback: []string{"backup/qwen-max"},
			},
		},
	}
	gw := NewGateway(cfg, nil)
	var attempts []ChatDetail
	gw.SetChatDiagnostics(func() func(ChatDetail) {
		return func(detail ChatDetail) { attempts = append(attempts, detail) }
	})
	resp, err := gw.Chat(context.Background(), ChatRequest{
		ProfileName: "strong",
		Messages:    []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Chat failed: %v", err)
	}
	if primaryAttempts != 3 {
		t.Fatalf("expected 3 primary attempts (1 + 2 retries), got %d", primaryAttempts)
	}
	if fallbackCalls != 1 || resp.Message.Content != "ok-from-fallback" {
		t.Fatalf("expected fallback response, got calls=%d resp=%+v", fallbackCalls, resp)
	}
	if len(attempts) != 4 || attempts[0].CallID == "" {
		t.Fatalf("expected four attributed attempts, got %d", len(attempts))
	}
	for _, attempt := range attempts {
		if attempt.CallID != attempts[0].CallID {
			t.Fatal("retry or fallback changed the logical call ID")
		}
	}
}

func TestGateway_SSEStreamingToolCallsAndIdleTimeout(t *testing.T) {
	streamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{
			`data: {"model":"mimo-v2.6-flash","choices":[{"delta":{"role":"assistant","content":"分析中"}}]}`,
			`data: {"model":"mimo-v2.6-flash","choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"write_kb_doc","arguments":"{\"path\":\"faq/"}}]}}]}`,
			`data: {"model":"mimo-v2.6-flash","choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"test.md\"}"}}]},"finish_reason":"tool_calls"}]}`,
			`data: {"model":"mimo-v2.6-flash","choices":[],"usage":{"prompt_tokens":120,"completion_tokens":45}}`,
			`data: [DONE]`,
		}
		for _, c := range chunks {
			_, _ = w.Write([]byte(c + "\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(15 * time.Millisecond)
		}
	}))
	defer streamSrv.Close()

	cfg := config.LLMConfig{
		Providers: map[string]config.ProviderConfig{
			"p1": {BaseURL: streamSrv.URL, APIKey: "k1"},
		},
		ModelProfiles: map[string]config.ModelProfile{
			"strong": {Kind: config.ModelKindLLM, Provider: "p1", Model: "mimo-v2.6-flash"},
		},
	}
	gw := NewGateway(cfg, nil)
	gw.SetHTTPTimeout(60 * time.Millisecond) // Total stream takes ~75ms (> 60ms) but each chunk is 15ms (< 60ms)
	resp, err := gw.Chat(context.Background(), ChatRequest{
		ProfileName: "strong",
		Messages:    []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("streaming Chat failed: %v", err)
	}
	if resp.Message.Content != "分析中" || len(resp.Message.ToolCalls) != 1 || resp.Message.ToolCalls[0].Function.Arguments != `{"path":"faq/test.md"}` {
		t.Fatalf("unexpected streamed response: %+v", resp)
	}
	if resp.TokensIn != 120 || resp.TokensOut != 45 || resp.FinishReason != "tool_calls" {
		t.Fatalf("unexpected usage/finish: %+v", resp)
	}

	// Stalled stream must fail fast with ErrStreamIdleTimeout and NOT retry 3 times.
	attempts := 0
	stallSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.Header().Set("Content-Type", "text/event-stream")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer stallSrv.Close()

	cfg.Providers["p1"] = config.ProviderConfig{BaseURL: stallSrv.URL, APIKey: "k1"}
	gw2 := NewGateway(cfg, nil)
	gw2.SetHTTPTimeout(80 * time.Millisecond)
	_, err = gw2.Chat(context.Background(), ChatRequest{
		ProfileName: "strong",
		Messages:    []Message{{Role: "user", Content: "stall"}},
	})
	if !errors.Is(err, ErrStreamIdleTimeout) {
		t.Fatalf("expected ErrStreamIdleTimeout, got %v", err)
	}
	if attempts != 3 {
		t.Fatalf("expected idle timeout to honor the retry budget, got %d attempts", attempts)
	}
}

func TestGateway_ParsesCachedTokensFromJSONAndSSE(t *testing.T) {
	// 1. OpenAI/DashScope prompt_tokens_details.cached_tokens in JSON response.
	openAISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"qwen-plus","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":50,"prompt_tokens_details":{"cached_tokens":768}}}`))
	}))
	defer openAISrv.Close()

	// 2. DeepSeek prompt_cache_hit_tokens in SSE response.
	deepSeekSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"model\":\"deepseek-chat\",\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"model\":\"deepseek-chat\",\"choices\":[],\"usage\":{\"prompt_tokens\":2000,\"completion_tokens\":80,\"prompt_cache_hit_tokens\":1600}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer deepSeekSrv.Close()

	cfg := config.LLMConfig{
		Providers: map[string]config.ProviderConfig{
			"oa": {BaseURL: openAISrv.URL, APIKey: "k1"},
			"ds": {BaseURL: deepSeekSrv.URL, APIKey: "k2"},
		},
		ModelProfiles: map[string]config.ModelProfile{
			"fast":   {Kind: config.ModelKindLLM, Provider: "oa", Model: "qwen-plus"},
			"strong": {Kind: config.ModelKindLLM, Provider: "ds", Model: "deepseek-chat"},
		},
	}
	gw := NewGateway(cfg, nil)

	resp1, err := gw.Chat(context.Background(), ChatRequest{ProfileName: "fast", Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("JSON chat failed: %v", err)
	}
	if resp1.TokensIn != 1000 || resp1.CachedTokensIn != 768 || resp1.TokensOut != 50 {
		t.Fatalf("unexpected OpenAI cached usage: %+v", resp1)
	}

	resp2, err := gw.Chat(context.Background(), ChatRequest{ProfileName: "strong", Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("SSE chat failed: %v", err)
	}
	if resp2.TokensIn != 2000 || resp2.CachedTokensIn != 1600 || resp2.TokensOut != 80 {
		t.Fatalf("unexpected DeepSeek cached usage: %+v", resp2)
	}
}

func TestGateway_ScenarioFallbackDistinguishesQuotaFromRateLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		switch req.Model {
		case "primary":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"1308","message":"quota exhausted"}}`))
		case "limited":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":1302,"message":"rate limited"}}`))
		default:
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
		}
	}))
	defer srv.Close()

	gateway := NewGateway(config.LLMConfig{
		Providers: map[string]config.ProviderConfig{"test": {BaseURL: srv.URL}},
		ModelProfiles: map[string]config.ModelProfile{
			"primary": {Provider: "test", Model: "primary", Fallback: []string{"unused"}},
			"limited": {Provider: "test", Model: "limited"},
			"ready":   {Provider: "test", Model: "ready"},
		},
		RoleFallbackProfiles: map[string][]string{"scenario": {"limited", "ready"}},
	}, nil)
	gateway.SetRetryAttempts(2)
	var attempted []string
	gateway.SetChatDiagnostics(func() func(ChatDetail) {
		return func(detail ChatDetail) { attempted = append(attempted, detail.Model) }
	})
	response, err := gateway.Chat(t.Context(), ChatRequest{ProfileName: "primary", Scenario: "scenario"})
	if err != nil || response.Model != "ready" ||
		!slices.Equal(attempted, []string{"primary", "limited", "limited", "ready"}) {
		t.Fatalf("unexpected fallback sequence %v, response %+v, error %v", attempted, response, err)
	}
}

func TestGateway_ProjectAndGlobalFallbackPrecedence(t *testing.T) {
	primary := config.ModelProfile{Provider: "test", Model: "primary", Fallback: []string{"legacy"}}
	gateway := NewGateway(config.LLMConfig{
		ModelProfiles: map[string]config.ModelProfile{
			"project": {Provider: "test", Model: "project"},
			"scene":   {Provider: "test", Model: "scene"},
			"common":  {Provider: "test", Model: "common"},
			"legacy":  {Provider: "test", Model: "legacy"},
		},
		ProjectFallbackProfiles: map[string][]string{"dispatcher": {"project"}},
		RoleFallbackProfiles:    map[string][]string{"duty_chat": {"scene"}},
		DefaultFallbackProfiles: []string{"common"},
	}, nil)
	got := gateway.candidates(primary, "dispatcher", "duty_chat")
	if len(got) != 2 || got[1].Model != "project" {
		t.Fatalf("expected project override, got %v", got)
	}
	got = gateway.candidates(primary, "ticket", "")
	if len(got) != 2 || got[1].Model != "common" {
		t.Fatalf("expected global common fallback, got %v", got)
	}
	gateway.cfg.ProjectFallbackProfiles = nil
	got = gateway.candidates(primary, "dispatcher", "duty_chat")
	if len(got) != 2 || got[1].Model != "scene" {
		t.Fatalf("expected inherited system scene fallback, got %v", got)
	}
}

func TestGateway_ActiveCandidateTracksFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Model == "primary-vl" {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"1308","message":"quota exhausted"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	gw := NewGateway(config.LLMConfig{
		Providers: map[string]config.ProviderConfig{"test": {BaseURL: srv.URL}},
		ModelProfiles: map[string]config.ModelProfile{
			"primary": {
				Provider:        "test",
				Model:           "primary-vl",
				InputModalities: []config.InputModality{config.InputImage},
				Fallback:        []string{"text_fb"},
			},
			"text_fb": {
				Provider: "test",
				Model:    "fallback-text",
			},
		},
	}, nil)

	ctx := WithCallAttr(WithModelRun(t.Context()), CallAttr{Role: "ticket"})
	before, ok := gw.ActiveCandidate(ctx, "primary", "ticket", "")
	if !ok || before.Model != "primary-vl" || !before.SupportsInput(config.InputImage) {
		t.Fatalf("expected primary before chat, got %+v ok=%v", before, ok)
	}

	if _, err := gw.Chat(ctx, ChatRequest{
		ProfileName: "primary",
		Messages:    []Message{{Role: "user", Content: "hi"}},
	}); err != nil {
		t.Fatalf("chat failed: %v", err)
	}

	after, ok := gw.ActiveCandidate(ctx, "primary", "ticket", "")
	if !ok || after.Model != "fallback-text" || after.SupportsInput(config.InputImage) {
		t.Fatalf("expected fallback-text after fallback, got %+v ok=%v", after, ok)
	}
}

func TestGateway_HTTPErrorIncludesSafeSummaryAndDetectsContextLength(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.WriteHeader(http.StatusBadRequest)
		switch req.Model {
		case "param-err":
			_, _ = w.Write([]byte(`{"error":{"code":"400","message":"Param Incorrect","param":"content is not set","type":""}}`))
		default:
			_, _ = w.Write([]byte(`{"error":{"code":"context_length_exceeded","message":"secret-key leaked echo: maximum context length is 128000 tokens","type":"invalid_request_error"}}`))
		}
	}))
	defer srv.Close()

	gw := NewGateway(config.LLMConfig{
		Providers: map[string]config.ProviderConfig{
			"mimo":     {BaseURL: srv.URL, APIKey: "secret-key"},
			"deepseek": {BaseURL: "https://api.deepseek.com/v1", APIKey: "secret-key"},
		},
		ModelProfiles: map[string]config.ModelProfile{
			"plain": {Provider: "mimo", Model: "param-err"},
			"think": {Provider: "mimo", Model: "too-long", ThinkingReplay: config.ThinkingReplayAll},
		},
	}, nil)

	// Non-thinking request preserves code/param/message.
	_, err := gw.Chat(t.Context(), ChatRequest{
		ProfileName: "plain",
		Messages:    []Message{{Role: "user", Content: "hi"}},
	})
	if err == nil || !strings.Contains(err.Error(), "param=content is not set") || !strings.Contains(err.Error(), "message=Param Incorrect") {
		t.Fatalf("expected param and message in error, got %v", err)
	}
	if errors.Is(err, ErrContextLengthExceeded) {
		t.Fatalf("param error must not be classified as context length exceeded: %v", err)
	}

	// Thinking-replayed request hides response message body, redacts secrets, and still exposes ErrContextLengthExceeded.
	source := resolveThinkingReplay(gw.cfg.ModelProfiles["think"], gw.cfg.Providers["mimo"]).source
	reasoning := "internal thought"
	_, err = gw.Chat(t.Context(), ChatRequest{
		ProfileName: "think",
		Messages: []Message{{
			Role:     "assistant",
			Content:  "step",
			Thinking: &Thinking{Source: source, chatThinking: chatThinking{ReasoningContent: &reasoning}},
		}},
	})
	if err == nil || !errors.Is(err, ErrContextLengthExceeded) {
		t.Fatalf("expected ErrContextLengthExceeded, got %v", err)
	}
	if strings.Contains(err.Error(), "secret-key") || strings.Contains(err.Error(), "leaked echo") {
		t.Fatalf("thinking request must not echo error message body: %v", err)
	}
	if !strings.Contains(err.Error(), "code=context_length_exceeded") {
		t.Fatalf("expected structured code in error: %v", err)
	}
}
