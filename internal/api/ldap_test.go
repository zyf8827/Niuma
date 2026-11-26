package api

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mendora/internal/auth"
	"mendora/internal/config"
	"mendora/internal/store"
)

func TestLDAPSettings_ControlsLoginOptionsWithoutExposingPassword(t *testing.T) {
	st := store.NewMemoryStore()
	server := NewServer(config.Default(), st, auth.NewService(st), nil, nil, nil, slog.Default())
	request := func(fn http.HandlerFunc, method, body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		fn(w, httptest.NewRequest(method, "/", strings.NewReader(body)))
		if w.Code != want {
			t.Fatalf("status = %d, want %d: %s", w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	request(server.handleLogin, http.MethodPost, `{"source":"ldap","username":"alice","password":"test"}`, http.StatusBadRequest)
	request(server.handleUpdateLDAP, http.MethodPut, `{"enabled":true}`, http.StatusBadRequest)
	configured := request(server.handleUpdateLDAP, http.MethodPut,
		`{"enabled":true,"url":"ldaps://ldap.example.test","base_dn":"ou=people,dc=example,dc=test","bind_dn":"cn=bind,dc=example,dc=test","bind_password":"not-in-response"}`, http.StatusOK)
	if strings.Contains(configured, "not-in-response") || !strings.Contains(configured, `"has_bind_password":true`) {
		t.Fatalf("unexpected settings response: %s", configured)
	}
	if options := request(server.handleLoginOptions, http.MethodGet, "", http.StatusOK); !strings.Contains(options, `"ldap_enabled":true`) {
		t.Fatalf("LDAP absent from login methods: %s", options)
	}
	request(server.handleUpdateLDAP, http.MethodPut,
		`{"enabled":true,"url":"ldaps://other.example.test","base_dn":"ou=people,dc=example,dc=test","bind_dn":"cn=bind,dc=example,dc=test"}`, http.StatusBadRequest)
	request(server.handleUpdateLDAP, http.MethodPut, `{"enabled":false}`, http.StatusOK)
	if options := request(server.handleLoginOptions, http.MethodGet, "", http.StatusOK); !strings.Contains(options, `"ldap_enabled":false`) {
		t.Fatalf("LDAP still in login methods: %s", options)
	}
}
