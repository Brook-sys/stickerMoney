package admin

import (
	"context"
	"net/http"
	"strconv"

	"github.com/Brook-sys/stickerMoney/internal/media"
)

type BrandingSettings struct {
	Version int64
	media.Branding
}

type BrandingChange struct {
	Before, After BrandingSettings
	Actor         string
}

// BrandingStore is the optional Store extension for bot sticker branding.
// Writes must use Before.Version for compare-and-swap and record the actor.
type BrandingStore interface {
	StickerBranding(context.Context) (BrandingSettings, error)
	ApplyBrandingChange(context.Context, BrandingChange) error
}

func (h *Handler) branding(w http.ResponseWriter, r *http.Request, key, csrf string) {
	store, ok := h.store.(BrandingStore)
	if !ok {
		http.NotFound(w, r)
		return
	}
	before, err := store.StickerBranding(r.Context())
	if err != nil {
		unavailable(w)
		return
	}
	if r.Method == http.MethodGet {
		h.render(w, http.StatusOK, pageData{Title: "Marca das figurinhas", Mode: "branding", CSRF: csrf, Branding: before})
		return
	}
	v := r.PostForm.Get
	version, err := strconv.ParseInt(v("version"), 10, 64)
	if err != nil || version < 0 || !r.PostForm.Has("package") || !r.PostForm.Has("author") || !r.PostForm.Has("mark") {
		http.Error(w, "Formulário de marca inválido.", http.StatusBadRequest)
		return
	}
	after := BrandingSettings{Version: version, Branding: media.Branding{Package: v("package"), Author: v("author"), Mark: v("mark")}}
	if err := after.Validate(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if version != before.Version || after.Branding == before.Branding {
		conflict(w)
		return
	}
	h.makePreview(w, key, csrf, preview{branding: &BrandingChange{Before: before, After: after}})
}

func paymentModeLabel(mode string) string {
	switch mode {
	case "off":
		return "Desativados (off)"
	case "fake":
		return "Simulação local (fake) — sem cobrança real"
	case "mercadopago_test":
		return "Mercado Pago — ambiente de teste (mercadopago_test)"
	case "mercadopago":
		return "Mercado Pago — PRODUÇÃO, cobranças reais (mercadopago)"
	default:
		return "Não informado"
	}
}
