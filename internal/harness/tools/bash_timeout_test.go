package tools

import (
	"testing"
	"time"
)

func TestBashTimeout_UsesConfiguredDefaultAndCap(t *testing.T) {
	bridge := &FSBridge{BashDefaultTimeout: 30 * time.Second, BashMaxTimeout: 90 * time.Second}
	if got := bashTimeout(bridge, 0); got != 30*time.Second {
		t.Fatalf("default = %s", got)
	}
	if got := bashTimeout(bridge, 200); got != 90*time.Second {
		t.Fatalf("cap = %s", got)
	}
	if got := bashTimeout(nil, 0); got != 120*time.Second {
		t.Fatalf("fallback = %s", got)
	}
}
