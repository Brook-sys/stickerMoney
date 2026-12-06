package main

import (
	"strings"
	"testing"
	"time"

	"github.com/Brook-sys/stickerMoney/internal/payment"
	"github.com/Brook-sys/stickerMoney/internal/store"
)

func TestAdOfferText(t *testing.T) {
	p := parseAdPromotion("2027-01-31T23:59:00-03:00", "5:500:299,10:900:599")
	offers := []store.Offer{{Credits: 5, PriceCents: 299}, {Credits: 10, PriceCents: 699}}
	c := commerce{provider: payment.ProviderMercadoPago, adPromo: p}
	active := p.until.Add(-time.Minute)
	msg := c.adOfferText(offers, active)
	for _, want := range []string{"Promoção por tempo limitado", "31/01/2027 às 23:59 (UTC-03:00)", "5 créditos — ~R$ 5,00~ por *R$ 2,99*", "10 créditos — *R$ 6,99*"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("missing %q: %s", want, msg)
		}
	}
	for _, msg := range []string{c.adOfferText(offers, p.until), c.adOfferText(offers[1:], active), c.adOfferText([]store.Offer{offers[0], offers[0]}, active)} {
		if strings.Contains(msg, "Promoção") || strings.Contains(msg, "~") {
			t.Fatalf("unverified promotion: %s", msg)
		}
	}
	c.provider = payment.ProviderFake
	if msg := c.adOfferText(offers, active); !strings.Contains(msg, "sem cobrança") || strings.Contains(msg, "Promoção") {
		t.Fatal(msg)
	}
	if p := parseAdPromotion("2027-01-31T23:59:00-03:00", "5:299:500"); !p.disabled {
		t.Fatal("accepted inverted prices")
	}
}
