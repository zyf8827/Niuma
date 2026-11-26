package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mendora/internal/config"
)

func TestSystemSettings_PublicBaseURL(t *testing.T) {
	cfg := config.Default()
	cfg.Server.SessionSecret = "super-secret"
	cfg.Server.PublicBaseURL = "https://old.example.com"
	s := &Server{cfg: cfg}

	put := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/system/config", strings.NewReader(body))
		resp := httptest.NewRecorder()
		s.handleUpdateSystemConfig(resp, req)
		return resp
	}

	resp := put(`{"server":{"public_base_url":"https://mendora.example.com/"}}`)
	if resp.Code != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", resp.Code, resp.Body.String())
	}
	if strings.Contains(resp.Body.String(), "super-secret") {
		t.Fatalf("response leaked session secret")
	}
	if cfg.Server.PublicBaseURL != "https://mendora.example.com" {
		t.Fatalf("stored %q", cfg.Server.PublicBaseURL)
	}
	if !strings.Contains(resp.Body.String(), `"public_base_url":"https://mendora.example.com"`) {
		t.Fatalf("response missing public base: %s", resp.Body.String())
	}

	resp = put(`{"server":{"public_base_url":"https://mendora.example.com/api"}}`)
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400: %s", resp.Code, resp.Body.String())
	}
	if cfg.Server.PublicBaseURL != "https://mendora.example.com" {
		t.Fatalf("rejected update changed stored value to %q", cfg.Server.PublicBaseURL)
	}

	reset := httptest.NewRecorder()
	s.handleResetSystemConfig(reset, httptest.NewRequest(http.MethodPost, "/system/config/reset", nil))
	if reset.Code != http.StatusOK {
		t.Fatalf("reset status %d: %s", reset.Code, reset.Body.String())
	}
	if cfg.Server.PublicBaseURL != "https://mendora.example.com" {
		t.Fatalf("reset cleared public base: %q", cfg.Server.PublicBaseURL)
	}
}
