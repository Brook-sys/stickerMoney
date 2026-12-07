package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Brook-sys/stickerMoney/internal/store"
)

func TestPanelMetricsUseOnlySelectedPaymentDatabase(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	for _, mode := range []string{"fake", "mercadopago"} {
		db, err := store.Open(ctx, filepath.Join(dir, databaseName(mode)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if mode == "fake" {
			offer, err := db.SaveOffer(ctx, store.Offer{ID: "first", Name: "Primeiro", Active: true, Credits: 10, PriceCents: 1350}, 0, "admin")
			if err != nil {
				t.Fatal(err)
			}
			o, err := db.CreateOrder(ctx, store.NewOrder{ID: "private-order", Bot: "private-bot", Chat: "private-chat", OfferID: offer.ID, OfferVersion: offer.Version, Provider: mode})
			if err != nil {
				t.Fatal(err)
			}
			if err := db.BindPayment(ctx, o.ID, "private-reference"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ConfirmPayment(ctx, store.Payment{OrderID: o.ID, Provider: mode, ProviderRef: "private-reference", AmountCents: offer.PriceCents, Currency: "BRL"}); err != nil {
				t.Fatal(err)
			}
			// The metrics window excludes its end and DB timestamps have millisecond precision.
			now := time.Now()
			time.Sleep(now.Truncate(time.Millisecond).Add(time.Millisecond).Sub(now))
		}
		h, err := makePanel(settings{adminPrivate: true, provider: mode}, panelStore{db: db, connected: func() bool { return false }})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://localhost/metrics?period=7", nil))
		body := w.Body.String()
		if w.Code != http.StatusOK {
			t.Fatalf("%s: GET /metrics returned %d", mode, w.Code)
		}
		if mode == "fake" && (!strings.Contains(body, "R$ 13,50") || !strings.Contains(body, "Maior contagem diária: 1")) {
			t.Fatal("isolated fake database activity missing from metrics")
		}
		if mode == "mercadopago" && (strings.Contains(body, "R$ 13,50") || !strings.Contains(body, "Nenhuma compra confirmada ou entrega registrada")) {
			t.Fatal("empty payment database must not show fake activity")
		}
		for _, identifier := range []string{"private-order", "private-bot", "private-chat", "private-reference"} {
			if strings.Contains(body, identifier) {
				t.Fatalf("%s rendered a private identifier", mode)
			}
		}
	}
}
