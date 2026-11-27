package memory

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"mendora/internal/domain"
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
