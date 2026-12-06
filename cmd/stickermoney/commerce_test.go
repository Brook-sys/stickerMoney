package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Brook-sys/stickerMoney/internal/bot"
	"github.com/Brook-sys/stickerMoney/internal/payment"
	"github.com/Brook-sys/stickerMoney/internal/store"
)

func TestOfferMenuShowsVersionedChoicesAndPaymentMode(t *testing.T) {
	db := testDB(t)
	for _, tc := range []struct{ provider, mode string }{
		{payment.ProviderFake, "Modo simulação • sem cobrança"},
		{payment.ProviderMercadoPagoTest, "modo teste"},
		{payment.ProviderMercadoPago, "Pagamento pelo Mercado Pago"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			shop := commerce{db: db, provider: tc.provider}
			text, err := shop.Buy(t.Context(), bot.Key{}, "")
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{
				"*Pacotes de créditos*", tc.mode, "Responda só com o número", "*menu*",
				"*1* · 10 créditos — R$ 3,00",
				"*2* · 30 créditos — R$ 5,99",
				"*3* · 60 créditos — R$ 9,99",
			} {
				if !strings.Contains(text, want) {
					t.Errorf("menu missing %q: %q", want, text)
				}
			}
		})
	}
}

type chatCapture struct {
	testTransport
	last string
}

func (c *chatCapture) SendText(_ context.Context, _ bot.Key, text string) error {
	c.last = text
	return nil
}

func TestWhatsAppNumberIsContextual(t *testing.T) {
	db := testDB(t)
	gw := &checkoutStub{}
	shop := &commerce{db: db, provider: payment.ProviderMercadoPagoTest, gateway: gw}
	transport := &chatCapture{}
	engine, err := bot.New(bot.DefaultConfig(), appStore{db: db}, transport,
		bot.ConvertFunc(func(context.Context, []byte) (bot.Sticker, error) { return bot.Sticker{}, nil }), shop)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ text, reply string }{
		{"2", "Seu saldo"}, {"3", "Pacotes de créditos"}, {"menu", "O que você quer fazer"},
		{"2", "Seu saldo"}, {"3", "Pacotes de créditos"}, {"2", "30 créditos de teste — R$ 5,99"},
		{"2", "Seu saldo"},
	} {
		if err := engine.Handle(t.Context(), bot.Event{Key: bot.Key{AccountID: "bot", ChatID: "chat", MessageID: step.reply}, Private: true, Text: step.text}); err != nil || !strings.Contains(transport.last, step.reply) {
			t.Fatalf("%q: got %q, want %q (err=%v)", step.text, transport.last, step.reply, err)
		}
	}
	if gw.calls != 1 {
		t.Fatalf("expected exactly one checkout, got %d", gw.calls)
	}
}

func TestPurchaseRequiresCurrentVersion(t *testing.T) {
	db := testDB(t)
	shop := commerce{db: db, provider: payment.ProviderFake}
	key := bot.Key{AccountID: "bot", ChatID: "chat", MessageID: "purchase"}
	_, err := db.SaveOffer(t.Context(), store.Offer{ID: "dez", Name: "Básico", Credits: 10, PriceCents: 450, Active: true}, 1, "admin")
	if err != nil {
		t.Fatal(err)
	}
	for _, selection := range []string{"1", "dez", ":1", "dez:0", "dez:9999999999999999999999", "dez:2 extra", "dez:1"} {
		text, err := shop.Buy(t.Context(), key, selection)
		if err != nil || !strings.Contains(text, "*3*") {
			t.Errorf("selection %q should direct user to the menu: %q %v", selection, text, err)
		}
	}
	if orders, err := db.PendingOrders(t.Context(), 10); err != nil || len(orders) != 0 {
		t.Fatalf("invalid or stale selection persisted an order: %v %v", orders, err)
	}
	menu, err := shop.Buy(t.Context(), key, "")
	if err != nil || !strings.Contains(menu, "Básico · 10 créditos — R$ 4,50") || strings.Contains(menu, "comprar dez:") {
		t.Fatalf("menu did not display the current version: %q %v", menu, err)
	}
	text, err := shop.Buy(t.Context(), key, "dez:2")
	if err != nil || !strings.Contains(text, "R$ 4,50") || !strings.Contains(text, "comprar confirmar ") {
		t.Fatalf("current version failed: %q %v", text, err)
	}
}

func TestNumberSelectsOnlyThePackageShownInThatChat(t *testing.T) {
	db := testDB(t)
	gw := &checkoutStub{}
	shop := commerce{db: db, provider: payment.ProviderMercadoPagoTest, gateway: gw}
	ctx := t.Context()
	key := bot.Key{AccountID: "bot", ChatID: "one", MessageID: "menu"}
	other := bot.Key{AccountID: "bot", ChatID: "two", MessageID: "number"}
	open := func() {
		t.Helper()
		if _, err := shop.Buy(ctx, key, ""); err != nil {
			t.Fatal(err)
		}
	}
	pick := func(k bot.Key, number int, wantHandled bool, want string) {
		t.Helper()
		text, handled, err := shop.PickPackage(ctx, k, number)
		if err != nil || handled != wantHandled || !strings.Contains(text, want) {
			t.Fatalf("choice %d: text=%q handled=%v err=%v", number, text, handled, err)
		}
	}
	open()
	key.MessageID = "number"
	pick(other, 1, false, "")
	pick(key, 99, true, "Escolha um número")
	_, err := db.SaveOffer(ctx, store.Offer{ID: "dez", Name: "Básico", Credits: 10, PriceCents: 450, Active: true, Position: 99}, 1, "admin")
	if err != nil {
		t.Fatal(err)
	}
	pick(key, 1, true, "não está mais disponível")
	if gw.calls != 0 {
		t.Fatal("stale menu created a checkout")
	}
	open()
	shop.ClosePackageMenu(key)
	pick(key, 1, false, "")
	open()
	shop.menus[packageChat{key.AccountID, key.ChatID}] = packageMenu{}
	pick(key, 1, true, "lista expirou")
	open()
	pick(key, 1, true, "30 créditos de teste — R$ 5,99")
	pick(key, 1, false, "")
	if gw.calls != 1 || gw.request.AmountCents != 599 {
		t.Fatalf("calls=%d amount=%d", gw.calls, gw.request.AmountCents)
	}
}

func TestFakePromptDoesNotAskToConfirmPaidOrder(t *testing.T) {
	shop := commerce{db: testDB(t), provider: payment.ProviderFake}
	key := bot.Key{AccountID: "bot", ChatID: "chat", MessageID: "purchase"}
	prompt, err := shop.Buy(t.Context(), key, "dez:1")
	if err != nil {
		t.Fatal(err)
	}
	selection := strings.Split(prompt, "\ncomprar ")[1]
	if _, err := shop.Buy(t.Context(), key, selection); err != nil {
		t.Fatal(err)
	}
	balance, err := shop.db.Balance(t.Context(), key.AccountID, key.ChatID)
	if err != nil || balance.Paid != 10 {
		t.Fatalf("unexpected simulated balance after replay: %+v %v", balance, err)
	}
	text, err := shop.Buy(t.Context(), key, "dez:1")
	if err != nil || !strings.Contains(text, "já foi confirmada") || strings.Contains(text, "Para confirmar") {
		t.Fatalf("paid fake order prompted for confirmation again: %q %v", text, err)
	}
}

type checkoutStub struct {
	payment.Gateway
	request payment.CheckoutRequest
	calls   int
	err     error
}

func (g *checkoutStub) CreateCheckout(_ context.Context, request payment.CheckoutRequest) (payment.Checkout, error) {
	g.calls++
	g.request = request
	return payment.Checkout{URL: "https://checkout.example.invalid/pay"}, g.err
}

func TestCheckoutExplainsPendingAndFailure(t *testing.T) {
	for _, tc := range []struct {
		name, provider string
		err            error
		want           []string
	}{
		{"live", payment.ProviderMercadoPago, nil, []string{"10 créditos — R$ 3,00", "Pix se estiver disponível", "pendente", "digite *2*"}},
		{"test", payment.ProviderMercadoPagoTest, nil, []string{"10 créditos de teste — R$ 3,00", "conta de comprador de teste", "cartão de teste com titular *APRO*", "nem dinheiro real", "pendente", "digite *2*"}},
		{"failure", payment.ProviderMercadoPago, errors.New("private provider response"), []string{"Não consegui enviar o link", "não pague de novo", "digite *5*"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gw := &checkoutStub{err: tc.err}
			shop := commerce{db: testDB(t), provider: tc.provider, gateway: gw}
			key := bot.Key{AccountID: "bot", ChatID: "chat", MessageID: "purchase"}
			text, err := shop.Buy(t.Context(), key, "dez:1")
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("checkout missing %q: %q", want, text)
				}
			}
			if strings.Contains(text, "https://checkout.example.invalid/pay") != (tc.err == nil) || strings.Contains(text, "private provider response") {
				t.Errorf("unexpected checkout link or provider error: %q", text)
			}
			if gw.request.AmountCents != 300 || gw.request.Currency != "BRL" {
				t.Errorf("unexpected checkout amount: %+v", gw.request)
			}
			text, err = shop.Buy(t.Context(), key, "dez:1")
			if err != nil || gw.calls != 1 || !strings.Contains(text, "Não pague de novo") {
				t.Fatalf("replayed checkout: calls=%d text=%q err=%v", gw.calls, text, err)
			}
			balance, err := shop.db.Balance(t.Context(), key.AccountID, key.ChatID)
			if err != nil || balance.Paid != 0 {
				t.Fatalf("checkout granted credits before confirmation: %+v %v", balance, err)
			}
		})
	}
}
