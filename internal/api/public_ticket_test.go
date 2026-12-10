package api

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestPublicTicket_SignatureToleratesTrailingPunctuation(t *testing.T) {
	router, _, dataDir := newTechAssistFixture(t)
	key, err := loadTicketLinkKey(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	signature := ticketLinkSignature(key, "tkt_1")
	for name, path := range map[string]string{
		"clean":            "/api/v1/public/tickets/tkt_1/" + signature,
		"plain-paren":      "/api/v1/public/tickets/tkt_1/" + signature + ")",
		"escaped-paren":    "/api/v1/public/tickets/tkt_1/" + signature + "%29",
		"fullwidth-paren":  "/api/v1/public/tickets/tkt_1/" + signature + "%EF%BC%89",
		"chinese-period":   "/api/v1/public/tickets/tkt_1/" + signature + "%E3%80%82",
		"mixed-punctation": "/api/v1/public/tickets/tkt_1/" + signature + "%E3%80%82)",
	} {
		rec := techAssistGET(t, router, "", path)
		var view publicTicket
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &view) != nil || view.Title != "tkt_1" {
			t.Fatalf("%s: status=%d body=%q", name, rec.Code, rec.Body)
		}
	}
}

func TestPublicTicket_ShortenedOrTamperedSignatureStaysRejected(t *testing.T) {
	router, _, dataDir := newTechAssistFixture(t)
	key, err := loadTicketLinkKey(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	signature := ticketLinkSignature(key, "tkt_1")
	tampered := "B" + signature[1:]
	if tampered == signature {
		tampered = "C" + signature[1:]
	}
	for name, path := range map[string]string{
		"truncated":  "/api/v1/public/tickets/tkt_1/" + signature[:len(signature)-1],
		"truncated+": "/api/v1/public/tickets/tkt_1/" + signature[:len(signature)-1] + ")",
		"tampered":   "/api/v1/public/tickets/tkt_1/" + tampered,
		"other-id":   "/api/v1/public/tickets/tkt_2/" + signature,
	} {
		rec := techAssistGET(t, router, "", path)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status=%d want 404", name, rec.Code)
		}
	}
}
