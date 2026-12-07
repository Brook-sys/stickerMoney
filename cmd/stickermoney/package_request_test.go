package main

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/Brook-sys/stickerMoney/internal/bot"
	"github.com/Brook-sys/stickerMoney/internal/payment"
	"github.com/Brook-sys/stickerMoney/internal/store"
)

func TestWhatsAppDirectPackageSelection(t *testing.T) {
	ctx := t.Context()
	db := testDB(t)
	gw := &checkoutStub{}
	shop := &commerce{db: db, provider: payment.ProviderMercadoPago, gateway: gw}
	transport := &chatCapture{}
	engine, err := bot.New(bot.DefaultConfig(), appStore{db: db}, transport,
		bot.ConvertFunc(func(context.Context, []byte) (bot.Sticker, error) { return bot.Sticker{}, nil }), shop)
	if err != nil {
		t.Fatal(err)
	}
	for i, step := range []struct {
		text, reply   string
		checkoutCents int64
	}{
		{"quanto custa 10 créditos?", "Pacotes de créditos", 0},
		{"quero 10 créditos", "10 créditos — R$ 3,00", 300},
		{"5,99", "30 créditos — R$ 5,99", 599},
		{"quero o plano de R$ 9,99", "60 créditos — R$ 9,99", 999},
		{"30 créditos por R$ 3,00", "Não encontrei um pacote ativo", 0},
		{"99,99", "Não encontrei um pacote ativo", 0},
		{"2", "Seu saldo", 0},
	} {
		key := bot.Key{AccountID: "bot", ChatID: "chat", MessageID: strconv.Itoa(i)}
		calls := gw.calls
		if err := engine.Handle(ctx, bot.Event{Key: key, Private: true, Text: step.text}); err != nil || !strings.Contains(transport.last, step.reply) {
			t.Fatalf("%q: %q (%v)", step.text, transport.last, err)
		}
		if step.checkoutCents == 0 && gw.calls != calls || step.checkoutCents != 0 && (gw.calls != calls+1 || gw.request.AmountCents != step.checkoutCents) {
			t.Fatalf("%q: unexpected checkout count or amount (%d, %d)", step.text, gw.calls-calls, gw.request.AmountCents)
		}
	}
}

func TestDirectPackageRequiresUniqueActiveOffer(t *testing.T) {
	ctx := t.Context()
	db := testDB(t)
	gw := &checkoutStub{}
	shop := commerce{db: db, provider: payment.ProviderMercadoPago, gateway: gw}
	for _, offer := range []store.Offer{
		{ID: "another", Name: "Outro pacote", Credits: 10, PriceCents: 450, Active: true},
		{ID: "inactive", Name: "Desativado", Credits: 20, PriceCents: 200},
	} {
		if _, err := db.SaveOffer(ctx, offer, 0, "test"); err != nil {
			t.Fatal(err)
		}
	}
	for i, step := range []struct {
		request bot.PackageRequest
		reply   string
	}{
		{bot.PackageRequest{Credits: 10}, "mais de um pacote"},
		{bot.PackageRequest{PriceCents: 200}, "Não encontrei"},
		{bot.PackageRequest{Credits: 10, PriceCents: 450}, "10 créditos — R$ 4,50"},
	} {
		key := bot.Key{AccountID: "bot", ChatID: "chat", MessageID: strconv.Itoa(i)}
		text, err := shop.BuyPackage(ctx, key, step.request)
		if err != nil || !strings.Contains(text, step.reply) {
			t.Fatalf("%+v: %q (%v)", step.request, text, err)
		}
	}
	if gw.calls != 1 || gw.request.AmountCents != 450 {
		t.Fatalf("expected one checkout at current price, got %d at %d", gw.calls, gw.request.AmountCents)
	}
}
