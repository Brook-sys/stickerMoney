package main

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Brook-sys/stickerMoney/internal/payment"
	"github.com/Brook-sys/stickerMoney/internal/store"
)

type adPromotion struct {
	disabled bool // Explicit but invalid settings must not fall back to a claim.
	until    time.Time
	prices   map[int]adPrice // By credit count; reject ambiguous duplicate offers.
}

type adPrice struct{ before, current int64 }

// Format: RFC3339 deadline and comma separated credits:previous:current in centavos.
// Malformed settings disable promotional claims, not the store.
func parseAdPromotion(deadline, prices string) adPromotion {
	if strings.TrimSpace(deadline) == "" && strings.TrimSpace(prices) == "" {
		return adPromotion{}
	}
	until, err := time.Parse(time.RFC3339, strings.TrimSpace(deadline))
	if err != nil || len(prices) > 1024 {
		return adPromotion{disabled: true}
	}
	p := adPromotion{until: until, prices: make(map[int]adPrice)}
	for _, entry := range strings.Split(prices, ",") {
		fields := strings.Split(strings.TrimSpace(entry), ":")
		if len(fields) != 3 {
			return adPromotion{disabled: true}
		}
		credits, e1 := strconv.Atoi(fields[0])
		before, e2 := strconv.ParseInt(fields[1], 10, 64)
		current, e3 := strconv.ParseInt(fields[2], 10, 64)
		if e1 != nil || e2 != nil || e3 != nil || credits <= 0 || current <= 0 || before <= current {
			return adPromotion{disabled: true}
		}
		if _, exists := p.prices[credits]; exists {
			return adPromotion{disabled: true}
		}
		p.prices[credits] = adPrice{before, current}
	}
	return p
}

// AdOffers previews the current offers without opening a numbered menu or
// beginning an order. Selecting pacotes later uses the normal purchase flow.
func (c *commerce) AdOffers(ctx context.Context) (string, error) {
	if c.provider == "off" {
		return "", nil
	}
	paused, err := c.db.SalesPaused(ctx)
	if err != nil || paused {
		return "", err
	}
	offers, err := c.db.ListOffers(ctx, true)
	if err != nil || len(offers) == 0 {
		return "", err
	}
	return c.adOfferText(offers[:min(len(offers), maxPackageChoices)], time.Now()), nil
}

func (c *commerce) adOfferText(offers []store.Offer, now time.Time) string {
	counts := make(map[int]int)
	for _, offer := range offers {
		counts[offer.Credits]++
	}
	limited := !c.adPromo.until.IsZero()
	promotional := c.provider == payment.ProviderMercadoPago && !c.adPromo.disabled && (!limited || now.Before(c.adPromo.until))
	hasDiscount := false
	lines := make([]string, 1, len(offers)+1)
	for _, offer := range offers {
		unit := "créditos"
		if offer.Credits == 1 {
			unit = "crédito"
		}
		price := "*" + brl(offer.PriceCents) + "*"
		if promotional {
			var before int64
			if !limited && offer.PriceCents > 0 && offer.PriceCents <= math.MaxInt64/2 {
				// Campaign rule confirmed by the operator: current prices are half the previous prices.
				before = 2 * offer.PriceCents
			} else if p, ok := c.adPromo.prices[offer.Credits]; limited && ok && counts[offer.Credits] == 1 && p.current == offer.PriceCents {
				before = p.before
			}
			if before > offer.PriceCents {
				price = fmt.Sprintf("~%s~ por %s", brl(before), price)
				hasDiscount = true
			}
		}
		lines = append(lines, fmt.Sprintf("• %d %s — %s", offer.Credits, unit, price))
	}
	switch {
	case hasDiscount && limited:
		lines[0] = "✨ *Promoção por tempo limitado* — até " + c.adPromo.until.Format("02/01/2006 às 15:04 (UTC-07:00)")
	case hasDiscount:
		lines[0] = "✨ *Promoção: pacotes pela metade do preço*"
	case c.provider == payment.ProviderFake:
		lines[0] = "✨ *Pacotes de simulação* — sem cobrança"
	case c.provider == payment.ProviderMercadoPagoTest:
		lines[0] = "✨ *Pacotes de teste* — não use dinheiro real"
	default:
		lines[0] = "✨ *Pacotes para continuar criando*"
	}
	return strings.Join(lines, "\n")
}
