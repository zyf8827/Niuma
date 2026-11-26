package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mendora/internal/config"
)

func TestSystemSettings_PreserveGlobalEmbedding(t *testing.T) {
	cfg := config.Default()
	cfg.LLM.RoleDefaultProfiles[config.EmbeddingRole] = "custom-embed"
	cfg.LLM.ModelProfiles["custom-embed"] = config.ModelProfile{Model: "custom", Provider: "custom", Dims: 1024}
	cfg.LLM.Providers["custom"] = config.ProviderConfig{BaseURL: "https://example.test/v1"}
	s := &Server{cfg: cfg}

	try := func(handler http.HandlerFunc, body string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPut, "/system/config", strings.NewReader(body))
		resp := httptest.NewRecorder()
		handler(resp, req)
		if resp.Code != want {
			t.Fatalf("status %d, want %d: %s", resp.Code, want, resp.Body)
		}
	}
	try(s.handleUpdateSystemDefaults, `{"role_default_profiles":{"embedding":"embed"}}`, http.StatusConflict)
	try(s.handleUpdateSystemConfig, `{"llm":{"model_profiles":{"custom-embed":{"model":"custom","provider":"custom","dims":768}}}}`, http.StatusConflict)
	try(s.handleUpdateSystemConfig, `{"llm":{"providers":{"custom":{"base_url":"https://other.example.test"}}}}`, http.StatusConflict)
	try(s.handleUpdateSystemDefaults, `{"role_default_profiles":{"ticket":"fast"}}`, http.StatusOK)
	try(s.handleResetSystemConfig, "", http.StatusOK)
	if cfg.LLM.RoleDefaultProfiles[config.EmbeddingRole] != "custom-embed" ||
		cfg.LLM.ModelProfiles["custom-embed"].Dims != 1024 ||
		cfg.LLM.Providers["custom"].BaseURL != "https://example.test/v1" {
		t.Fatalf("global embedding changed after settings updates: %+v", cfg.LLM.ModelProfiles)
	}
}
