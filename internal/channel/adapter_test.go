package channel

import (
	"errors"
	"testing"

	"mendora/internal/domain"
)

func TestOutboundGuard(t *testing.T) {
	g := NewOutboundGuard()

	// Escalated / human ticket blocks AI reply
	tkHuman := &domain.Ticket{Status: domain.TicketStatusEscalated, HandlingMode: domain.HandlingModeHuman}
	if err := g.Check(tkHuman, "正在处理中", false); !errors.Is(err, ErrHumanModeSilenced) {
		t.Fatalf("expected ErrHumanModeSilenced, got %v", err)
	}

	// Technical leakage blocked
	tkAI := &domain.Ticket{Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI}
	if err := g.Check(tkAI, "报错位置在 internal/order/service.go:128，请检查", false); !errors.Is(err, ErrTechnicalLeakage) {
		t.Fatalf("expected ErrTechnicalLeakage for code path, got %v", err)
	}
	if err := g.Check(tkAI, "请执行 SELECT * FROM orders 查看", false); !errors.Is(err, ErrTechnicalLeakage) {
		t.Fatalf("expected ErrTechnicalLeakage for SQL, got %v", err)
	}

	// Plain user-facing advice passes
	if err := g.Check(tkAI, "请退出当前页面后重新进入，并确认收货地址是否填写完整。", false); err != nil {
		t.Fatalf("expected non-technical advice to pass, got %v", err)
	}
}
