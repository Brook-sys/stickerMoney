package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Brook-sys/stickerMoney/internal/bot"
	"github.com/Brook-sys/stickerMoney/internal/payment"
	"github.com/Brook-sys/stickerMoney/internal/store"
)

func testDB(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := (appStore{db: db}).start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return db
}

type testTransport struct{ downloads atomic.Int64 }

func (f *testTransport) Download(context.Context, bot.Key, bot.Video, int64) ([]byte, error) {
	f.downloads.Add(1)
	return []byte("input"), nil
}
func (*testTransport) SendText(context.Context, bot.Key, string) error { return nil }
func (*testTransport) SendSticker(context.Context, bot.Key, bot.Sticker) (bot.SendResult, error) {
	return bot.SendResult{Delivery: bot.Sent, Ref: "sent"}, nil
}

func TestBatchThirtyWithSQLite(t *testing.T) {
	repo := appStore{db: testDB(t)}
	transport := new(testTransport)
	cfg := bot.DefaultConfig()
	cfg.PollInterval = 2 * time.Millisecond
	cfg.Workers = 3
	cfg.Observe = repo.observe
	e, err := bot.New(cfg, repo, transport, bot.ConvertFunc(func(context.Context, []byte) (bot.Sticker, error) {
		return bot.Sticker{WebP: []byte("image"), Opus: []byte("sound"), Seconds: 1}, nil
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	batch := make([]bot.Event, 30)
	for i := range batch {
		batch[i] = bot.Event{Key: bot.Key{AccountID: "bot", ChatID: "test", MessageID: string(rune('A' + i))}, Private: true, Video: &bot.Video{Ref: "opaque", MIME: "video/mp4", SizeBytes: 5}}
	}
	if err := e.HandleBatch(t.Context(), batch); err != nil {
		t.Fatal(err)
	}
	if err := e.HandleBatch(t.Context(), batch); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = e.Run(ctx) }()
	defer func() { cancel(); <-done }()
	deadline, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-deadline.Done():
			t.Fatal("jobs did not settle")
		case <-tick.C:
		}
		s, err := repo.db.Stats(deadline, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if s.FreeDeliveries == 2 {
			if s.Rejected != 28 || s.OpenReservations != 0 || transport.downloads.Load() != 2 {
				t.Fatalf("stats=%+v downloads=%d", s, transport.downloads.Load())
			}
			return
		}
	}
}

func TestSimulatedPurchaseIsScopedAndIdempotent(t *testing.T) {
	db := testDB(t)
	shop, _ := newCommerce(settings{provider: payment.ProviderFake}, db)
	key := bot.Key{AccountID: "bot", ChatID: "one", MessageID: "request"}
	text, err := shop.Buy(t.Context(), key, "dez:1")
	if err != nil {
		t.Fatal(err)
	}
	_, id, ok := strings.Cut(text, "\ncomprar confirmar ")
	if !ok || !strings.Contains(text, "sem cobrança") || !strings.Contains(text, "R$ 3,00") || !strings.Contains(text, "comprar confirmar ") {
		t.Fatal(text)
	}
	other := key
	other.ChatID = "two"
	if s, err := shop.Buy(t.Context(), other, "confirmar "+id); err != nil || !strings.Contains(s, "Não encontrei essa simulação neste chat") {
		t.Fatalf("%q %v", s, err)
	}
	for range 2 {
		if s, err := shop.Buy(t.Context(), key, "confirmar "+id); err != nil || !strings.Contains(s, "Não houve cobrança") || !strings.Contains(s, "Digite *2*") {
			t.Fatalf("%q %v", s, err)
		}
	}
	b, err := db.Balance(t.Context(), key.AccountID, key.ChatID)
	if err != nil || b.Paid != 10 || b.Free != 2 {
		t.Fatalf("%+v %v", b, err)
	}
	if databaseName(payment.ProviderFake) == databaseName(payment.ProviderMercadoPago) {
		t.Fatal("simulation shares live ledger")
	}
}

type fakeWebhook struct {
	payment.Gateway
	snap   payment.Payment
	denied bool
}

func (f *fakeWebhook) NotificationID(*http.Request) (string, error) {
	if f.denied {
		return "", payment.ErrInvalidSignature
	}
	return f.snap.ID, nil
}
func (f *fakeWebhook) FetchPayment(context.Context, string) (payment.Payment, error) {
	return f.snap, nil
}
func TestReversalBeforeApprovalDoesNotGrant(t *testing.T) {
	db := testDB(t)
	o, err := db.CreateOrder(t.Context(), store.NewOrder{ID: "reversed", Bot: "bot", Chat: "chat", OfferID: "dez", OfferVersion: 1, Provider: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	p := store.Payment{OrderID: o.ID, Provider: o.Provider, ProviderRef: "payment", Currency: o.Currency, AmountCents: o.PriceCents}
	for _, reversed := range []bool{true, false, true} {
		if _, err := db.ApplyVerified(t.Context(), p, reversed); err != nil {
			t.Fatal(err)
		}
	}
	b, err := db.Balance(t.Context(), o.Bot, o.Chat)
	if err != nil || b.Paid != 0 {
		t.Fatalf("%+v %v", b, err)
	}
}

func TestSandboxWebhookPendingDoesNotCredit(t *testing.T) {
	db := testDB(t)
	_, err := db.CreateOrder(t.Context(), store.NewOrder{ID: "sandbox-order", Bot: "one", Chat: "two", OfferID: "dez", OfferVersion: 1, Provider: payment.ProviderMercadoPagoTest})
	if err != nil {
		t.Fatal(err)
	}
	gw := &fakeWebhook{snap: payment.Payment{ID: "123", ExternalReference: "sandbox-order", Status: payment.StatusPending, CollectorID: "42", AmountCents: 300, Currency: "BRL"}}
	c := commerce{db: db, provider: payment.ProviderMercadoPagoTest, collector: "42", gateway: gw, slots: make(chan struct{}, 1)}
	for _, step := range []struct {
		status  string
		credits int
	}{
		{payment.StatusPending, 0}, {payment.StatusApproved, 10}, {payment.StatusApproved, 10},
	} {
		gw.snap.Status = step.status
		w := httptest.NewRecorder()
		c.webhook(w, httptest.NewRequest(http.MethodPost, "/webhook/pix", nil))
		b, err := db.Balance(t.Context(), "one", "two")
		if w.Code != http.StatusOK || err != nil || b.Paid != step.credits {
			t.Fatalf("status=%s code=%d credits=%d err=%v", step.status, w.Code, b.Paid, err)
		}
	}
}

type paymentRoundTrip func(*http.Request) (*http.Response, error)

func (f paymentRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSignedSandboxApprovalReachesLedgerExactlyOnce(t *testing.T) {
	const secret = "webhook-test-fixture"
	db := testDB(t)
	_, err := db.CreateOrder(t.Context(), store.NewOrder{ID: "sandbox-order", Bot: "one", Chat: "two", OfferID: "dez", OfferVersion: 1, Provider: payment.ProviderMercadoPagoTest})
	if err != nil {
		t.Fatal(err)
	}
	status, live, lookups := "pending", false, 0
	gateway, err := payment.NewMercadoPago(payment.MercadoPagoConfig{AccessToken: "fixture", WebhookSecret: secret, Sandbox: true, HTTPClient: &http.Client{
		Transport: paymentRoundTrip(func(r *http.Request) (*http.Response, error) {
			lookups++
			if r.Method != http.MethodGet || r.URL.Path != "/v1/payments/123" {
				t.Fatalf("unexpected provider lookup: %s %s", r.Method, r.URL.Path)
			}
			body := fmt.Sprintf(`{"id":123,"live_mode":%t,"external_reference":"sandbox-order","collector_id":42,"currency_id":"BRL","transaction_amount":3,"status":%q}`, live, status)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	c := commerce{db: db, provider: payment.ProviderMercadoPagoTest, gateway: gateway, collector: "42", slots: make(chan struct{}, 1)}
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprint(mac, "id:123;request-id:fixture;ts:1700000000;")
	signature := fmt.Sprintf("ts=1700000000,v1=%x", mac.Sum(nil))
	for _, s := range []struct {
		status              string
		signed, live        bool
		code, paid, lookups int
	}{
		{"approved", false, false, 401, 0, 0},
		{"approved", true, true, 503, 0, 1},
		{"pending", true, false, 200, 0, 2},
		{"approved", true, false, 200, 10, 3},
		{"approved", true, false, 200, 10, 4},
	} {
		status, live = s.status, s.live
		r := httptest.NewRequest(http.MethodPost, "/webhook/pix?data.id=123&type=payment", strings.NewReader(`{"status":"approved"}`))
		r.Header.Set("X-Request-Id", "fixture")
		if s.signed {
			r.Header.Set("X-Signature", signature)
		}
		w := httptest.NewRecorder()
		c.webhook(w, r)
		balance, err := db.Balance(t.Context(), "one", "two")
		if w.Code != s.code || err != nil || balance.Paid != s.paid || lookups != s.lookups {
			t.Fatalf("step %+v: HTTP %d, paid %d, lookups %d, err %v", s, w.Code, balance.Paid, lookups, err)
		}
	}
}

func TestOrdersSignedWebhookCreditsOnce(t *testing.T) {
	const id, secret = "ORDTSTEXAMPLE123", "orders-fixture-secret"
	db := testDB(t)
	if _, err := db.CreateOrder(t.Context(), store.NewOrder{ID: "orders-checkout", Bot: "one", Chat: "two", OfferID: "dez", OfferVersion: 1, Provider: payment.ProviderMercadoPagoTest}); err != nil {
		t.Fatal(err)
	}
	status, detail, paid, txns := "created", "created", "0.00", "[]"
	gateway, err := payment.NewMercadoPagoOrders(payment.MercadoPagoConfig{AccessToken: "APP_USR-fixture", WebhookSecret: secret, Sandbox: true, HTTPClient: &http.Client{
		Transport: paymentRoundTrip(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodGet || r.URL.Path != "/v1/orders/"+id {
				t.Fatalf("unexpected lookup: %s %s", r.Method, r.URL.Path)
			}
			body := fmt.Sprintf(`{"id":%q,"type":"online","processing_mode":"manual","country_code":"BRA","currency":"BRL","user_id":"42","external_reference":"smord_orders-checkout","status":%q,"status_detail":%q,"total_amount":"3.00","total_paid_amount":%q,"transactions":{"payments":%s}}`, id, status, detail, paid, txns)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		}),
	}}, "42")
	if err != nil {
		t.Fatal(err)
	}
	c := commerce{db: db, provider: payment.ProviderMercadoPagoTest, gateway: gateway, legacy: &fakeWebhook{denied: true}, collector: "42", slots: make(chan struct{}, 1)}
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "id:%s;request-id:orders-fixture;ts:1700000000;", strings.ToLower(id))
	for i, want := range []int{0, 0, 10, 10} {
		if i == 2 {
			status, detail, paid = "processed", "accredited", "3.00"
			txns = `[{"id":"PAYTEST123","status":"processed","status_detail":"accredited","amount":"3.00","paid_amount":"3.00"}]`
		}
		r := httptest.NewRequest(http.MethodPost, "/webhook/pix?type=order&data.id="+id, nil)
		r.Header.Set("X-Request-Id", "orders-fixture")
		code := http.StatusUnauthorized
		if i > 0 {
			r.Header.Set("X-Signature", fmt.Sprintf("ts=1700000000,v1=%x", mac.Sum(nil)))
			code = http.StatusOK
		}
		w := httptest.NewRecorder()
		c.webhook(w, r)
		balance, err := db.Balance(t.Context(), "one", "two")
		if w.Code != code || err != nil || balance.Paid != want {
			t.Fatalf("step %d: status=%d paid=%d err=%v", i, w.Code, balance.Paid, err)
		}
	}
}

func TestOrdersWebhookKeepsLegacyPaymentsRoutable(t *testing.T) {
	db := testDB(t)
	const provider = payment.ProviderMercadoPagoTest
	for _, id := range []string{"old-checkout", "orders-checkout"} {
		if _, err := db.CreateOrder(t.Context(), store.NewOrder{ID: id, Bot: "one", Chat: "two", OfferID: "dez", OfferVersion: 1, Provider: provider}); err != nil {
			t.Fatal(err)
		}
	}
	gateway := func(paymentID, orderID string) *fakeWebhook {
		return &fakeWebhook{snap: payment.Payment{ID: paymentID, ExternalReference: orderID, Status: payment.StatusApproved, CollectorID: "42", AmountCents: 300, Currency: "BRL"}}
	}
	c := commerce{db: db, provider: provider, gateway: gateway("ORDTSTABC", "orders-checkout"), legacy: gateway("123", "old-checkout"), collector: "42", slots: make(chan struct{}, 1)}
	for _, step := range []struct {
		query string
		paid  int
	}{{"data.id=123&type=payment", 10}, {"data.id=ORDTSTABC&type=order", 20}, {"data.id=ORDTSTABC&type=order", 20}} {
		w := httptest.NewRecorder()
		c.webhook(w, httptest.NewRequest(http.MethodPost, "/webhook/pix?"+step.query, nil))
		balance, err := db.Balance(t.Context(), "one", "two")
		if w.Code != http.StatusOK || err != nil || balance.Paid != step.paid {
			t.Fatalf("%s: status=%d paid=%d err=%v", step.query, w.Code, balance.Paid, err)
		}
	}
}

func TestWebhookChecksAuthoritativeData(t *testing.T) {
	db := testDB(t)
	_, err := db.CreateOrder(t.Context(), store.NewOrder{ID: "test-order", Bot: "one", Chat: "two", OfferID: "dez", OfferVersion: 1, Provider: payment.ProviderMercadoPago})
	if err != nil {
		t.Fatal(err)
	}
	gw := &fakeWebhook{snap: payment.Payment{ID: "123", ExternalReference: "test-order", Status: payment.StatusApproved, CollectorID: "99", AmountCents: 300, Currency: "BRL"}, denied: true}
	c := commerce{db: db, provider: payment.ProviderMercadoPago, collector: "42", gateway: gw, slots: make(chan struct{}, 1)}
	post := func() int {
		w := httptest.NewRecorder()
		c.webhook(w, httptest.NewRequest(http.MethodPost, "/webhook/pix", strings.NewReader(`{"status":"approved"}`)))
		return w.Code
	}
	if code := post(); code != 401 {
		t.Fatalf("unsigned=%d", code)
	}
	gw.denied = false
	if err := c.apply(t.Context(), gw.snap); !errors.Is(err, store.ErrPaymentMismatch) {
		t.Fatalf("wrong merchant: %v", err)
	}
	gw.snap.CollectorID = "42"
	gw.snap.AmountCents = 299
	if err := c.apply(t.Context(), gw.snap); !errors.Is(err, store.ErrPaymentMismatch) {
		t.Fatalf("wrong amount: %v", err)
	}
	gw.snap.AmountCents = 300
	for range 2 {
		if code := post(); code != 200 {
			t.Fatalf("approval=%d", code)
		}
	}
	gw.snap.Status = payment.StatusRefunded
	if code := post(); code != 200 {
		t.Fatal(code)
	}
	gw.snap.Status = payment.StatusApproved
	if code := post(); code != 200 {
		t.Fatal(code)
	}
	o, err := db.GetOrder(t.Context(), "test-order")
	if err != nil || o.State != store.OrderRefunded {
		t.Fatalf("%+v %v", o, err)
	}
	b, err := db.Balance(t.Context(), "one", "two")
	if err != nil || b.Paid != 10 {
		t.Fatalf("%+v %v", b, err)
	}
}
