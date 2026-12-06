package admin

import (
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

func (h *Handler) offers(w http.ResponseWriter, r *http.Request, csrf string) {
	offers, err := h.store.ListOffers(r.Context())
	if err != nil || len(offers) > maxOfferRows {
		unavailable(w)
		return
	}
	paused, err := h.store.SalesPaused(r.Context())
	if err != nil {
		unavailable(w)
		return
	}
	offers = append([]Offer(nil), offers...)
	sort.Slice(offers, func(i, j int) bool {
		if offers[i].SortOrder == offers[j].SortOrder {
			return offers[i].ID < offers[j].ID
		}
		return offers[i].SortOrder < offers[j].SortOrder
	})
	h.render(w, http.StatusOK, pageData{Title: "Pacotes e vendas", Mode: "offers", CSRF: csrf, Offers: offers, Paused: paused, Saved: r.URL.Query().Get("saved") == "1"})
}

func (h *Handler) editOffer(w http.ResponseWriter, r *http.Request, csrf string) {
	offer := Offer{Active: true}
	if id := r.URL.Query().Get("id"); id != "" {
		found, err := h.findOffer(r, id)
		if err != nil {
			unavailable(w)
			return
		}
		if found == nil {
			http.NotFound(w, r)
			return
		}
		offer = *found
	}
	title, price := "Criar pacote", ""
	if offer.ID != "" {
		title = "Editar pacote"
		price = strings.TrimPrefix(brl(offer.PriceCents), "R$ ")
		price = strings.ReplaceAll(price, ".", ",")
	}
	h.render(w, http.StatusOK, pageData{Title: title, Mode: "edit", CSRF: csrf, Offer: offer, PriceInput: price})
}

func (h *Handler) findOffer(r *http.Request, id string) (*Offer, error) {
	offers, err := h.store.ListOffers(r.Context())
	if err != nil {
		return nil, err
	}
	if len(offers) > maxOfferRows {
		return nil, errors.New("admin: too many offers")
	}
	for _, offer := range offers {
		if offer.ID == id {
			return &offer, nil
		}
	}
	return nil, nil
}

func (h *Handler) previewOffer(w http.ResponseWriter, r *http.Request, key, csrf string) {
	v := r.PostForm.Get
	id, name := v("id"), strings.TrimSpace(v("name"))
	version, e1 := strconv.ParseInt(v("version"), 10, 64)
	price, e2 := strconv.ParseInt(v("price"), 10, 64)
	if r.URL.Path == "/offers/save" {
		price, e2 = parsePriceBRL(v("price"))
	}
	credits, e3 := strconv.ParseInt(v("credits"), 10, 64)
	order, e4 := strconv.ParseInt(v("sort"), 10, 64)
	active := v("active")
	if len(id) > 160 || strings.ContainsFunc(id, unicode.IsControl) || !utf8.ValidString(name) || name == "" || utf8.RuneCountInString(name) > 80 || strings.ContainsFunc(name, unicode.IsControl) || e1 != nil || e2 != nil || e3 != nil || e4 != nil || price < 1 || price > 100_000_000 || credits < 1 || credits > 1_000_000 || order < 0 || order > 1_000_000 || (active != "" && active != "yes") || (id == "" && version != 0) || (id != "" && version < 1) {
		h.render(w, http.StatusBadRequest, pageData{Title: "Editar pacote", Mode: "edit", CSRF: csrf, Offer: Offer{ID: id, Version: version, Name: name, Credits: credits, SortOrder: order, Active: active == "yes"}, PriceInput: v("price"), Message: "Confira o nome, o preço (ex.: 5,99), os créditos e a ordem."})
		return
	}
	var before *Offer
	if id != "" {
		var err error
		before, err = h.findOffer(r, id)
		if err != nil {
			unavailable(w)
			return
		}
		if before == nil || before.Version != version {
			conflict(w)
			return
		}
	}
	after := Offer{ID: id, Version: version, Name: name, PriceCents: price, Credits: credits, SortOrder: order, Active: active == "yes"}
	p := preview{offer: &OfferChange{Before: before, After: after}}
	if r.URL.Path == "/offers/save" {
		h.applyChange(w, r, p, h.now())
		return
	}
	h.makePreview(w, key, csrf, p)
}

func (h *Handler) previewSales(w http.ResponseWriter, r *http.Request, key, csrf string) {
	action := r.PostForm.Get("paused")
	if action != "yes" && action != "no" {
		http.Error(w, "Ação inválida.", http.StatusBadRequest)
		return
	}
	before, err := h.store.SalesPaused(r.Context())
	if err != nil {
		unavailable(w)
		return
	}
	if before == (action == "yes") {
		conflict(w)
		return
	}
	p := preview{sales: &SalesChange{BeforePaused: before, AfterPaused: action == "yes"}}
	if r.URL.Path == "/sales/save" {
		h.applyChange(w, r, p, h.now())
		return
	}
	h.makePreview(w, key, csrf, p)
}

func (h *Handler) makePreview(w http.ResponseWriter, key, csrf string, p preview) {
	id, err := token()
	if err != nil {
		unavailable(w)
		return
	}
	h.mu.Lock()
	s := h.sessions[key]
	now := h.now()
	valid := s != nil && now.Before(s.expires)
	if valid {
		p.id, p.expires = id, now.Add(5*time.Minute)
		s.pending = p
	}
	h.mu.Unlock()
	if !valid {
		http.Error(w, "Sessão expirada.", http.StatusUnauthorized)
		return
	}
	h.render(w, http.StatusOK, pageData{Title: "Confirmar alteração", Mode: "preview", CSRF: csrf, PreviewID: id, OfferChange: p.offer, SalesChange: p.sales, BrandingChange: p.branding, CreditPreview: p.credit})
}

func (h *Handler) confirm(w http.ResponseWriter, r *http.Request, key, csrf string) {
	h.mu.Lock()
	s := h.sessions[key]
	now := h.now()
	var p preview
	if s != nil && now.Before(s.expires) && now.Before(s.pending.expires) && equalSecret(s.pending.id, r.PostForm.Get("preview")) {
		p = s.pending
		if p.credit == nil {
			s.pending = preview{}
		}
	}
	h.mu.Unlock()
	h.applyChange(w, r, p, now)
}

func (h *Handler) applyChange(w http.ResponseWriter, r *http.Request, p preview, now time.Time) {
	var err error
	redirect := "/offers"
	switch {
	case p.credit != nil:
		h.confirmCredit(w, r, p)
		return
	case p.branding != nil:
		store, ok := h.store.(BrandingStore)
		if !ok {
			conflict(w)
			return
		}
		change := *p.branding
		change.Actor = h.config.Username
		err = store.ApplyBrandingChange(r.Context(), change)
		redirect = "/branding"
	case p.offer != nil:
		change := *p.offer
		change.Actor, change.At = h.config.Username, now.UTC()
		err = h.store.ApplyOfferChange(r.Context(), change)
	case p.sales != nil:
		change := *p.sales
		change.Actor, change.At = h.config.Username, now.UTC()
		err = h.store.ApplySalesChange(r.Context(), change)
	default:
		conflict(w)
		return
	}
	if errors.Is(err, ErrConflict) {
		conflict(w)
		return
	}
	if err != nil {
		unavailable(w)
		return
	}
	http.Redirect(w, r, redirect+"?saved=1", http.StatusSeeOther)
}

func parsePriceBRL(raw string) (int64, error) {
	whole, frac, hasSeparator := strings.Cut(strings.ReplaceAll(strings.TrimSpace(raw), ",", "."), ".")
	if whole == "" || hasSeparator && (len(frac) == 0 || len(frac) > 2) {
		return 0, errors.New("preço inválido")
	}
	for _, c := range whole + frac {
		if c < '0' || c > '9' {
			return 0, errors.New("preço inválido")
		}
	}
	cents, err := strconv.ParseInt(whole+frac+strings.Repeat("0", 2-len(frac)), 10, 64)
	return cents, err
}

func conflict(w http.ResponseWriter) {
	http.Error(w, "As configurações mudaram ou a edição expirou. Volte, recarregue o formulário e tente novamente.", http.StatusConflict)
}
