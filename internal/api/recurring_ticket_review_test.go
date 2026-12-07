package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"niuma/internal/auth"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/knowledge/builtin"
	"niuma/internal/store"
)

func TestRecurringReview_UpdatesExistingDocumentAndSuspendsOnCorrection(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "p", Key: "REC", AgentConfig: domain.ProjectAgentConfig{Curator: domain.CuratorConfig{Enabled: true}}}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop",
			"message": map[string]any{"role": "assistant", "content": `{"aliases":["下载一直转圈"]}`},
		}}})
	}))
	defer model.Close()
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	cfg.LLM.DefaultModelProfile = "test"
	cfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: model.URL, APIKey: "test"}
	kb := builtin.NewService(cfg.Storage.DataDir)
	s := NewServer(cfg, st, auth.NewService(st), nil, kb, nil, slog.Default())
	now := time.Now().UTC()
	const path = "known-issues/export.md"
	document := "---\ntitle: 月报导出\ntype: known_issue\n---\n\n已验证的处理办法。\n"
	if _, err := kb.Write(prj.Key, path, document, "human", "seed"); err != nil {
		t.Fatal(err)
	}
	original := &domain.Ticket{ID: "original", ProjectID: prj.ID, Number: "REC-1", Title: "月报导出一直显示生成中", Status: domain.TicketStatusClosed, Resolution: "fixed", FixedVersion: "2.4", CreatedAt: now}
	child := &domain.Ticket{ID: "child", ProjectID: prj.ID, Number: "REC-2", Title: "下载一直转圈", Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, CreatedAt: now}
	seed := newTicketEvent(original.ID, "kb_curated", "agent:curator", map[string]any{"actions": []any{map[string]string{"op": "UPDATE", "path": path}}})
	if err := st.CreateTicket(ctx, original, seed); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTicket(ctx, child); err != nil {
		t.Fatal(err)
	}
	rel := domain.TicketDuplicate{TicketID: child.ID, TargetID: original.ID, TargetRevision: original.Revision,
		State: "active", Actor: "agent:ticket", UpdatedAt: now}
	if err := st.ChangeTicketDuplicate(ctx, child, rel); err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessRecurringTicketReview(ctx); err != nil {
		t.Fatal(err)
	}
	body, _, err := kb.Read(prj.Key, path)
	if err != nil || !strings.Contains(body, document[:len(document)-1]) || !strings.Contains(body, child.Title) {
		t.Fatalf("document=%q, err=%v", body, err)
	}
	if err := st.ChangeTicketDuplicate(ctx, child, domain.TicketDuplicate{TicketID: child.ID, Actor: "human:engineer", Reason: "核实并非同一问题", UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if !kb.IsSuspended(prj.Key, path) {
		t.Fatal("withdrawn source is still available for automated reuse")
	}
	if hits, err := kb.Search(prj.Key, "激活", 5, false); err != nil || slices.ContainsFunc(hits, func(hit builtin.SearchResult) bool { return hit.Path == path }) {
		t.Fatalf("suspended knowledge was returned by search: %v, %v", hits, err)
	}
}

func TestRecurringReview_CreatesSpecShapedEntryWhenNoDocumentCovers(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "p", Key: "REC", AgentConfig: domain.ProjectAgentConfig{Curator: domain.CuratorConfig{Enabled: true}}}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop",
			"message": map[string]any{"role": "assistant", "content": `{"aliases":[]}`},
		}}})
	}))
	defer model.Close()
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	cfg.LLM.DefaultModelProfile = "test"
	cfg.LLM.ModelProfiles["test"] = config.ModelProfile{Provider: "test", Model: "test"}
	cfg.LLM.Providers["test"] = config.ProviderConfig{BaseURL: model.URL, APIKey: "test"}
	kb := builtin.NewService(cfg.Storage.DataDir)
	s := NewServer(cfg, st, auth.NewService(st), nil, kb, nil, slog.Default())
	now := time.Now().UTC()
	original := &domain.Ticket{
		ID: "original", ProjectID: prj.ID, Number: "REC-7", Title: "月报导出一直显示生成中，下载一直转圈",
		Status: domain.TicketStatusClosed, Resolution: "fixed", FixedVersion: "2.4", AffectedVersion: "2.3 及之前",
		AIConclusion: &domain.Conclusion{UserAdvice: "升级到 2.4 后重新导出。"}, CreatedAt: now,
	}
	child := &domain.Ticket{ID: "child", ProjectID: prj.ID, Number: "REC-8", Title: "下载一直转圈", Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, CreatedAt: now}
	if err := st.CreateTicket(ctx, original); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTicket(ctx, child); err != nil {
		t.Fatal(err)
	}
	rel := domain.TicketDuplicate{TicketID: child.ID, TargetID: original.ID, TargetRevision: original.Revision,
		State: "active", Actor: "agent:ticket", UpdatedAt: now}
	if err := st.ChangeTicketDuplicate(ctx, child, rel); err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessRecurringTicketReview(ctx); err != nil {
		t.Fatal(err)
	}

	raw, meta, err := kb.Read(prj.Key, "known-issues/rec-7.md")
	if err != nil {
		t.Fatalf("read the entry the review creates: %v", err)
	}
	if meta.Confidence != "high" || !strings.HasPrefix(meta.ID, "kb_") || meta.Author != "curator" {
		t.Fatalf("expected a high-confidence entry with a knowledge id written by the curator, got %+v", meta)
	}
	if meta.Title != "月报导出一直显示生成中，下载一直转圈（已修复，版本 2.4）" {
		t.Fatalf("expected the symptom and fix status as title, got %q", meta.Title)
	}
	if strings.Join(meta.Symptoms, "|") != "月报导出一直显示生成中|下载一直转圈" {
		t.Fatalf("expected the symptom split into search phrases, got %v", meta.Symptoms)
	}
	if strings.Join(meta.Sources, ",") != "REC-7,REC-8" {
		t.Fatalf("expected the original and the duplicate as sources, got %v", meta.Sources)
	}
	head := []string{"title:", "symptoms:", "status:", "confidence:", "sources:", "author: curator", "updated_at:"}
	for i := 1; i < len(head); i++ {
		if strings.Index(raw, head[i-1]) > strings.Index(raw, head[i]) {
			t.Fatalf("expected %q before %q in the head, got:\n%s", head[i-1], head[i], raw)
		}
	}
	want := "**摘要**：已修复，版本 2.4。月报导出一直显示生成中，下载一直转圈\n\n## 月报导出一直显示生成中，下载一直转圈\n" +
		"- 状态：已修复，版本 2.4\n- 影响：2.3 及之前\n- 处置：升级到 2.4 后重新导出。\n"
	if !strings.HasSuffix(raw, want) {
		t.Fatalf("expected the entry-type skeleton at the end of the document, got:\n%s", raw)
	}
}

func TestNewRecurringDocument_KeepsTitleAndSummaryWithinBudget(t *testing.T) {
	symptom := strings.Repeat("月报导出一直显示生成中，", 30) + "结尾"

	doc := newRecurringDocument(&domain.Ticket{Number: "REC-9", Resolution: "reporter_confirmed"}, symptom, "重新导出即可。", []string{"REC-9"})

	meta, _ := builtin.ParseFrontmatter(doc)
	if n := utf8.RuneCountInString(meta.Title); n > 40 || !strings.HasSuffix(meta.Title, "…") {
		t.Fatalf("expected the title clipped to 40 characters, got %d: %q", n, meta.Title)
	}
	body := doc[strings.Index(doc, "\n---\n\n")+6:]
	first := strings.Split(body, "\n\n")[0]
	if n := utf8.RuneCountInString(first); n > 220 || !strings.HasPrefix(first, "**摘要**：修复状态待人工确认。月报导出") {
		t.Fatalf("expected a summary of at most 220 characters, got %d: %q", n, first)
	}
	if !strings.HasSuffix(doc, "\n## "+symptom+"\n- 状态：修复状态待人工确认\n- 处置：重新导出即可。\n") {
		t.Fatalf("expected the full symptom as the entry heading, got:\n%s", doc)
	}
}

func TestRecurringSymptoms_KeepsPunctuationFreePiecesOfFourToSixteenCharacters(t *testing.T) {
	got := recurringSymptoms("导出超时：超过 5 万行就报错，怎么办？一直转圈，a")

	if strings.Join(got, "|") != "导出超时|万行就报错|一直转圈" {
		t.Fatalf("expected the pieces of 4 to 16 characters between punctuation marks, got %v", got)
	}
}

func TestRecurringSymptoms_ClipsASentenceWithoutPunctuation(t *testing.T) {
	got := recurringSymptoms("这个月报导出的功能一直显示正在生成中的状态")

	if strings.Join(got, "|") != "这个月报导出的功能一直显示正在…" {
		t.Fatalf("expected the sentence clipped to 16 characters, got %v", got)
	}
}

func TestRecurringVersion_RejectsTextThatIsNotAVersion(t *testing.T) {
	if got := recurringVersion(" 2.4.1 "); got != "2.4.1" {
		t.Fatalf("expected the trimmed version, got %q", got)
	}
	for _, text := range []string{strings.Repeat("长", 21), "2.4 <script>", "token=abc"} {
		if got := recurringVersion(text); got != "" {
			t.Fatalf("expected %q rejected, got %q", text, got)
		}
	}
}
