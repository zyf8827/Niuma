package domain

import (
	"strings"
	"testing"
)

func TestNewIDs_KeepIndexOrder(t *testing.T) {
	ids := NewIDs("tevt", 64)
	if len(ids) != 64 {
		t.Fatalf("expected 64 ids, got %d", len(ids))
	}
	for i, id := range ids {
		if !strings.HasPrefix(id, "tevt_") {
			t.Fatalf("id %d lacks the tevt_ prefix: %q", i, id)
		}
		if i > 0 && id <= ids[i-1] {
			t.Fatalf("id %d does not sort after its predecessor: %q <= %q", i, id, ids[i-1])
		}
	}
}
