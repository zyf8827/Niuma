package api

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestTicketSymptomImages_OnlySavedImageIsPublicWithTicketSignature(t *testing.T) {
	router, token, dataDir := newTechAssistFixture(t)
	source := filepath.Join(dataDir, "attachments", "tkt_1", "tech_assist")
	const png = "\x89PNG\r\n\x1a\n"
	writeAssistFile(t, source, "report.png", png)
	writeAssistFile(t, source, "private.png", png)
	writeAssistFile(t, source, "unsafe.png", "<html>")
	if err := saveTicketSymptomImage(dataDir, "tkt_1", "unsafe.png"); err == nil {
		t.Fatal("accepted HTML as an image")
	}
	if err := saveTicketSymptomImage(dataDir, "tkt_1", "report.png"); err != nil {
		t.Fatal(err)
	}
	key, err := loadTicketLinkKey(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	signature := ticketLinkSignature(key, "tkt_1")
	publicPath := "/api/v1/public/tickets/tkt_1/" + signature
	rec := techAssistGET(t, router, "", publicPath)
	var view publicTicket
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &view) != nil || len(view.SymptomImages) != 1 {
		t.Fatalf("public view status=%d body=%q", rec.Code, rec.Body)
	}
	imagePath := view.SymptomImages[0]
	rec = techAssistGET(t, router, "", imagePath)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || rec.Body.String() != png {
		t.Fatalf("signed image status=%d headers=%v", rec.Code, rec.Header())
	}
	rec = techAssistGET(t, router, "", strings.Replace(imagePath, signature, ticketLinkSignature(key, "tkt_2"), 1))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("wrong signature status=%d", rec.Code)
	}
	rec = techAssistGET(t, router, "", publicPath+"/symptom-images/private.png")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("private attachment status=%d", rec.Code)
	}
	rec = techAssistGET(t, router, token, "/api/v1/tickets/tkt_1/symptom-images/"+filepath.Base(imagePath))
	if rec.Code != http.StatusOK || rec.Body.String() != png {
		t.Fatalf("authenticated image status=%d", rec.Code)
	}
}
