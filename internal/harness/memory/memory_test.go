package memory

import (
	"context"
	"errors"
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
	if _, err := mgr.SaveReflection(ctx, "ERP", domain.AgentRoleDispatcher, badReflect, 4000, []string{"ERP-1"}); !errors.Is(err, ErrPinnedModified) {
		t.Fatalf("expected ErrPinnedModified, got %v", err)
	}

	// Reflection exceeding max_chars must fail
	if _, err := mgr.SaveReflection(ctx, "ERP", domain.AgentRoleDispatcher, initial, 10, []string{"ERP-1"}); !errors.Is(err, ErrExceedsMaxSize) {
		t.Fatalf("expected ErrExceedsMaxSize, got %v", err)
	}

	// Valid reflection keeping Pinned intact succeeds
	goodReflect := Render(domain.AgentRoleDispatcher, 4000,
		"- 涉及财务对账异常立即转人工。",
		"- 初始学习条目。\n- [来自 ERP-1] 页面白屏先请对方提供浏览器截图与时间点。",
		time.Now(),
	)
	sha2, err := mgr.SaveReflection(ctx, "ERP", domain.AgentRoleDispatcher, goodReflect, 4000, []string{"ERP-1"})
	if err != nil || sha2 == "" || sha2 == sha1 {
		t.Fatalf("expected new commit from valid reflection, sha1=%q sha2=%q err=%v", sha1, sha2, err)
	}
}
