package admin

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"errors"
	"html/template"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
)

//go:embed panel.html
var panelHTML string

const (
	sessionCookie = "__Host-stickermoney-admin"
	loginCookie   = "__Host-stickermoney-login"
	privateCookie = "stickermoney-private"
	maxSessions   = 128
	maxLoginTries = 10
	maxOfferRows  = 200
)

type session struct {
	csrf    string
	expires time.Time
	pending preview
}

type preview struct {
	id       string
	expires  time.Time
	offer    *OfferChange
	sales    *SalesChange
	branding *BrandingChange
	credit   *creditPreview
}

// Handler handles the root of a dedicated private HTTPS origin. Sessions and
// pending confirmations are process-local and are invalidated on restart.
type Handler struct {
	store     Store
	config    Config
	origin    *url.URL
	userHash  [sha256.Size]byte
	passHash  [sha256.Size]byte
	page      *template.Template
	now       func() time.Time
	mu        sync.Mutex
	sessions  map[string]*session
	loginFrom time.Time
	loginUsed int
}

// New rejects missing or malformed credentials and origin. Without a trusted
// TLS terminator, non-TLS requests are rejected, not upgraded.
func New(config Config, store Store) (*Handler, error) {
	origin, err := url.Parse(config.Origin)
	if !config.PrivateHTTP && (err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil || origin.Path != "" || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" || origin.Opaque != "" || origin.String() != config.Origin || strings.Contains(config.Origin, "#")) {
		return nil, errors.New("admin: expected an explicit HTTPS origin without a trailing slash")
	}
	if !config.PrivateHTTP && (config.Username == "" || len(config.Username) > 100 || strings.TrimSpace(config.Username) != config.Username || strings.ContainsFunc(config.Username, unicode.IsControl) || len(config.Password) < 16 || len(config.Password) > 1024 || strings.TrimSpace(config.Password) == "" || config.Password == config.Username) {
		return nil, errors.New("admin: invalid username or password (password must be 16–1024 bytes)")
	}
	if store == nil {
		return nil, errors.New("admin: store is required")
	}
	if config.SessionTTL == 0 {
		config.SessionTTL = 30 * time.Minute
	}
	if config.StoreTimeout == 0 {
		config.StoreTimeout = 2 * time.Second
	}
	if config.SessionTTL < time.Second || config.SessionTTL > 24*time.Hour || config.StoreTimeout < 0 || config.StoreTimeout > 10*time.Second {
		return nil, errors.New("admin: invalid session or store timeout")
	}
	if config.Location == nil {
		config.Location = time.UTC
	}
	page, err := template.New("panel").Funcs(template.FuncMap{"brl": brl}).Parse(panelHTML)
	if err != nil {
		return nil, err
	}
	h := &Handler{
		store: store, origin: origin, page: page, now: time.Now,
		userHash: sha256.Sum256([]byte(config.Username)), passHash: sha256.Sum256([]byte(config.Password)),
		sessions: make(map[string]*session),
	}
	config.Password = ""
	h.config = config
	return h, nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	policy := "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
	if r.URL.Path == "/users/detail" {
		policy += "; img-src 'self'"
	}
	w.Header().Set("Content-Security-Policy", policy)
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// no-referrer makes browsers send Origin: null on native form POSTs.
	// Keep the origin for our own forms without sending referrer data elsewhere.
	w.Header().Set("Referrer-Policy", "same-origin")
	if h.config.PrivateHTTP && !privateHTTPHost(r.Host) {
		http.Error(w, "Use o IP privado ou localhost para abrir o painel.", http.StatusMisdirectedRequest)
		return
	}
	if !h.config.PrivateHTTP && ((!h.config.BehindTLSProxy && r.TLS == nil) || !strings.EqualFold(r.Host, h.origin.Host)) {
		http.Error(w, "Acesso administrativo indisponível neste endereço.", http.StatusMisdirectedRequest)
		return
	}
	if !h.config.PrivateHTTP {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "Método não permitido.", http.StatusMethodNotAllowed)
		return
	}
	if r.Method == http.MethodPost && !h.validOrigin(r) {
		http.Error(w, "Origem inválida.", http.StatusForbidden)
		return
	}
	key, csrf, ok := h.currentSession(r)
	if h.config.PrivateHTTP && !ok && r.Method == http.MethodGet {
		key, csrf, ok = h.openPrivateSession(w)
		if !ok {
			unavailable(w)
			return
		}
	}
	if !h.config.PrivateHTTP && r.URL.Path == "/login" {
		if ok {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		h.login(w, r)
		return
	}
	if !ok {
		if r.Method == http.MethodGet {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
		} else {
			http.Error(w, "Autenticação necessária.", http.StatusUnauthorized)
		}
		return
	}
	if r.Method == http.MethodPost {
		if !readForm(w, r) {
			return
		}
		if !equalSecret(csrf, r.PostForm.Get("csrf")) {
			http.Error(w, "Formulário expirado ou inválido.", http.StatusForbidden)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), h.config.StoreTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	switch r.Method + " " + r.URL.Path {
	case "POST /logout":
		if h.config.PrivateHTTP {
			http.NotFound(w, r)
			return
		}
		h.mu.Lock()
		delete(h.sessions, key)
		h.mu.Unlock()
		setCookie(w, sessionCookie, "", -1)
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	case "GET /", "GET /offers":
		h.offers(w, r, csrf)
	case "GET /offers/edit":
		h.editOffer(w, r, csrf)
	case "POST /offers/save", "POST /offers/preview":
		h.previewOffer(w, r, key, csrf)
	case "POST /sales/save", "POST /sales/preview":
		h.previewSales(w, r, key, csrf)
	case "GET /branding", "POST /branding/save", "POST /branding/preview":
		h.branding(w, r, key, csrf)
	case "POST /confirm":
		h.confirm(w, r, key, csrf)
	case "GET /support", "GET /support/detail", "POST /support/status":
		h.support(w, r, csrf)
	case "GET /users", "POST /users/search", "GET /users/detail", "GET /users/photo", "POST /users/credits/preview":
		h.catalog(w, r, key, csrf)
	case "GET /metrics":
		h.metrics(w, r, csrf)
	case "GET /diagnostics":
		h.mediaDiagnostics(w, r, csrf)
	case "GET /simulator", "POST /simulator":
		h.simulator(w, r, csrf)
	default:
		http.NotFound(w, r)
	}
}

// Restrict browser hostnames in this mode to prevent DNS rebinding. This is
// not network access control; the operator must still use a private bind.
func privateHTTPHost(host string) bool {
	if value, _, err := net.SplitHostPort(host); err == nil {
		host = value
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate() || netip.PrefixFrom(netip.AddrFrom4([4]byte{100, 64, 0, 0}), 10).Contains(ip)
}

func (h *Handler) validOrigin(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return false
	}
	values := r.Header.Values("Origin")
	if h.config.PrivateHTTP {
		return len(values) == 1 && strings.EqualFold(values[0], "http://"+r.Host)
	}
	return len(values) == 0 || (len(values) == 1 && strings.EqualFold(values[0], h.origin.Scheme+"://"+h.origin.Host))
}

func readForm(w http.ResponseWriter, r *http.Request) bool {
	if contentType := strings.TrimSpace(strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0]); !strings.EqualFold(contentType, "application/x-www-form-urlencoded") {
		http.Error(w, "Formato de formulário inválido.", http.StatusUnsupportedMediaType)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, "Formulário grande demais.", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "Formulário inválido.", http.StatusBadRequest)
		}
		return false
	}
	for _, values := range r.PostForm {
		if len(values) != 1 {
			http.Error(w, "Campos repetidos no formulário.", http.StatusBadRequest)
			return false
		}
	}
	return true
}

func token() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func equalSecret(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func setCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: maxAge})
}

func (h *Handler) currentSession(r *http.Request) (key, csrf string, ok bool) {
	name := sessionCookie
	if h.config.PrivateHTTP {
		name = privateCookie
	}
	cookie, err := r.Cookie(name)
	if err != nil || len(cookie.Value) != 43 {
		return "", "", false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.sessions[cookie.Value]
	if !ok {
		return "", "", false
	}
	if !h.now().Before(s.expires) {
		delete(h.sessions, cookie.Value)
		return "", "", false
	}
	return cookie.Value, s.csrf, true
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		h.loginPage(w, http.StatusOK, "")
		return
	}
	if !readForm(w, r) {
		return
	}
	cookie, err := r.Cookie(loginCookie)
	if err != nil || len(cookie.Value) != 43 || !equalSecret(cookie.Value, r.PostForm.Get("csrf")) {
		http.Error(w, "Formulário expirado ou inválido. Abra a página de login novamente.", http.StatusForbidden)
		return
	}
	h.mu.Lock()
	now := h.now()
	if !now.Before(h.loginFrom.Add(time.Minute)) {
		h.loginFrom, h.loginUsed = now, 0
	}
	if h.loginUsed >= maxLoginTries {
		h.mu.Unlock()
		w.Header().Set("Retry-After", "60")
		http.Error(w, "Muitas tentativas. Aguarde um minuto.", http.StatusTooManyRequests)
		return
	}
	h.loginUsed++
	h.mu.Unlock()
	userHash, passHash := sha256.Sum256([]byte(r.PostForm.Get("username"))), sha256.Sum256([]byte(r.PostForm.Get("password")))
	if subtle.ConstantTimeCompare(h.userHash[:], userHash[:])&subtle.ConstantTimeCompare(h.passHash[:], passHash[:]) != 1 {
		h.loginPage(w, http.StatusUnauthorized, "Credenciais inválidas.")
		return
	}
	key, _, ok := h.newSession()
	if !ok {
		unavailable(w)
		return
	}
	setCookie(w, loginCookie, "", -1)
	setCookie(w, sessionCookie, key, int(h.config.SessionTTL/time.Second))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (h *Handler) openPrivateSession(w http.ResponseWriter) (key, csrf string, ok bool) {
	key, csrf, ok = h.newSession()
	if ok {
		http.SetCookie(w, &http.Cookie{Name: privateCookie, Value: key, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: int(h.config.SessionTTL / time.Second)})
	}
	return
}

func (h *Handler) newSession() (string, string, bool) {
	key, err := token()
	if err != nil {
		return "", "", false
	}
	csrf, err := token()
	if err != nil {
		return "", "", false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	for id, s := range h.sessions {
		if !now.Before(s.expires) {
			delete(h.sessions, id)
		}
	}
	if len(h.sessions) >= maxSessions {
		return "", "", false
	}
	h.sessions[key] = &session{csrf: csrf, expires: now.Add(h.config.SessionTTL)}
	return key, csrf, true
}

func (h *Handler) loginPage(w http.ResponseWriter, status int, message string) {
	csrf, err := token()
	if err != nil {
		unavailable(w)
		return
	}
	setCookie(w, loginCookie, csrf, 300)
	h.render(w, status, pageData{Title: "Acesso administrativo", Mode: "login", CSRF: csrf, Message: message})
}

func unavailable(w http.ResponseWriter) {
	http.Error(w, "Painel temporariamente indisponível. Consulte os registros operacionais.", http.StatusServiceUnavailable)
}

func (h *Handler) render(w http.ResponseWriter, status int, data pageData) {
	data.PrivateHTTP = h.config.PrivateHTTP
	data.PaymentMode = paymentModeLabel(h.config.PaymentMode)
	_, data.BrandingEnabled = h.store.(BrandingStore)
	_, data.CatalogEnabled = h.store.(CatalogStore)
	_, data.DiagnosticsEnabled = h.store.(mediaDiagnosticStore)
	data.SupportEnabled = h.supportEnabled()
	var buf bytes.Buffer
	if err := h.page.Execute(&buf, data); err != nil {
		unavailable(w)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}
