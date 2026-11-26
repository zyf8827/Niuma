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

func TestPublicTicketURL(t *testing.T) {
	got := PublicTicketURL(" https://mendora.example.com/ ", " tkt_1 ")
	if got != "https://mendora.example.com/tickets/tkt_1" {
		t.Fatalf("ticket url: %q", got)
	}
	if PublicTicketURL("", "tkt_1") != "" || PublicTicketURL("https://mendora.example.com", " ") != "" {
		t.Fatal("missing origin or ticket id should produce no url")
	}
}

func TestEffectivePublicBaseURL_DefaultsToLoopback(t *testing.T) {
	if got := DefaultPublicBaseURL(":18487"); got != "http://127.0.0.1:18487" {
		t.Fatalf("listen port: %q", got)
	}
	if got := DefaultPublicBaseURL("0.0.0.0:80"); got != "http://127.0.0.1" {
		t.Fatalf("port 80: %q", got)
	}
	if got := EffectivePublicBaseURL(":18487", ""); got != "http://127.0.0.1:18487" {
		t.Fatalf("empty configured: %q", got)
	}
	if got := EffectivePublicBaseURL(":18487", " https://mendora.example.com/ "); got != "https://mendora.example.com" {
		t.Fatalf("configured origin: %q", got)
	}
}
