package main

import (
	"strings"
	"testing"
	"time"

	"github.com/Brook-sys/stickerMoney/internal/payment"
	"github.com/Brook-sys/stickerMoney/internal/store"
)

func TestAdDefaultCampaignHasHalfPriceWithoutInventingDeadline(t *testing.T) {
	c := commerce{provider: payment.ProviderMercadoPago, adPromo: parseAdPromotion("", "")}
	msg := c.adOfferText([]store.Offer{{Credits: 5, PriceCents: 299}, {Credits: 10, PriceCents: 699}}, time.Now())
	for _, want := range []string{"pacotes pela metade do preço", "~R$ 5,98~ por *R$ 2,99*", "~R$ 13,98~ por *R$ 6,99*"} {
		if !strings.Contains(msg, want) {
			t.Errorf("missing %q in %q", want, msg)
		}
	}
	if strings.Contains(msg, "tempo limitado") {
		t.Fatal("claimed a deadline without one configured")
	}
}
