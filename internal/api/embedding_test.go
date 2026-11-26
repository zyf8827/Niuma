package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mendora/internal/config"
)

func TestSystemSettings_AllowEmbeddingUpdateWithWarning(t *testing.T) {
	cfg := config.Default()
	s := &Server{cfg: cfg}

	req := httptest.NewRequest(http.MethodPut, "/system/config", strings.NewReader(`{
		"llm": {
			"default_model_profile": "strong",
			"providers": {
				"dashscope": {"name": "阿里云百炼", "base_url": "https://dashscope.aliyuncs.com/compatible-mode/v1", "api_key": "sk-secret-value"},
				"deepseek": {"name": "DeepSeek", "base_url": "https://api.deepseek.com/v1"}
			},
			"model_profiles": {
				"strong": {"kind": "llm", "provider": "deepseek", "model": "deepseek-chat", "max_context": 128000, "params": {"temperature": 0.3, "thinking": {"type": "enabled"}}},
				"embed_v1": {"kind": "embedding", "provider": "dashscope", "model": "text-embedding-v3", "dims": 1024}
			},
			"role_default_profiles": {
				"embedding": "embed_v1"
			}
		}
	}`))
	resp := httptest.NewRecorder()
	s.handleUpdateSystemConfig(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", resp.Code, resp.Body.String())
	}
	if strings.Contains(resp.Body.String(), "sk-secret-value") {
		t.Fatalf("response must never leak provider api_key")
	}
	var payload struct {
		EmbeddingChanged bool     `json:"embedding_changed"`
		Warnings         []string `json:"warnings"`
		LLM              struct {
			Providers map[string]struct {
				HasAPIKey bool `json:"has_api_key"`
			} `json:"providers"`
		} `json:"llm"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !payload.EmbeddingChanged || len(payload.Warnings) == 0 {
		t.Fatalf("expected embedding_changed=true with warning, got %+v", payload)
	}
	if !payload.LLM.Providers["dashscope"].HasAPIKey {
		t.Fatalf("expected dashscope has_api_key=true")
	}
}

func TestSystemSettings_TestModelConnectivity(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"deepseek-chat","choices":[{"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`))
	}))
	defer ts.Close()

	s := &Server{cfg: config.Default()}
	req := httptest.NewRequest(http.MethodPost, "/system/models/test", strings.NewReader(`{
		"provider_key": "mock",
		"provider": {"base_url": "`+ts.URL+`", "api_key": "test-key"},
		"profile": {"kind": "llm", "provider": "mock", "model": "deepseek-chat", "params": {"temperature": 0.2}}
	}`))
	resp := httptest.NewRecorder()
	s.handleTestModel(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", resp.Code, resp.Body.String())
	}
	var out struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil || !out.OK {
		t.Fatalf("expected ok=true, got %s", resp.Body.String())
	}
}
