package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Brook-sys/stickerMoney/internal/store"
)

func TestPrivatePanelOptionalSupportAndCatalog(t *testing.T) {
	db := testDB(t)
	if err := db.EnsureSupportSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.TrackInbound(t.Context(), store.InboundObservation{Bot: "bot", Chat: "chat", MessageID: "hello", DisplayName: "Teste de Catálogo"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveSupport(t.Context(), "bot", "chat", "report", "Relato de teste"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		enabled, path, contains string
		status                  int
	}{
		{"0", "/support", "", http.StatusNotFound},
		{"1", "/support", "Relato de teste", http.StatusOK},
		{"0", "/users", "Teste de Catálogo", http.StatusOK},
		{"0", "/users/photo?id=1", "", http.StatusNotFound},
	} {
		t.Setenv("STICKER_SUPPORT_INBOX", tc.enabled)
		h, err := makePanel(settings{adminPrivate: true}, panelStore{db: db})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://localhost"+tc.path, nil))
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.contains) {
			t.Fatalf("%s: %d want %d or missing marker", tc.path, w.Code, tc.status)
		}
	}
}
