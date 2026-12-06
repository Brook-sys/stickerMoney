package admin

import (
	"context"
	"net/http"
	"strconv"
	"strings"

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
		h.render(w, http.StatusOK, pageData{Title: "Marca das figurinhas", Mode: "branding", CSRF: csrf, Branding: before, Saved: r.URL.Query().Get("saved") == "1"})
		return
	}
	v := r.PostForm.Get
	version, err := strconv.ParseInt(v("version"), 10, 64)
	if err != nil || version < 0 || !r.PostForm.Has("package") || !r.PostForm.Has("author") || !r.PostForm.Has("mark") {
		http.Error(w, "Formulário de marca inválido.", http.StatusBadRequest)
		return
	}
	after := BrandingSettings{Version: version, Branding: media.Branding{
		Package: strings.TrimSpace(v("package")), Author: strings.TrimSpace(v("author")), Mark: strings.TrimSpace(v("mark")),
	}}
	if err := after.Validate(); err != nil {
		h.render(w, http.StatusBadRequest, pageData{Title: "Marca das figurinhas", Mode: "branding", CSRF: csrf, Branding: after, Message: err.Error()})
		return
	}
	if version != before.Version {
		conflict(w)
		return
	}
	p := preview{branding: &BrandingChange{Before: before, After: after}}
	if r.URL.Path == "/branding/save" {
		if after.Branding == before.Branding {
			http.Redirect(w, r, "/branding?saved=1", http.StatusSeeOther)
			return
		}
		h.applyChange(w, r, p, h.now())
		return
	}
	if after.Branding == before.Branding {
		conflict(w)
		return
	}
	h.makePreview(w, key, csrf, p)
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
