package api

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"niuma/internal/auth"
	"niuma/internal/config"
	"niuma/internal/store"
)

// newLDAPTestServer returns a server whose UI-edited settings land in an isolated data dir.
func newLDAPTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	st := store.NewMemoryStore()
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	return NewServer(cfg, st, auth.NewService(st), nil, nil, nil, slog.Default()), cfg.Storage.DataDir
}

func TestLDAPSettings_ControlsLoginOptionsWithoutExposingPassword(t *testing.T) {
	server, _ := newLDAPTestServer(t)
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

func TestLDAPSettings_PersistAndOverrideStartupConfig(t *testing.T) {
	server, dataDir := newLDAPTestServer(t)
	w := httptest.NewRecorder()
	server.handleUpdateLDAP(w, httptest.NewRequest(http.MethodPut, "/", strings.NewReader(
		`{"enabled":true,"url":"ldaps://ldap.example.test","base_dn":"ou=people,dc=example,dc=test","bind_dn":"cn=bind,dc=example,dc=test","bind_password":"persisted-secret","user_attribute":"sAMAccountName"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}

	// A restart loads the startup file and environment first; the persisted file wins.
	restarted := config.Default()
	restarted.LDAP = config.LDAPConfig{
		Enabled: true, URL: "ldaps://startup.example.test", BaseDN: "ou=startup", BindDN: "cn=startup", BindPassword: "startup-secret",
	}
	if err := config.ApplyRuntimeConfig(dataDir, restarted); err != nil {
		t.Fatalf("ApplyRuntimeConfig failed: %v", err)
	}
	want := config.LDAPConfig{
		Enabled: true, URL: "ldaps://ldap.example.test", BaseDN: "ou=people,dc=example,dc=test",
		BindDN: "cn=bind,dc=example,dc=test", BindPassword: "persisted-secret", UserAttribute: "sAMAccountName",
	}
	if restarted.LDAP != want {
		t.Fatalf("LDAP after restart = %+v, want %+v", restarted.LDAP, want)
	}
	info, err := os.Stat(filepath.Join(dataDir, "system_config.yaml"))
	if err != nil {
		t.Fatalf("stat persisted config: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("system_config.yaml mode = %v, want 0600", info.Mode().Perm())
	}

	st := store.NewMemoryStore()
	restartedServer := NewServer(restarted, st, auth.NewService(st), nil, nil, nil, slog.Default())
	options := httptest.NewRecorder()
	restartedServer.handleLoginOptions(options, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(options.Body.String(), `"ldap_enabled":true`) {
		t.Fatalf("LDAP absent from login methods after restart: %s", options.Body.String())
	}
}

func TestLDAPSettings_KeptByLaterSystemConfigSaves(t *testing.T) {
	server, dataDir := newLDAPTestServer(t)
	w := httptest.NewRecorder()
	server.handleUpdateLDAP(w, httptest.NewRequest(http.MethodPut, "/", strings.NewReader(
		`{"enabled":true,"url":"ldaps://ldap.example.test","base_dn":"ou=people,dc=example,dc=test","bind_dn":"cn=bind,dc=example,dc=test","bind_password":"persisted-secret"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}

	// Saving an unrelated section rewrites the whole file; the LDAP section must survive.
	w = httptest.NewRecorder()
	server.handleUpdateSystemConfig(w, httptest.NewRequest(http.MethodPut, "/",
		strings.NewReader(`{"retention":{"agent_events_days":7,"audit_logs_days":30}}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}

	restarted := config.Default()
	if err := config.ApplyRuntimeConfig(dataDir, restarted); err != nil {
		t.Fatalf("ApplyRuntimeConfig failed: %v", err)
	}
	if restarted.Retention.AgentEventsDays != 7 || restarted.LDAP.URL != "ldaps://ldap.example.test" ||
		restarted.LDAP.BindPassword != "persisted-secret" || restarted.LDAP.UserAttribute != "uid" {
		t.Fatalf("LDAP settings lost after a later save: retention=%+v ldap=%+v", restarted.Retention, restarted.LDAP)
	}
}

func TestLDAPSettings_FileWithoutSectionKeepsStartupConfig(t *testing.T) {
	dataDir := t.TempDir()
	// A file written before LDAP was persisted has no ldap key.
	if err := os.WriteFile(filepath.Join(dataDir, "system_config.yaml"), []byte("retention:\n  agent_events_days: 7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	startup := config.LDAPConfig{
		Enabled: true, URL: "ldaps://startup.example.test", BaseDN: "ou=startup", BindDN: "cn=startup", BindPassword: "startup-secret",
	}
	cfg := config.Default()
	cfg.LDAP = startup
	if err := config.ApplyRuntimeConfig(dataDir, cfg); err != nil {
		t.Fatalf("ApplyRuntimeConfig failed: %v", err)
	}
	if cfg.LDAP != startup || cfg.Retention.AgentEventsDays != 7 {
		t.Fatalf("LDAP = %+v, want the startup settings %+v", cfg.LDAP, startup)
	}
}

func TestLDAPSettings_InvalidPersistedSectionIsRejected(t *testing.T) {
	dataDir := t.TempDir()
	// Enabled without an address: a value the API would have refused.
	if err := os.WriteFile(filepath.Join(dataDir, "system_config.yaml"),
		[]byte("retention:\n  agent_events_days: 7\nldap:\n  enabled: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	startup := config.LDAPConfig{UserAttribute: "uid"}
	cfg := config.Default()
	cfg.LDAP = startup
	if err := config.ApplyRuntimeConfig(dataDir, cfg); err == nil {
		t.Fatal("ApplyRuntimeConfig accepted an invalid persisted LDAP section")
	}
	// The other sections stay applied and LDAP falls back to the startup settings.
	if cfg.LDAP != startup || cfg.Retention.AgentEventsDays != 7 {
		t.Fatalf("LDAP = %+v, retention = %+v; want startup LDAP and the persisted retention", cfg.LDAP, cfg.Retention)
	}
}

func TestLDAPSettings_TestRequiresPasswordForChangedAddress(t *testing.T) {
	server, _ := newLDAPTestServer(t)
	server.cfg.LDAP = config.LDAPConfig{
		URL: "ldaps://old.example.test", BindDN: "cn=bind", BindPassword: "saved-secret",
	}
	w := httptest.NewRecorder()
	server.handleTestLDAP(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
		`{"url":"ldaps://new.example.test","base_dn":"ou=people","bind_dn":"cn=bind"}`)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "绑定密码") {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	if server.cfg.LDAP.URL != "ldaps://old.example.test" {
		t.Fatal("test modified saved settings")
	}
}
