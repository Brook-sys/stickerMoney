package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Brook-sys/stickerMoney/internal/bot"
	"github.com/Brook-sys/stickerMoney/internal/payment"
	"github.com/Brook-sys/stickerMoney/internal/store"
)

func TestPublicOrdersCheckoutAndSignedApproval(t *testing.T) {
	const (
		account   = "bot"
		collector = "42"
		secret    = "public-orders-fixture-secret"
		token     = "APP_USR-fixture"
	)
	ctx := t.Context()
	db := testDB(t)
	buyers := []struct {
		chat, choice, offer, amount, id string
		cents                           int64
		credits                         int
		ref, link                       string
		approved                        bool
		lookups                         int
	}{
		{chat: "private-a", choice: "1", offer: "dez", amount: "3.00", id: "ORD01FIXTURE", cents: 300, credits: 10},
		{chat: "private-b", choice: "2", offer: "trinta", amount: "5.99", id: "ORD02FIXTURE", cents: 599, credits: 30},
	}
	for i := range buyers {
		b := &buyers[i]
		b.link = fmt.Sprintf("https://www.mercadopago.com.br/checkout/v1/redirect?order_id=%s&pref_id=fixture-%d", b.id, i)
	}

	created := 0
	mp := payment.MercadoPagoConfig{AccessToken: token, WebhookSecret: secret, HTTPClient: &http.Client{
		Transport: paymentRoundTrip(func(r *http.Request) (*http.Response, error) {
			if r.URL.Scheme != "https" || r.URL.Host != "api.mercadopago.com" || r.Header.Get("Authorization") != "Bearer "+token {
				t.Fatalf("unexpected provider endpoint or credentials: %s %s", r.Method, r.URL)
			}
			index, code := -1, http.StatusOK
			switch r.Method {
			case http.MethodPost:
				if r.URL.Path != "/v1/orders" || created >= len(buyers) || r.Header.Get("X-Idempotency-Key") == "" {
					t.Fatalf("unexpected checkout request: %s %s (already created %d)", r.Method, r.URL, created)
				}
				b := &buyers[created]
				var payload struct {
					Reference string `json:"external_reference"`
					Amount    string `json:"total_amount"`
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || !strings.HasPrefix(payload.Reference, "smord_") || payload.Amount != b.amount {
					t.Fatalf("checkout payload for %s: %+v, err=%v", b.chat, payload, err)
				}
				b.ref = payload.Reference
				index, code = created, http.StatusCreated
				created++
			case http.MethodGet:
				for i := range buyers {
					if r.URL.Path == "/v1/orders/"+buyers[i].id && buyers[i].ref != "" {
						index = i
						buyers[i].lookups++
						break
					}
				}
			}
			if index < 0 {
				t.Fatalf("unexpected provider request: %s %s", r.Method, r.URL)
			}
			b := &buyers[index]
			status, detail, paid, transactions := "created", "created", "0.00", "[]"
			if b.approved {
				status, detail, paid = "processed", "accredited", b.amount
				transactions = fmt.Sprintf(`[{"id":%q,"status":"processed","status_detail":"accredited","amount":%q,"paid_amount":%q}]`, fmt.Sprintf("PAY%d", index), paid, paid)
			}
			body := fmt.Sprintf(`{"id":%q,"live_mode":true,"type":"online","processing_mode":"manual","country_code":"BRA","currency":"BRL","user_id":%q,"external_reference":%q,"checkout_url":%q,"status":%q,"status_detail":%q,"total_amount":%q,"total_paid_amount":%q,"transactions":{"payments":%s}}`,
				b.id, collector, b.ref, b.link, status, detail, b.amount, paid, transactions)
			return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
		}),
	}}
	gateway, err := payment.NewMercadoPagoOrders(mp, collector)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := payment.NewMercadoPago(mp)
	if err != nil {
		t.Fatal(err)
	}
	shop := &commerce{db: db, provider: payment.ProviderMercadoPago, collector: collector, gateway: gateway, legacy: legacy, slots: make(chan struct{}, 4)}
	transport := &chatCapture{}
	var receipts []bot.Key
	shop.confirmPurchase = purchaseConfirmation(account, func(ctx context.Context, key bot.Key, text string) error {
		i := len(receipts)
		if i >= len(buyers) || key.ChatID != buyers[i].chat || key.AccountID != account || key.MessageID != "" ||
			!strings.Contains(text, fmt.Sprintf("Compra de *%d créditos* realizada com sucesso", buyers[i].credits)) {
			t.Fatalf("unexpected confirmation %v: %q", key, text)
		}
		balance, err := db.Balance(ctx, account, key.ChatID)
		if err != nil || balance.Paid != buyers[i].credits {
			t.Fatalf("confirmation before credit commit: %+v, %v", balance, err)
		}
		receipts = append(receipts, key)
		if i == 1 {
			return fmt.Errorf("fixture: uncertain send")
		}
		return nil
	})
	engine, err := bot.New(bot.DefaultConfig(), appStore{db: db}, transport,
		bot.ConvertFunc(func(context.Context, []byte) (bot.Sticker, error) { return bot.Sticker{}, nil }), shop)
	if err != nil {
		t.Fatal(err)
	}
	send := func(chat, messageID, text string, want ...string) {
		t.Helper()
		transport.last = ""
		key := bot.Key{AccountID: account, ChatID: chat, MessageID: messageID}
		if err := engine.Handle(ctx, bot.Event{Key: key, Private: true, Text: text}); err != nil {
			t.Fatal(err)
		}
		for _, part := range want {
			if !strings.Contains(transport.last, part) {
				t.Fatalf("chat %s sent %q: reply %q missing %q", chat, text, transport.last, part)
			}
		}
	}
	// Interleave the menus and reuse message IDs to exercise per-chat scoping.
	for _, b := range buyers {
		send(b.chat, "menu", "3", "*Pacotes de créditos*", "Pagamento pelo Mercado Pago")
	}
	for _, b := range buyers {
		send(b.chat, "choice", b.choice, b.link, "pendente")
	}
	if created != len(buyers) || buyers[0].ref == buyers[1].ref {
		t.Fatalf("created %d checkouts with references %q and %q", created, buyers[0].ref, buyers[1].ref)
	}

	assertLedger := func(stage string, index int, state store.OrderState, paid int) {
		t.Helper()
		b := buyers[index]
		order, err := db.GetOrder(ctx, strings.TrimPrefix(b.ref, "smord_"))
		if err != nil || order.State != state || order.Provider != payment.ProviderMercadoPago || order.Bot != account || order.Chat != b.chat ||
			order.OfferID != b.offer || order.Credits != b.credits || order.PriceCents != b.cents || order.Currency != "BRL" ||
			(state == store.OrderPaid && order.ProviderRef != b.id) {
			t.Fatalf("%s: %s order = %+v, err=%v; want state %s", stage, b.chat, order, err, state)
		}
		balance, err := db.Balance(ctx, account, b.chat)
		if err != nil || balance.Paid != paid {
			t.Fatalf("%s: %s balance = %+v, err=%v; want %d paid credits", stage, b.chat, balance, err, paid)
		}
	}
	post := func(index int, requestID string, signed bool, wantCode, wantLookups, wantReceipts int) {
		t.Helper()
		b := &buyers[index]
		const ts = "1700000000"
		r := httptest.NewRequest(http.MethodPost, "/webhook/pix?type=order&data.id="+b.id, nil)
		r.Header.Set("X-Request-Id", requestID)
		if signed {
			mac := hmac.New(sha256.New, []byte(secret))
			fmt.Fprintf(mac, "id:%s;request-id:%s;ts:%s;", strings.ToLower(b.id), requestID, ts)
			r.Header.Set("X-Signature", fmt.Sprintf("ts=%s,v1=%x", ts, mac.Sum(nil)))
		}
		w := httptest.NewRecorder()
		shop.webhook(w, r)
		if w.Code != wantCode || b.lookups != wantLookups || len(receipts) != wantReceipts {
			t.Fatalf("%s for %s: HTTP %d (want %d), %d lookups (want %d), %d confirmations (want %d)", requestID, b.chat, w.Code, wantCode, b.lookups, wantLookups, len(receipts), wantReceipts)
		}
	}
	for i := range buyers {
		assertLedger("after checkout", i, store.OrderPending, 0)
		post(i, "pending", true, http.StatusOK, 1, 0)
		assertLedger("after pending notification", i, store.OrderPending, 0)
	}
	for i, b := range buyers {
		buyers[i].approved = true
		post(i, "unsigned-approval", false, http.StatusUnauthorized, 1, i)
		assertLedger("after unsigned approval", i, store.OrderPending, 0)
		post(i, "approval", true, http.StatusOK, 2, i+1)
		assertLedger("after approval", i, store.OrderPaid, b.credits)
		post(i, "approval", true, http.StatusOK, 3, i+1)
		assertLedger("after replay", i, store.OrderPaid, b.credits)
		if i == 0 {
			assertLedger("after the other chat's approval and replay", 1, store.OrderPending, 0)
		}
	}
	assertLedger("after both approvals", 0, store.OrderPaid, buyers[0].credits)
}
