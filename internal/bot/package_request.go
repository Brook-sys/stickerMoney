package bot

import (
	"context"
	"regexp"
	"strconv"
	"strings"
)

// PackageRequest identifies a package by an exact advertised value, not a menu index.
// At least one field is set; if both are set they must match the same offer.
type PackageRequest struct {
	Credits    int
	PriceCents int64
}

type PackageRequestShop interface {
	BuyPackage(context.Context, Key, PackageRequest) (string, error)
}

const packagePrefix = `(?:(?:eu )?(?:quero(?: comprar)?|comprar|vou querer|manda(?: pra mim)?|me manda|pode ser) )?`
const packagePrice = `(?:r\$\s*)?([0-9]{1,8})[,.]([0-9]{2})`

var (
	creditRequest    = regexp.MustCompile(`^` + packagePrefix + `(?:(?:o )?pacote (?:de|com) )?([0-9]{1,8}) credito(?:s)?(?: (?:por|de) ` + packagePrice + `)?(?: por favor)?$`)
	priceRequest     = regexp.MustCompile(`^` + packagePrefix + `(?:(?:o )?(?:pacote |plano )?de )?` + packagePrice + `(?: reais)?(?: por favor)?$`)
	wholeRealRequest = regexp.MustCompile(`^` + packagePrefix + `(?:(?:o )?(?:pacote |plano )?de )?(?:r\$\s*([0-9]{1,8})|([0-9]{1,8}) reais)(?: por favor)?$`)
)

func parsePackageRequest(text string) (PackageRequest, bool) {
	if len(text) > 256 {
		return PackageRequest{}, false
	}
	// Preserve money punctuation and do not interpret questions, ranges, or
	// requests with multiple amounts as approval to open a checkout.
	text = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(text)), "é", "e")
	text = strings.Join(strings.Fields(text), " ")
	text = strings.TrimSpace(strings.TrimSuffix(text, "!"))
	text = strings.ReplaceAll(text, ", por favor", " por favor")
	var request PackageRequest
	if m := creditRequest.FindStringSubmatch(text); m != nil {
		request.Credits, _ = strconv.Atoi(m[1])
		request.PriceCents = priceInCents(m[2], m[3])
		return request, request.Credits > 0 && (m[2] == "" || request.PriceCents > 0)
	}
	if m := priceRequest.FindStringSubmatch(text); m != nil {
		request.PriceCents = priceInCents(m[1], m[2])
		return request, request.PriceCents > 0
	}
	if m := wholeRealRequest.FindStringSubmatch(text); m != nil {
		request.PriceCents = priceInCents(m[1]+m[2], "")
		return request, request.PriceCents > 0
	}
	return PackageRequest{}, false
}

func priceInCents(reais, cents string) int64 {
	r, _ := strconv.ParseInt(reais, 10, 64)
	c, _ := strconv.ParseInt(cents, 10, 64)
	return r*100 + c
}
