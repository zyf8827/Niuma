package memory

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"niuma/internal/domain"
)

func TestManager_PinnedProtectionAndBudget(t *testing.T) {
	mgr := NewManager(t.TempDir())
	ctx := context.Background()

	initial := Render(domain.AgentRoleDispatcher, 4000,
		"- 涉及财务对账异常立即转人工。",
		"- 初始学习条目。",
		time.Now(),
	)
	sha1, err := mgr.SaveHuman(ctx, "ERP", domain.AgentRoleDispatcher, initial, "admin", "init memory")
	if err != nil || sha1 == "" {
		t.Fatalf("SaveHuman failed: sha=%q err=%v", sha1, err)
	}

	// Reflection modifying Pinned must fail
	badReflect := Render(domain.AgentRoleDispatcher, 4000,
		"- 被篡改的规则。",
		"- 新经验。",
		time.Now(),
	)
	if _, err := mgr.SaveReflection(ctx, "ERP", domain.AgentRoleDispatcher, initial, badReflect, 4000, []string{"ERP-1"}); !errors.Is(err, ErrPinnedModified) {
		t.Fatalf("expected ErrPinnedModified, got %v", err)
	}

	// Reflection exceeding max_chars must fail
	if _, err := mgr.SaveReflection(ctx, "ERP", domain.AgentRoleDispatcher, initial, initial, 10, []string{"ERP-1"}); !errors.Is(err, ErrExceedsMaxSize) {
		t.Fatalf("expected ErrExceedsMaxSize, got %v", err)
	}

	// Valid reflection keeping Pinned intact succeeds
	goodReflect := Render(domain.AgentRoleDispatcher, 4000,
		"- 涉及财务对账异常立即转人工。",
		"- 初始学习条目。\n- [来自 ERP-1] 页面白屏先请对方提供浏览器截图与时间点。",
		time.Now(),
	)
	sha2, err := mgr.SaveReflection(ctx, "ERP", domain.AgentRoleDispatcher, initial, goodReflect, 4000, []string{"ERP-1"})
	if err != nil || sha2 == "" || sha2 == sha1 {
		t.Fatalf("expected new commit from valid reflection, sha1=%q sha2=%q err=%v", sha1, sha2, err)
	}

	if _, err := mgr.SaveReflection(ctx, "ERP", domain.AgentRoleDispatcher, initial, goodReflect, 4000, nil); !errors.Is(err, ErrMemoryChanged) {
		t.Fatalf("expected stale reflection to fail, got %v", err)
	}

	// History & Rollback work cleanly
	hist, err := mgr.History("ERP", domain.AgentRoleDispatcher, 10)
	if err != nil || len(hist) < 2 {
		t.Fatalf("expected >=2 commits in history, got %+v err=%v", hist, err)
	}
	if _, err := mgr.Rollback(ctx, "ERP", sha2); err != nil {
		t.Fatalf("Rollback failed: %v", err)
	}
	afterRB, _ := mgr.Read("ERP", domain.AgentRoleDispatcher)
	if Parse(afterRB).Learned != "- 初始学习条目。" {
		t.Fatalf("expected rolled back Learned section, got %q", Parse(afterRB).Learned)
	}
	if err := mgr.AppendEpisode(ctx, "ERP", domain.AgentRoleDispatcher, "ERP-1", "首次反思记录"); err != nil {
		t.Fatalf("AppendEpisode failed: %v", err)
	}
}

func TestPromptBody_StripsFrontmatterMetadata(t *testing.T) {
	day1 := Render(domain.AgentRoleTicket, 4000, "- 规则 A", "- 经验 B", time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC))
	day2 := Render(domain.AgentRoleTicket, 4000, "- 规则 A", "- 经验 B", time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC))
	b1 := PromptBody(day1)
	b2 := PromptBody(day2)
	if b1 != b2 {
		t.Fatalf("PromptBody must stay byte-identical across dates:\nday1=%q\nday2=%q", b1, b2)
	}
	if strings.Contains(b1, "updated_at:") || strings.Contains(b1, "max_chars:") {
		t.Fatalf("PromptBody must not contain frontmatter metadata: %q", b1)
	}
	if !strings.Contains(b1, "- 规则 A") || !strings.Contains(b1, "- 经验 B") {
		t.Fatalf("PromptBody missing Pinned or Learned content: %q", b1)
	}
}

// saveTwoCommits writes a role memory twice and returns both commit hashes.
func saveTwoCommits(t *testing.T, mgr *Manager, projectKey string, role domain.AgentRole) (string, string) {
	t.Helper()
	ctx := context.Background()
	day := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	first := Render(role, 4000, "- 规则 A。", "- 经验 B。", day)
	sha1, err := mgr.SaveHuman(ctx, projectKey, role, first, "admin", "init memory")
	if err != nil || sha1 == "" {
		t.Fatalf("SaveHuman failed: sha=%q err=%v", sha1, err)
	}
	second := Render(role, 4000, "- 规则 A。", "- 经验 B。\n- 经验 C。", day)
	sha2, err := mgr.SaveHuman(ctx, projectKey, role, second, "admin", "add experience C")
	if err != nil || sha2 == "" || sha2 == sha1 {
		t.Fatalf("SaveHuman failed: sha1=%q sha2=%q err=%v", sha1, sha2, err)
	}
	return sha1, sha2
}

func TestManager_DiffShowsChangedLines(t *testing.T) {
	mgr := NewManager(t.TempDir())
	const (
		project = "ERP"
		role    = domain.AgentRoleDispatcher
	)
	sha1, sha2 := saveTwoCommits(t, mgr, project, role)
	ctx := context.Background()

	// The second commit added one line and removed none.
	diff, err := mgr.Diff(ctx, project, role, sha2)
	if err != nil || diff.Commit != sha2 || !strings.Contains(diff.Message, "add experience C") {
		t.Fatalf("Diff failed: %+v err=%v", diff, err)
	}
	if !strings.Contains(diff.Diff, "\n+- 经验 C。") || strings.Contains(diff.Diff, "\n-- 经验") {
		t.Fatalf("expected only the added line, got:\n%s", diff.Diff)
	}

	// The first commit added the whole file.
	diff, err = mgr.Diff(ctx, project, role, sha1)
	if err != nil || !strings.Contains(diff.Diff, "\n+- 规则 A。") || !strings.Contains(diff.Diff, "\n+- 经验 B。") {
		t.Fatalf("expected the whole file as added, got:\n%s err=%v", diff.Diff, err)
	}

	// The same commit left other roles untouched.
	diff, err = mgr.Diff(ctx, project, domain.AgentRoleTicket, sha2)
	if err != nil || diff.Diff != "" {
		t.Fatalf("expected empty diff for another role, got %+v err=%v", diff, err)
	}
}

func TestManager_DiffRejectsUnknownCommit(t *testing.T) {
	mgr := NewManager(t.TempDir())
	const (
		project = "ERP"
		role    = domain.AgentRoleDispatcher
	)
	_, sha2 := saveTwoCommits(t, mgr, project, role)
	ctx := context.Background()

	// Anything but a hex object name is refused before Git runs.
	if _, err := mgr.Diff(ctx, project, role, "HEAD~1"); !errors.Is(err, ErrInvalidCommit) {
		t.Fatalf("expected ErrInvalidCommit, got %v", err)
	}
	// A well-formed name no commit has, and a project without a repository.
	if _, err := mgr.Diff(ctx, project, role, "abcdef0"); !errors.Is(err, ErrCommitNotFound) {
		t.Fatalf("expected ErrCommitNotFound, got %v", err)
	}
	if _, err := mgr.Diff(ctx, "OTHER", role, sha2); !errors.Is(err, ErrCommitNotFound) {
		t.Fatalf("expected ErrCommitNotFound for a missing repository, got %v", err)
	}
}
