package admin

import (
	"bytes"
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"

	"github.com/Brook-sys/stickerMoney/internal/store"
)

// SupportStore is the optional inbox extension of the panel's Store.
// It must not return source chat, bot or message identifiers.
type SupportStore interface {
	ListSupport(context.Context, store.SupportStatus, int64, int) ([]store.SupportSummary, error)
	GetSupport(context.Context, int64) (store.SupportReport, error)
	UpdateSupportStatus(context.Context, int64, store.SupportStatus, store.SupportStatus) error
}

func (h *Handler) supportEnabled() bool {
	_, ok := h.store.(SupportStore)
	return ok
}

// support runs only after the panel's origin, session, CSRF and timeout checks.
// Provide SupportStore only after explicit opt-in and restricting the listener
// to the operator, especially in no-login private HTTP mode.
func (h *Handler) support(w http.ResponseWriter, r *http.Request, csrf string) {
	if !h.supportEnabled() {
		http.NotFound(w, r)
		return
	}
	source := h.store.(SupportStore)
	data := supportPageData{CSRF: csrf, PaymentMode: paymentModeLabel(h.config.PaymentMode), PrivateHTTP: h.config.PrivateHTTP}
	_, data.BrandingEnabled = h.store.(BrandingStore)
	_, data.CatalogEnabled = h.store.(CatalogStore)
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		badSupportRequest(w)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /support":
		data.Filter = store.SupportStatus(query.Get("status"))
		before := int64(0)
		if query.Has("before") {
			before = supportProtocol(query.Get("before"))
		}
		if (query.Has("before") && before == 0) || len(query["before"]) > 1 || len(query["status"]) > 1 || (data.Filter != "" && !data.Filter.Valid()) {
			badSupportRequest(w)
			return
		}
		const pageSize = 30
		rows, err := source.ListSupport(r.Context(), data.Filter, before, pageSize+1)
		if err != nil {
			supportError(w, r, err)
			return
		}
		if len(rows) > pageSize {
			data.Next = rows[pageSize-1].Protocol
			rows = rows[:pageSize]
		}
		for i := range rows {
			rows[i].CreatedAt = rows[i].CreatedAt.In(h.config.Location)
		}
		data.Rows = rows
	case "GET /support/detail":
		protocol := supportProtocol(query.Get("id"))
		if protocol == 0 || len(query["id"]) != 1 {
			badSupportRequest(w)
			return
		}
		report, err := source.GetSupport(r.Context(), protocol)
		if err != nil {
			supportError(w, r, err)
			return
		}
		report.CreatedAt = report.CreatedAt.In(h.config.Location)
		data.Report = &report
		data.Saved = query.Get("saved") == "1"
	case "POST /support/status":
		protocol := supportProtocol(r.PostForm.Get("id"))
		expected := store.SupportStatus(r.PostForm.Get("expected"))
		status := store.SupportStatus(r.PostForm.Get("status"))
		if protocol == 0 || !expected.Valid() || !status.Valid() {
			badSupportRequest(w)
			return
		}
		if err := source.UpdateSupportStatus(r.Context(), protocol, expected, status); err != nil {
			supportError(w, r, err)
			return
		}
		http.Redirect(w, r, "/support/detail?id="+strconv.FormatInt(protocol, 10)+"&saved=1", http.StatusSeeOther)
		return
	default:
		http.NotFound(w, r)
		return
	}
	var buf bytes.Buffer
	if err := supportPage.Execute(&buf, data); err != nil {
		unavailable(w)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}

func supportProtocol(value string) int64 {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id < 1 {
		return 0
	}
	return id
}

func badSupportRequest(w http.ResponseWriter) {
	http.Error(w, "Consulta ou formulário de suporte inválido.", http.StatusBadRequest)
}

func supportError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, store.ErrConflict):
		http.Error(w, "O status mudou. Volte ao relato, recarregue a página e tente novamente.", http.StatusConflict)
	case errors.Is(err, store.ErrInvalid):
		badSupportRequest(w)
	default:
		unavailable(w)
	}
}

type supportPageData struct {
	CSRF, PaymentMode                                   string
	BrandingEnabled, CatalogEnabled, PrivateHTTP, Saved bool
	Filter                                              store.SupportStatus
	Next                                                int64
	Rows                                                []store.SupportSummary
	Report                                              *store.SupportReport
}

var supportPage = template.Must(template.New("support").Funcs(template.FuncMap{
	"statusLabel": func(status store.SupportStatus) string {
		switch status {
		case store.SupportNew:
			return "Novo"
		case store.SupportInReview:
			return "Em análise"
		case store.SupportResolved:
			return "Resolvido"
		default:
			return "—"
		}
	},
}).Parse(`<!doctype html>
<html lang="pt-BR">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Suporte · StickerMoney</title>
<style>
*{box-sizing:border-box}body{margin:0;background:#f4f7f6;color:#152721;font:1rem/1.5 system-ui,sans-serif}
header{background:#102d25;color:white}main,nav{width:min(100% - 2rem,69rem);margin:auto}nav{padding:1rem 0;display:flex;align-items:center;flex-wrap:wrap;gap:.65rem}
nav a,nav button{color:white;padding:.5rem .75rem;border-radius:.45rem;text-decoration:none}nav a:hover,nav a[aria-current=page]{background:#245447}
main{padding:1.75rem 0 3rem}h1{font-size:clamp(1.7rem,5vw,2.45rem);line-height:1.15}h1,h2,p{margin:0 0 .8rem}
a{color:#106148}a:focus-visible,button:focus-visible,select:focus-visible{outline:3px solid #16765a;outline-offset:3px}
section,.card{padding:clamp(1rem,3vw,1.5rem);border:1px solid #d6e2dc;background:white;border-radius:.8rem;margin:1rem 0}
button,select{padding:.55rem .75rem;border:1px solid #a9bab1;border-radius:.45rem;font:inherit}button{background:#0d654b;color:white;font-weight:700;cursor:pointer}
.scroll{overflow:auto}table{width:100%;border-collapse:collapse}th,td{text-align:left;padding:.7rem;border-bottom:1px solid #e0e8e4}td,time{overflow-wrap:anywhere}
.report{white-space:pre-wrap;overflow-wrap:anywhere}.mode,.success{display:inline-block;padding:.45rem .65rem;border-radius:.45rem;background:#e4eee9;color:#29453a}
</style></head>
<body><header><nav aria-label="Menu principal"><strong>StickerMoney</strong><a href="/offers">Pacotes</a>{{if .BrandingEnabled}}<a href="/branding">Marca das figurinhas</a>{{end}}{{if .CatalogEnabled}}<a href="/users">Usuários</a>{{end}}<a href="/metrics">Métricas</a><a href="/simulator">Simulador</a><a href="/support" aria-current="page">Suporte</a>{{if not .PrivateHTTP}}<form method="post" action="/logout"><input type="hidden" name="csrf" value="{{.CSRF}}"><button>Sair</button></form>{{end}}</nav></header>
<main><h1>Caixa de entrada de suporte</h1><p class="mode"><strong>Pagamento:</strong> {{.PaymentMode}}</p>
{{if .Report}}
<p><a href="/support">← Voltar à caixa de entrada</a></p>
{{if .Saved}}<p class="success" role="status">Status salvo.</p>{{end}}
{{with .Report}}<section><h2>Protocolo #{{.Protocol}}</h2><p><time datetime="{{.CreatedAt.Format "2006-01-02T15:04:05Z07:00"}}">{{.CreatedAt.Format "02/01/2006 15:04 MST"}}</time> · {{statusLabel .Status}}</p><p class="report">{{.Text}}</p></section>
<form class="card" method="post" action="/support/status"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="id" value="{{.Protocol}}"><input type="hidden" name="expected" value="{{.Status}}"><label>Status {{template "supportStatusOptions" .Status}}</label> <button>Salvar status</button></form>{{end}}
{{else}}
<form class="card" method="get" action="/support"><label>Status <select name="status"><option value="">Todos</option>{{template "supportOptions" .Filter}}</select></label> <button>Filtrar</button></form>
{{if .Rows}}<div class="scroll"><table aria-label="Relatos de suporte"><thead><tr><th scope="col">Protocolo</th><th scope="col">Data</th><th scope="col">Resumo</th><th scope="col">Status</th></tr></thead><tbody>
{{range .Rows}}<tr><th scope="row"><a href="/support/detail?id={{.Protocol}}">#{{.Protocol}}</a></th><td><time datetime="{{.CreatedAt.Format "2006-01-02T15:04:05Z07:00"}}">{{.CreatedAt.Format "02/01/2006 15:04 MST"}}</time></td><td>{{.Excerpt}}</td><td>{{statusLabel .Status}}</td></tr>{{end}}
</tbody></table></div>{{else}}<p>Nenhum relato nesta seleção.</p>{{end}}
{{if .Next}}<p><a href="/support?status={{.Filter}}&amp;before={{.Next}}">Relatos mais antigos</a></p>{{end}}
{{end}}
</main></body></html>
{{define "supportStatusOptions"}}<select name="status">{{template "supportOptions" .}}</select>{{end}}
{{define "supportOptions"}}<option value="new"{{if eq . "new"}} selected{{end}}>Novo</option><option value="in_review"{{if eq . "in_review"}} selected{{end}}>Em análise</option><option value="resolved"{{if eq . "resolved"}} selected{{end}}>Resolvido</option>{{end}}
`))
