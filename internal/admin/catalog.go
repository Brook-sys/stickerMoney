package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Brook-sys/stickerMoney/internal/store"
)

// CatalogStore is optional and must use the same private application tenant as
// the rest of the panel. Credit changes are exposed only by explicit opt-in.
type CatalogStore interface {
	ListCatalogUsers(context.Context, store.CatalogQuery) (store.CatalogPage, error)
	GetCatalogUser(context.Context, int64) (store.CatalogDetail, error)
	ApplyCreditAdjustment(context.Context, store.CreditAdjustment) (store.CreditAudit, error)
}

// CatalogPhotoStore is optional. Implementations must recheck current profile
// visibility and linked account on every request, and return bounded image data.
// They must never expose the upstream URL or fetch a synchronized contact list.
type CatalogPhotoStore interface {
	CatalogPhoto(context.Context, int64) ([]byte, string, error)
}

type catalogView struct {
	Users                                  []catalogRow
	Search, Filter, Sort, Direction, Since string
	Prev, Next, Number                     int
	Detail                                 *store.CatalogDetail
	Stats                                  []dataRow
	Orders                                 []catalogOrderRow
	Adjustments                            []catalogAuditRow
	EnableWrites, EnablePhoto              bool
}

type catalogRow struct {
	store.CatalogUser
	Initials, When string
}

type catalogOrderRow struct {
	store.CatalogOrder
	Created, Approved, Refunded, Status, Mode string
}

type catalogAuditRow struct {
	store.CreditAudit
	When string
}

type creditPreview struct {
	Change store.CreditAdjustment
	Label  string
	After  int64
}

const catalogPageSize = 25

func (h *Handler) catalog(w http.ResponseWriter, r *http.Request, key, csrf string) {
	db, ok := h.store.(CatalogStore)
	if !ok {
		http.NotFound(w, r)
		return
	}
	switch r.URL.Path {
	case "/users", "/users/search":
		h.listCatalog(w, r, csrf, db)
	case "/users/detail":
		h.catalogDetail(w, r, csrf, db)
	case "/users/photo":
		h.catalogPhoto(w, r)
	case "/users/credits/preview":
		h.previewCredit(w, r, key, csrf, db)
	}
}

func (h *Handler) listCatalog(w http.ResponseWriter, r *http.Request, csrf string, db CatalogStore) {
	// Search may contain a phone number. Keep it out of request URLs,
	// access logs and browser history by using a protected form POST.
	v := r.URL.Query()
	if r.Method == http.MethodPost {
		v = r.PostForm
	}
	n := 1
	if raw := v.Get("page"); raw != "" {
		var err error
		n, err = strconv.Atoi(raw)
		if err != nil || n < 1 || n > 40_001 {
			http.Error(w, "Página inválida.", http.StatusBadRequest)
			return
		}
	}
	direction := v.Get("direction")
	if direction != "" && direction != "asc" && direction != "desc" {
		http.Error(w, "Ordenação inválida.", http.StatusBadRequest)
		return
	}
	q := store.CatalogQuery{Filter: v.Get("filter"), Sort: v.Get("sort"), Ascending: direction == "asc", Limit: catalogPageSize, Offset: (n - 1) * catalogPageSize}
	if r.Method == http.MethodPost {
		q.Search = strings.TrimSpace(v.Get("search"))
	}
	p, err := db.ListCatalogUsers(r.Context(), q)
	if catalogError(w, r, err) {
		return
	}
	view := catalogView{Search: q.Search, Filter: q.Filter, Sort: q.Sort, Direction: direction, Number: n, Since: h.catalogTime(p.MessagesSince)}
	if n > 1 {
		view.Prev = n - 1
	}
	if p.HasNext && n < 40_001 {
		view.Next = n + 1
	}
	for _, u := range p.Users {
		view.Users = append(view.Users, catalogRow{CatalogUser: u, Initials: catalogInitials(u), When: h.catalogTime(u.LastActivity)})
	}
	h.render(w, http.StatusOK, pageData{Title: "Usuários", Mode: "users", CSRF: csrf, Catalog: view})
}

func (h *Handler) catalogDetail(w http.ResponseWriter, r *http.Request, csrf string, db CatalogStore) {
	id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	d, err := db.GetCatalogUser(r.Context(), id)
	if catalogError(w, r, err) {
		return
	}
	_, hasPhoto := h.store.(CatalogPhotoStore)
	v := catalogView{Detail: &d, Since: h.catalogTime(d.MessagesSince), EnableWrites: h.config.EnableCreditWrites, EnablePhoto: hasPhoto}
	v.Users = []catalogRow{{CatalogUser: d.CatalogUser, Initials: catalogInitials(d.CatalogUser)}}
	n := func(label string, value int64) dataRow { return dataRow{label, strconv.FormatInt(value, 10)} }
	v.Stats = []dataRow{
		{"Identificador interno", strconv.FormatInt(d.ID, 10)}, {"Conta do bot", d.Bot}, {"Chat", d.Chat},
		{"Número", orNoCatalogData(d.Phone)}, {"Username", orNoCatalogData(d.Username)}, {"Última atividade", h.catalogTime(d.LastActivity)},
		n("Saldo disponível", d.Available), n("Disponíveis: grátis", d.Balance.Free), n("Disponíveis: comprados", d.Balance.Purchased), n("Disponíveis: manuais", d.Balance.Manual),
		n("Reservados: grátis", d.Reserved.Free), n("Reservados: comprados", d.Reserved.Purchased), n("Reservados: manuais", d.Reserved.Manual),
		n("Mensagens recebidas", d.Messages), n("Figurinhas entregues", d.Delivered), n("Falhas", d.Failed), n("Entregas incertas", d.Uncertain),
		{"Compras reais aprovadas", brl(d.GrossCents)}, {"Estornos de compras aprovadas", brl(d.RefundedCents)}, {"Gasto real líquido", brl(d.NetCents)},
	}
	for _, o := range d.Orders {
		state := map[store.OrderState]string{store.OrderPaid: "Aprovado", store.OrderPending: "Pendente", store.OrderExpired: "Expirado", store.OrderRefunded: "Estorno registrado"}[o.State]
		v.Orders = append(v.Orders, catalogOrderRow{CatalogOrder: o, Created: h.catalogTime(o.CreatedAt), Approved: h.catalogTime(o.PaidAt), Refunded: h.catalogTime(o.RefundedAt), Status: state, Mode: paymentModeLabel(o.Provider)})
	}
	for _, a := range d.Adjustments {
		v.Adjustments = append(v.Adjustments, catalogAuditRow{CreditAudit: a, When: h.catalogTime(a.At)})
	}
	h.render(w, http.StatusOK, pageData{Title: d.UserLabel(), Mode: "user-detail", CSRF: csrf, Catalog: v, Saved: r.URL.Query().Get("saved") == "1"})
}

func (h *Handler) catalogPhoto(w http.ResponseWriter, r *http.Request) {
	photos, ok := h.store.(CatalogPhotoStore)
	id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if !ok || err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	data, media, err := photos.CatalogPhoto(r.Context(), id)
	if err != nil || len(data) == 0 || len(data) > 512<<10 ||
		(media != "image/jpeg" && media != "image/png" && media != "image/webp") || http.DetectContentType(data) != media {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", media)
	_, _ = w.Write(data)
}

func (h *Handler) previewCredit(w http.ResponseWriter, r *http.Request, key, csrf string, db CatalogStore) {
	if !h.config.EnableCreditWrites {
		http.Error(w, "Ajustes manuais desativados.", http.StatusForbidden)
		return
	}
	id, idErr := strconv.ParseInt(r.PostForm.Get("id"), 10, 64)
	delta, deltaErr := strconv.ParseInt(r.PostForm.Get("count"), 10, 64)
	action, reason := r.PostForm.Get("action"), strings.TrimSpace(r.PostForm.Get("reason"))
	if idErr != nil || id < 1 || deltaErr != nil || delta < 1 || delta > store.MaxCreditAdjustment || action != "add" && action != "remove" {
		http.Error(w, "Confira a ação e a quantidade do ajuste.", http.StatusBadRequest)
		return
	}
	if action == "remove" {
		delta = -delta
	}
	d, err := db.GetCatalogUser(r.Context(), id)
	if catalogError(w, r, err) {
		return
	}
	if !store.CanAdjustCatalogCredits(d.Balance, delta, reason) {
		http.Error(w, "Informe um motivo válido e confira o saldo manual disponível. Créditos comprados, grátis ou reservados não podem ser removidos.", http.StatusBadRequest)
		return
	}
	c := store.CreditAdjustment{UserID: id, Delta: delta, Reason: reason, ExpectedBalance: d.Available, CreditRevision: d.CreditRevision}
	h.makePreview(w, key, csrf, preview{credit: &creditPreview{Change: c, Label: d.UserLabel(), After: d.Available + delta}})
}

func (h *Handler) confirmCredit(w http.ResponseWriter, r *http.Request, p preview) {
	db, ok := h.store.(CatalogStore)
	if !ok || !h.config.EnableCreditWrites {
		http.Error(w, "Ajustes manuais desativados.", http.StatusForbidden)
		return
	}
	c := p.credit.Change
	c.Operation = p.id
	_, err := db.ApplyCreditAdjustment(r.Context(), c)
	if errors.Is(err, store.ErrConflict) || errors.Is(err, ErrConflict) {
		http.Error(w, "O saldo mudou. Volte à ficha e gere uma nova prévia antes de confirmar.", http.StatusConflict)
		return
	}
	if catalogError(w, r, err) {
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/users/detail?id=%d&saved=1", c.UserID), http.StatusSeeOther)
}

func catalogError(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, store.ErrInvalid):
		http.Error(w, "Dados do catálogo inválidos.", http.StatusBadRequest)
	default:
		unavailable(w)
	}
	return true
}

func catalogInitials(u store.CatalogUser) string {
	name := u.DisplayName
	if name == "" {
		name = u.Username
	}
	var initials []rune
	for _, part := range strings.Fields(name) {
		for _, ch := range part {
			if unicode.IsLetter(ch) || unicode.IsDigit(ch) {
				initials = append(initials, unicode.ToUpper(ch))
				break
			}
		}
		if len(initials) == 2 {
			break
		}
	}
	if len(initials) == 0 {
		return "U"
	}
	return string(initials)
}

func (h *Handler) catalogTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.In(h.config.Location).Format("02/01/2006 15:04 MST")
}

func orNoCatalogData(s string) string {
	if s == "" {
		return "—"
	}
	return s
}
