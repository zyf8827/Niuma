package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"niuma/internal/auth"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/store"
)

func TestTechAssistFiles_ReadsOldAndUniqueNames(t *testing.T) {
	handler, token, dataDir := newTechAssistFixture(t)
	assist := filepath.Join(dataDir, "attachments", "tkt_1", "tech_assist")
	const oldName = "gateway.log"
	const uniqueName = "file_01ARZ3NDEKTSV4RRFFQ69G5FAV_shot.PNG"
	const dingTalkName = "dtatt_shot.JFIF"
	writeAssistFile(t, assist, oldName, "old-log")
	writeAssistFile(t, assist, uniqueName, "png-bytes")
	writeAssistFile(t, assist, dingTalkName, "jpeg-bytes")

	list := techAssistGET(t, handler, token, "/api/v1/tickets/tkt_1/tech-assist/files")
	if list.Code != http.StatusOK {
		t.Fatalf("list status %d: %s", list.Code, list.Body)
	}
	var payload struct {
		Items []techAssistFile
	}
	if err := json.Unmarshal(list.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	got := map[string]techAssistFile{}
	for _, item := range payload.Items {
		got[item.Name] = item
	}
	if got[oldName].Preview != "text" || got[oldName].Size != int64(len("old-log")) {
		t.Fatalf("old name entry = %+v", got[oldName])
	}
	if got[uniqueName].Preview != "image" || got[uniqueName].Size != int64(len("png-bytes")) {
		t.Fatalf("unique name entry = %+v", got[uniqueName])
	}
	if got[dingTalkName].Preview != "image" {
		t.Fatalf("JFIF entry = %+v", got[dingTalkName])
	}

	old := techAssistGET(t, handler, token, techAssistFilePath("tkt_1", oldName))
	if old.Code != http.StatusOK || old.Body.String() != "old-log" {
		t.Fatalf("old file status %d body %q", old.Code, old.Body)
	}
	assertFileHeaders(t, old, "inline", "text/plain; charset=utf-8", oldName)

	image := techAssistGET(t, handler, token, techAssistFilePath("tkt_1", uniqueName))
	if image.Code != http.StatusOK || image.Body.String() != "png-bytes" {
		t.Fatalf("image status %d body %q", image.Code, image.Body)
	}
	assertFileHeaders(t, image, "inline", "image/png", uniqueName)

	jfif := techAssistGET(t, handler, token, techAssistFilePath("tkt_1", dingTalkName))
	if jfif.Code != http.StatusOK || jfif.Body.String() != "jpeg-bytes" {
		t.Fatalf("JFIF status %d body %q", jfif.Code, jfif.Body)
	}
	assertFileHeaders(t, jfif, "inline", "image/jpeg", dingTalkName)

	empty := techAssistGET(t, handler, token, "/api/v1/tickets/tkt_2/tech-assist/files")
	if empty.Code != http.StatusOK || strings.TrimSpace(empty.Body.String()) != `{"items":[]}` {
		t.Fatalf("empty ticket list = %d %s", empty.Code, empty.Body)
	}
	missing := techAssistGET(t, handler, token, "/api/v1/tickets/missing/tech-assist/files")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing ticket status %d", missing.Code)
	}
}

func TestTechAssistFiles_RequiresLogin(t *testing.T) {
	handler, _, dataDir := newTechAssistFixture(t)
	writeAssistFile(t, filepath.Join(dataDir, "attachments", "tkt_1", "tech_assist"), "gateway.log", "old-log")

	for _, path := range []string{
		"/api/v1/tickets/tkt_1/tech-assist/files",
		techAssistFilePath("tkt_1", "gateway.log"),
	} {
		rec := techAssistGET(t, handler, "", path)
		if rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "old-log") {
			t.Fatalf("%s status %d body %q", path, rec.Code, rec.Body)
		}
	}
}

func TestTechAssistFiles_RejectsEscapeAndSymlink(t *testing.T) {
	handler, token, dataDir := newTechAssistFixture(t)
	assist := filepath.Join(dataDir, "attachments", "tkt_1", "tech_assist")
	writeAssistFile(t, assist, "ok.txt", "ok")
	if err := os.Mkdir(filepath.Join(assist, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assist, "sub", "inside.txt"), []byte("INSIDE"), 0o644); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(dataDir, "attachments", "tkt_1", "secret.txt")
	if err := os.WriteFile(sibling, []byte("TOP-SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sibling, filepath.Join(assist, "link.log")); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dataDir, "real-assist")
	writeAssistFile(t, real, "stolen.txt", "STOLEN")
	if err := os.MkdirAll(filepath.Join(dataDir, "attachments", "tkt_sym"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(dataDir, "attachments", "tkt_sym", "tech_assist")); err != nil {
		t.Fatal(err)
	}
	ghost := filepath.Join(dataDir, "attachments", "missing", "tech_assist")
	writeAssistFile(t, ghost, "ghost.txt", "GHOST")

	list := techAssistGET(t, handler, token, "/api/v1/tickets/tkt_1/tech-assist/files")
	if list.Code != http.StatusOK || strings.Contains(list.Body.String(), "link.log") || strings.Contains(list.Body.String(), "inside.txt") || strings.Contains(list.Body.String(), "TOP-SECRET") {
		t.Fatalf("list leaked entries: %s", list.Body)
	}
	if !strings.Contains(list.Body.String(), "ok.txt") {
		t.Fatalf("list missed regular file: %s", list.Body)
	}

	ok := techAssistGET(t, handler, token, techAssistFilePath("tkt_1", "ok.txt"))
	if ok.Code != http.StatusOK || ok.Body.String() != "ok" {
		t.Fatalf("regular file status %d body %q", ok.Code, ok.Body)
	}
	rel := techAssistGET(t, handler, token, techAssistFilePath("tkt_1", "../secret.txt"))
	abs := techAssistGET(t, handler, token, techAssistFilePath("tkt_1", sibling))
	nested := techAssistGET(t, handler, token, techAssistFilePath("tkt_1", "sub/inside.txt"))
	for _, rec := range []*httptest.ResponseRecorder{rel, abs, nested} {
		if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "TOP-SECRET") || strings.Contains(rec.Body.String(), "INSIDE") {
			t.Fatalf("escape status %d body %q", rec.Code, rec.Body)
		}
	}
	dir := techAssistGET(t, handler, token, techAssistFilePath("tkt_1", "sub"))
	link := techAssistGET(t, handler, token, techAssistFilePath("tkt_1", "link.log"))
	for _, rec := range []*httptest.ResponseRecorder{dir, link} {
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "TOP-SECRET") || strings.Contains(rec.Body.String(), "INSIDE") {
			t.Fatalf("non-regular status %d body %q", rec.Code, rec.Body)
		}
	}

	symList := techAssistGET(t, handler, token, "/api/v1/tickets/tkt_sym/tech-assist/files")
	symFile := techAssistGET(t, handler, token, techAssistFilePath("tkt_sym", "stolen.txt"))
	if strings.Contains(symList.Body.String(), "STOLEN") || strings.Contains(symList.Body.String(), "stolen.txt") || symFile.Code == http.StatusOK || strings.Contains(symFile.Body.String(), "STOLEN") {
		t.Fatalf("directory symlink list=%d %s file=%d %s", symList.Code, symList.Body, symFile.Code, symFile.Body)
	}
	ghostList := techAssistGET(t, handler, token, "/api/v1/tickets/missing/tech-assist/files")
	ghostFile := techAssistGET(t, handler, token, techAssistFilePath("missing", "ghost.txt"))
	if ghostList.Code != http.StatusNotFound || ghostFile.Code != http.StatusNotFound || strings.Contains(ghostFile.Body.String(), "GHOST") {
		t.Fatalf("ghost ticket list=%d file=%d %s", ghostList.Code, ghostFile.Code, ghostFile.Body)
	}
}

func TestTechAssistFiles_DownloadsActiveContent(t *testing.T) {
	handler, token, dataDir := newTechAssistFixture(t)
	assist := filepath.Join(dataDir, "attachments", "tkt_1", "tech_assist")
	const htmlName = "file_01ARZ3NDEKTSV4RRFFQ69G5FAV_Evil.HTML"
	const svgName = "icon.svg"
	writeAssistFile(t, assist, htmlName, "<script>alert(1)</script>")
	writeAssistFile(t, assist, svgName, `<svg><script>alert(1)</script></svg>`)

	list := techAssistGET(t, handler, token, "/api/v1/tickets/tkt_1/tech-assist/files")
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), `"preview":"download"`) {
		t.Fatalf("list = %d %s", list.Code, list.Body)
	}
	for _, name := range []string{htmlName, svgName} {
		rec := techAssistGET(t, handler, token, techAssistFilePath("tkt_1", name))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status %d: %s", name, rec.Code, rec.Body)
		}
		assertFileHeaders(t, rec, "attachment", "application/octet-stream", name)
		ctype := strings.ToLower(rec.Header().Get("Content-Type"))
		if strings.Contains(ctype, "html") || strings.Contains(ctype, "svg") {
			t.Fatalf("%s content type %q", name, ctype)
		}
		if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "sandbox") || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s headers = %v", name, rec.Header())
		}
		if strings.HasPrefix(strings.ToLower(rec.Header().Get("Content-Disposition")), "inline") {
			t.Fatalf("%s was inlined: %s", name, rec.Header().Get("Content-Disposition"))
		}
	}
}

func TestTechAssistFiles_ListsDeletedAttachmentsAsExpired(t *testing.T) {
	handler, token, dataDir := newTechAssistFixture(t)
	ticketDir := filepath.Join(dataDir, "attachments", "tkt_1")
	writeAssistFile(t, filepath.Join(ticketDir, "tech_assist"), "gateway.log", "old-log")
	// gateway.log is stored again under its recorded name, so it is live rather than expired.
	writeAssistFile(t, ticketDir, expiredAttachmentsFile,
		`{"file_01ARZ3NDEKTSV4RRFFQ69G5FAV_report.pdf":20480,"gateway.log":7,"../secret.txt":1}`)

	list := techAssistGET(t, handler, token, "/api/v1/tickets/tkt_1/tech-assist/files")
	if list.Code != http.StatusOK {
		t.Fatalf("list status %d: %s", list.Code, list.Body)
	}
	want := `{"items":[{"name":"gateway.log","size":7,"preview":"text"},` +
		`{"name":"file_01ARZ3NDEKTSV4RRFFQ69G5FAV_report.pdf","size":20480,"preview":"expired"}]}`
	if got := strings.TrimSpace(list.Body.String()); got != want {
		t.Fatalf("list = %s, want %s", got, want)
	}
}

func TestTechAssistFiles_ListsExpiredWithoutAttachmentDirectory(t *testing.T) {
	handler, token, dataDir := newTechAssistFixture(t)
	writeAssistFile(t, filepath.Join(dataDir, "attachments", "tkt_1"), expiredAttachmentsFile, `{"gateway.log":7}`)

	list := techAssistGET(t, handler, token, "/api/v1/tickets/tkt_1/tech-assist/files")
	if list.Code != http.StatusOK {
		t.Fatalf("list status %d: %s", list.Code, list.Body)
	}
	if got := strings.TrimSpace(list.Body.String()); got != `{"items":[{"name":"gateway.log","size":7,"preview":"expired"}]}` {
		t.Fatalf("list = %s", got)
	}
	// The record does not bring the file back.
	file := techAssistGET(t, handler, token, techAssistFilePath("tkt_1", "gateway.log"))
	if file.Code != http.StatusNotFound {
		t.Fatalf("expired file status %d: %s", file.Code, file.Body)
	}
}

func newTechAssistFixture(t *testing.T) (http.Handler, string, string) {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemoryStore()
	hash, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	user := &domain.User{ID: "viewer", Username: "viewer", PasswordHash: hash, Role: domain.RoleViewer, Active: true}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"tkt_1", "tkt_2", "tkt_sym"} {
		if err := st.CreateTicket(ctx, &domain.Ticket{ID: id, ProjectID: "p1", Number: id, Title: id}); err != nil {
			t.Fatal(err)
		}
	}
	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, user.Username, "test")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	handler := NewServer(cfg, st, authSvc, nil, nil, nil, slog.Default()).Router()
	return handler, token, cfg.Storage.DataDir
}

func writeAssistFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func techAssistGET(t *testing.T, handler http.Handler, token, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func techAssistFilePath(id, name string) string {
	return "/api/v1/tickets/" + id + "/tech-assist/file?name=" + url.QueryEscape(name)
}

func assertFileHeaders(t *testing.T, rec *httptest.ResponseRecorder, disposition, contentType, name string) {
	t.Helper()
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("nosniff = %q", got)
	}
	if got := rec.Header().Get("Content-Type"); got != contentType {
		t.Fatalf("Content-Type = %q, want %s", got, contentType)
	}
	got := rec.Header().Get("Content-Disposition")
	if !strings.HasPrefix(got, disposition) || !strings.Contains(got, name) {
		t.Fatalf("Content-Disposition = %q, want %s filename %s", got, disposition, name)
	}
}
