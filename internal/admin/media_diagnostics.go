package admin

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/Brook-sys/stickerMoney/internal/store"
)

const diagnosticPageLimit = 200

type mediaDiagnosticStore interface {
	ListMediaDiagnostics(context.Context, store.MediaDiagnosticQuery) ([]store.MediaDiagnostic, error)
}

type diagnosticRow struct {
	store.MediaDiagnostic
	When string
}

type diagnosticView struct {
	Stage, Severity, Code string
	Rows                  []diagnosticRow
	Truncated             bool
}

func (h *Handler) mediaDiagnostics(w http.ResponseWriter, r *http.Request, csrf string) {
	db, ok := h.store.(mediaDiagnosticStore)
	if !ok {
		http.NotFound(w, r)
		return
	}
	filters, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(filters["period"]) > 1 || len(filters["stage"]) > 1 || len(filters["severity"]) > 1 || len(filters["code"]) > 1 {
		http.Error(w, "Filtro inválido.", http.StatusBadRequest)
		return
	}
	period := filters.Get("period")
	var days int
	switch period {
	case "", "today":
		period, days = "today", 1
	case "7":
		days = 7
	case "30":
		days = 30
	default:
		http.Error(w, "Período inválido.", http.StatusBadRequest)
		return
	}
	now := h.now().In(h.config.Location)
	noon := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, h.config.Location)
	start := localMidnight(noon.AddDate(0, 0, -(days - 1)))
	q := store.MediaDiagnosticQuery{From: start, To: now, Stage: filters.Get("stage"), Severity: filters.Get("severity"), Code: filters.Get("code"), Limit: diagnosticPageLimit + 1}
	if (q.Stage != "" && !store.ValidMediaDiagnosticToken(q.Stage)) || (q.Severity != "" && !store.ValidMediaDiagnosticSeverity(q.Severity)) {
		http.Error(w, "Filtro inválido.", http.StatusBadRequest)
		return
	}
	rows, err := db.ListMediaDiagnostics(r.Context(), q)
	if errors.Is(err, store.ErrInvalid) {
		http.Error(w, "Filtro inválido.", http.StatusBadRequest)
		return
	}
	if err != nil {
		unavailable(w)
		return
	}
	view := diagnosticView{Stage: q.Stage, Severity: q.Severity, Code: q.Code, Truncated: len(rows) > diagnosticPageLimit}
	for _, row := range rows[:min(len(rows), diagnosticPageLimit)] {
		view.Rows = append(view.Rows, diagnosticRow{MediaDiagnostic: row, When: stamp(&row.At, h.config.Location)})
	}
	h.render(w, http.StatusOK, pageData{Title: "Diagnósticos de mídia", Mode: "diagnostics", CSRF: csrf,
		Period: period, Interval: interval(Window{Start: start, End: now}), Diagnostics: view})
}
