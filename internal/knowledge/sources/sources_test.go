package sources

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateReadOnlySQL(t *testing.T) {
	// Valid SELECT gets auto LIMIT
	q, err := ValidateReadOnlySQL("SELECT id, status FROM orders WHERE id = 1", []string{"orders"}, 50)
	if err != nil || !strings.Contains(q, "LIMIT 50") {
		t.Fatalf("expected auto LIMIT 50, got q=%q err=%v", q, err)
	}

	// DML blocked
	if _, err := ValidateReadOnlySQL("DELETE FROM orders WHERE id = 1", nil, 50); !errors.Is(err, ErrUnsafeSQL) {
		t.Fatalf("expected ErrUnsafeSQL for DELETE, got %v", err)
	}

	// Multi-statement injection blocked
	if _, err := ValidateReadOnlySQL("SELECT 1; DROP TABLE orders", nil, 50); !errors.Is(err, ErrUnsafeSQL) {
		t.Fatalf("expected ErrUnsafeSQL for multi-statement, got %v", err)
	}

	// Disallowed table blocked
	if _, err := ValidateReadOnlySQL("SELECT * FROM users", []string{"orders"}, 50); !errors.Is(err, ErrTableForbidden) {
		t.Fatalf("expected ErrTableForbidden, got %v", err)
	}
}

func TestMCPSource_ListAndCall(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if req.Method == "tools/list" {
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"search_logs","description":"Search logs"},{"name":"delete_all","description":"danger"}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"matched 3 lines"}]}}`))
	}))
	defer ts.Close()

	src := NewMCPSource(MCPSourceConfig{
		ID:         "mcp_1",
		Name:       "ops",
		Endpoint:   ts.URL,
		AllowTools: []string{"search_logs"},
	})
	tools, err := src.ListTools(context.Background())
	if err != nil || len(tools) != 1 || tools[0].Name != "search_logs" {
		t.Fatalf("expected allowlisted tool search_logs, got %+v err=%v", tools, err)
	}
	out, err := src.CallTool(context.Background(), "search_logs", json.RawMessage(`{"q":"timeout"}`))
	if err != nil || !strings.Contains(out, "matched 3 lines") {
		t.Fatalf("unexpected CallTool output: %q err=%v", out, err)
	}
}

func TestDingTalkDocSource_DisablesDwsAuditLogByDefault(t *testing.T) {
	tmp := t.TempDir()
	script := filepath.Join(tmp, "dws")
	if err := os.WriteFile(script, []byte(`#!/bin/sh
printf '%s' "$DWS_AUDIT"
`), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DWS_AUDIT", "")
	source := NewDingTalkDocSource(DingTalkDocConfig{ID: "doc", ConfigDir: filepath.Join(tmp, "dws-cfg")})
	source.binary = script
	out, err := source.run(context.Background(), "version")
	if err != nil || strings.TrimSpace(string(out)) != "off" {
		t.Fatalf("expected the dws audit log off by default, got %q err=%v", out, err)
	}
}
