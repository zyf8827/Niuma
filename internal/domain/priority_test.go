package domain

import "testing"

func TestNormalizePriority(t *testing.T) {
	cases := map[string]string{
		"":         PriorityP3,
		"medium":   PriorityP3,
		"HIGH":     PriorityP2,
		"紧急":       PriorityP1,
		"p4":       PriorityP4,
		"whatever": PriorityP3,
	}
	for in, want := range cases {
		if got := NormalizePriority(in); got != want {
			t.Fatalf("NormalizePriority(%q) = %s, want %s", in, got, want)
		}
	}
}
