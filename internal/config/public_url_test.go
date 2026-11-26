package config

import "testing"

func TestNormalizePublicBaseURL(t *testing.T) {
	got, err := NormalizePublicBaseURL("  https://mendora.example.com:8443/  ")
	if err != nil || got != "https://mendora.example.com:8443" {
		t.Fatalf("normalize origin: got %q err %v", got, err)
	}
	got, err = NormalizePublicBaseURL("")
	if err != nil || got != "" {
		t.Fatalf("empty should stay empty: got %q err %v", got, err)
	}
	for _, raw := range []string{
		"mendora.example.com",
		"https://user:pass@mendora.example.com",
		"https://mendora.example.com/api",
		"https://mendora.example.com?x=1",
		"ftp://mendora.example.com",
	} {
		if _, err := NormalizePublicBaseURL(raw); err == nil {
			t.Fatalf("expected reject for %q", raw)
		}
	}
}
