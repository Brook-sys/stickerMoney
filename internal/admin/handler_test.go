package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

const testOrigin = "https://admin.example.test"
const testPassword = "generated-test-secret-04"

type fakeStore struct {
	offers    []Offer
	changes   []OfferChange
	paused    bool
	sales     []SalesChange
	window    Window
	metrics   Metrics
	telemetry AttemptPage
	query     TelemetryQuery
}

func (s *fakeStore) ListOffers(context.Context) ([]Offer, error) { return s.offers, nil }
func (s *fakeStore) ApplyOfferChange(_ context.Context, change OfferChange) error {
	if change.Before != nil {
		for i, offer := range s.offers {
			if offer.ID != change.Before.ID {
				continue
			}
			if offer.Version != change.Before.Version {
				return ErrConflict
			}
			s.offers[i] = change.After
			s.offers[i].Version++
			s.changes = append(s.changes, change)
			return nil
		}
		return ErrConflict
	}
	newOffer := change.After
	newOffer.ID, newOffer.Version = "new", 1
	s.offers = append(s.offers, newOffer)
	s.changes = append(s.changes, change)
	return nil
}
func (s *fakeStore) SalesPaused(context.Context) (bool, error) { return s.paused, nil }
func (s *fakeStore) ApplySalesChange(_ context.Context, change SalesChange) error {
	if s.paused != change.BeforePaused {
		return ErrConflict
	}
	s.paused = change.AfterPaused
	s.sales = append(s.sales, change)
	return nil
}
func (s *fakeStore) Metrics(_ context.Context, window Window) (Metrics, error) {
	s.window = window
	return s.metrics, nil
}
func (s *fakeStore) AttemptTelemetry(_ context.Context, q TelemetryQuery) (AttemptPage, error) {
	s.query = q
	return s.telemetry, nil
}

func newTestHandler(t *testing.T, s *fakeStore) *Handler {
	t.Helper()
	h, err := New(Config{Origin: testOrigin, Username: "operator", Password: testPassword, SessionTTL: time.Minute, Location: time.FixedZone("TEST", -3*3600)}, s)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func request(h *Handler, method, path string, values url.Values, cookie *http.Cookie, origin string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, testOrigin+path, strings.NewReader(values.Encode()))
	if values != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func field(t *testing.T, w *httptest.ResponseRecorder, name string) string {
	t.Helper()
	results := regexp.MustCompile(`name="` + name + `" value="([\w-]+)"`).FindStringSubmatch(w.Body.String())
	if len(results) != 2 {
		t.Fatalf("expected %s field at HTTP %d: %.400s", name, w.Code, w.Body.String())
	}
	return results[1]
}

func expect(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("got HTTP %d want %d: %.600s", w.Code, status, w.Body.String())
	}
}

func signIn(t *testing.T, h *Handler) (*http.Cookie, string) {
	t.Helper()
	page := request(h, "GET", "/login", nil, nil, "")
	expect(t, page, 200)
	w := request(h, "POST", "/login", url.Values{"csrf": {field(t, page, "csrf")}, "username": {"operator"}, "password": {testPassword}}, page.Result().Cookies()[0], testOrigin)
	expect(t, w, 303)
	var session *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie {
			session = c
		}
	}
	if session == nil || !session.HttpOnly || !session.Secure || session.SameSite != http.SameSiteStrictMode || session.Domain != "" || session.Path != "/" || session.MaxAge != 60 {
		t.Fatalf("unexpected session cookie flags: %v", session)
	}
	return session, field(t, request(h, "GET", "/offers", nil, session, ""), "csrf")
}

func TestPrivateHTTPNoLoginKeepsFormProtection(t *testing.T) {
	s := &fakeStore{}
	h, err := New(Config{PrivateHTTP: true, Username: "admin"}, s)
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://localhost:18081"
	send := func(method, path string, form url.Values, cookie *http.Cookie, requestOrigin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
		r.Header.Set("Origin", requestOrigin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	expect(t, request(h, "GET", "/", nil, nil, ""), 421)
	page := send("GET", "/", nil, nil, "")
	expect(t, page, 200)
	if page.Header().Get("Referrer-Policy") != "same-origin" {
		t.Fatal("native form POSTs must retain their same-origin Origin header")
	}
	cookies := page.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Secure || !cookies[0].HttpOnly || page.Header().Get("Strict-Transport-Security") != "" {
		t.Fatal("unexpected private HTTP response")
	}
	form := url.Values{"csrf": {field(t, page, "csrf")}}
	expect(t, send("POST", "/confirm", form, cookies[0], "http://other.example.test"), 403)
	expect(t, send("POST", "/confirm", form, cookies[0], ""), 403)
	expect(t, send("POST", "/confirm", form, nil, origin), 401)
	expect(t, send("POST", "/confirm", url.Values{}, cookies[0], origin), 403)
	form.Set("paused", "yes")
	preview := send("POST", "/sales/preview", form, cookies[0], origin)
	expect(t, preview, 200)
	form.Set("preview", field(t, preview, "preview"))
	expect(t, send("POST", "/confirm", form, cookies[0], origin), 303)
	if !s.paused {
		t.Fatal("panel failed to pause sales")
	}
}

func TestOfferSaveUsesReais(t *testing.T) {
	s := &fakeStore{}
	h := newTestHandler(t, s)
	cookie, csrf := signIn(t, h)
	page := request(h, "GET", "/offers/edit", nil, cookie, "")
	if !strings.Contains(page.Body.String(), `action="/offers/save"`) || !strings.Contains(page.Body.String(), "Salvar pacote") {
		t.Fatal("save button missing")
	}
	values := url.Values{"csrf": {csrf}, "name": {"Pacote"}, "version": {"0"}, "price": {"5,999"}, "credits": {"30"}, "sort": {"0"}, "active": {"yes"}}
	bad := request(h, "POST", "/offers/save", values, cookie, testOrigin)
	expect(t, bad, 400)
	if !strings.Contains(bad.Body.String(), `value="5,999"`) || len(s.offers) != 0 {
		t.Fatal("invalid price was lost or saved")
	}
	values.Set("price", "5,99")
	saved := request(h, "POST", "/offers/save", values, cookie, testOrigin)
	expect(t, saved, 303)
	if len(s.offers) != 1 || s.offers[0].PriceCents != 599 || saved.Header().Get("Location") != "/offers?saved=1" {
		t.Fatal("price wasn't saved correctly")
	}
}

func TestPrivateAuthenticationAndCSRF(t *testing.T) {
	s := &fakeStore{}
	h := newTestHandler(t, s)
	now := time.Now()
	h.now = func() time.Time { return now }
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "http://admin.example.test/", nil))
	expect(t, w, 421)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "https://other.example.test/", nil))
	expect(t, w, 421)
	expect(t, request(h, "GET", "/metrics", nil, nil, ""), 303)
	expect(t, request(h, "POST", "/login", url.Values{"password": {testPassword}}, nil, testOrigin), 403)
	expect(t, request(h, "POST", "/confirm", url.Values{}, nil, testOrigin), 401)
	cookie, csrf := signIn(t, h)
	expect(t, request(h, "POST", "/confirm?csrf="+csrf, url.Values{}, cookie, testOrigin), 403)
	expect(t, request(h, "POST", "/logout", url.Values{"csrf": {csrf}}, cookie, "https://other.example.test"), 403)
	expect(t, request(h, "GET", "/metrics", nil, cookie, ""), 200)
	expect(t, request(h, "POST", "/logout", url.Values{"csrf": {csrf}}, cookie, testOrigin), 303)
	expect(t, request(h, "GET", "/metrics", nil, cookie, ""), 303)
	cookie, _ = signIn(t, h)
	now = now.Add(time.Minute)
	expect(t, request(h, "GET", "/metrics", nil, cookie, ""), 303)
}

func TestRateLimitAndInvalidConfiguration(t *testing.T) {
	s := &fakeStore{}
	for _, cfg := range []Config{{}, {Origin: "http://admin.example.test", Username: "operator", Password: testPassword}, {Origin: testOrigin + "/", Username: "operator", Password: testPassword}, {Origin: testOrigin, Username: "operator", Password: "short"}} {
		if _, err := New(cfg, s); err == nil {
			t.Fatal("unsafe configuration accepted")
		}
	}
	h := newTestHandler(t, s)
	now := time.Now()
	h.now = func() time.Time { return now }
	for i := 0; i <= maxLoginTries; i++ {
		p := request(h, "GET", "/login", nil, nil, "")
		w := request(h, "POST", "/login", url.Values{"csrf": {field(t, p, "csrf")}, "username": {"operator"}, "password": {"wrong"}}, p.Result().Cookies()[0], testOrigin)
		if i < maxLoginTries {
			expect(t, w, 401)
		} else {
			expect(t, w, 429)
		}
	}
	now = now.Add(time.Minute)
	signIn(t, h)
}

func TestOfferPreviewAuditConflictAndSales(t *testing.T) {
	s := &fakeStore{offers: []Offer{{ID: "basic", Version: 1, Name: "<script>x</script>", PriceCents: 300, Credits: 10, Active: true}}}
	h := newTestHandler(t, s)
	cookie, csrf := signIn(t, h)
	list := request(h, "GET", "/offers", nil, cookie, "")
	if strings.Contains(list.Body.String(), "<script>") || !strings.Contains(list.Body.String(), "&lt;script&gt;") {
		t.Fatal("unescaped offer")
	}
	edit := request(h, "GET", "/offers/edit?id=basic", nil, cookie, "")
	expect(t, edit, 200)
	v := url.Values{"csrf": {csrf}, "id": {"basic"}, "version": {"1"}, "name": {"Básico"}, "price": {"450"}, "credits": {"10"}, "sort": {"7"}}
	preview := request(h, "POST", "/offers/preview", v, cookie, testOrigin)
	expect(t, preview, 200)
	if len(s.changes) != 0 {
		t.Fatal("preview mutated offer")
	}
	confirm := url.Values{"csrf": {csrf}, "preview": {field(t, preview, "preview")}, "price": {"1"}}
	expect(t, request(h, "POST", "/confirm", confirm, cookie, testOrigin), 303)
	if len(s.changes) != 1 || s.changes[0].Before.PriceCents != 300 || s.changes[0].After.PriceCents != 450 || s.changes[0].After.Active || s.changes[0].Actor != "operator" || s.changes[0].At.IsZero() {
		t.Fatalf("unexpected change: %#v", s.changes)
	}
	expect(t, request(h, "POST", "/confirm", confirm, cookie, testOrigin), 409)
	expect(t, request(h, "POST", "/offers/preview", v, cookie, testOrigin), 409)
	v.Set("version", "2")
	preview = request(h, "POST", "/offers/preview", v, cookie, testOrigin)
	s.offers[0].Version++
	confirm.Set("preview", field(t, preview, "preview"))
	expect(t, request(h, "POST", "/confirm", confirm, cookie, testOrigin), 409)
	v.Set("id", "")
	v.Set("version", "0")
	v.Set("active", "yes")
	preview = request(h, "POST", "/offers/preview", v, cookie, testOrigin)
	confirm.Set("preview", field(t, preview, "preview"))
	expect(t, request(h, "POST", "/confirm", confirm, cookie, testOrigin), 303)
	if len(s.changes) != 2 || s.changes[1].Before != nil || !s.changes[1].After.Active {
		t.Fatal("creation was not recorded")
	}
	preview = request(h, "POST", "/sales/preview", url.Values{"csrf": {csrf}, "paused": {"yes"}}, cookie, testOrigin)
	if s.paused {
		t.Fatal("preview changed sales")
	}
	confirm.Set("preview", field(t, preview, "preview"))
	expect(t, request(h, "POST", "/confirm", confirm, cookie, testOrigin), 303)
	if !s.paused || len(s.sales) != 1 || s.sales[0].Actor != "operator" {
		t.Fatal("sales not paused/audited")
	}
}

func TestConcurrentConfirmationIsSingleUse(t *testing.T) {
	s := &fakeStore{}
	h := newTestHandler(t, s)
	cookie, csrf := signIn(t, h)
	preview := request(h, "POST", "/offers/preview", url.Values{"csrf": {csrf}, "version": {"0"}, "name": {"Básico"}, "price": {"300"}, "credits": {"10"}, "sort": {"0"}}, cookie, testOrigin)
	fields := url.Values{"csrf": {csrf}, "preview": {field(t, preview, "preview")}}
	codes := make(chan int, 2)
	for i := 0; i < 2; i++ {
		go func() { codes <- request(h, "POST", "/confirm", fields, cookie, testOrigin).Code }()
	}
	first, second := <-codes, <-codes
	if !((first == 303 && second == 409) || (first == 409 && second == 303)) || len(s.changes) != 1 {
		t.Fatalf("expected exactly one mutation, got HTTP %d/%d and %d changes", first, second, len(s.changes))
	}
}

func TestMetricsAndSimulatorPages(t *testing.T) {
	now := time.Date(2026, 3, 5, 2, 0, 0, 0, time.UTC)
	people, buyers, purchases, gross := int64(4), int64(1), int64(2), int64(600)
	connected := false
	one, two := time.Second, 2*time.Second
	s := &fakeStore{metrics: Metrics{People: &people, Buyers: &buyers, Purchases: &purchases, GrossCents: &gross, WhatsAppConnected: &connected}, telemetry: AttemptPage{Attempts: []Attempt{{At: now.Add(-time.Minute), Convert: &one}, {At: now.Add(-time.Minute), Convert: &two}}, Truncated: true}}
	h := newTestHandler(t, s)
	h.now = func() time.Time { return now }
	cookie, csrf := signIn(t, h)
	w := request(h, "GET", "/metrics?period=7&profile=v1&min_duration=1", nil, cookie, "")
	expect(t, w, 200)
	if s.window.Start.Day() != 26 || s.window.Start.Month() != time.February || s.window.Start.Location().String() != "TEST" || s.query.Profile != "v1" || s.query.MinOutputSeconds != 1 || s.query.Limit != telemetryLimit {
		t.Fatalf("bad query %#v", s.query)
	}
	for _, text := range []string{"Sem dados", "Desconectada", "R$ 3.00 (n=2)", "Amostra parcial", "2026-03-04", "1.500 s (n=2)"} {
		if !strings.Contains(w.Body.String(), text) {
			t.Fatalf("missing output %q", text)
		}
	}
	expect(t, request(h, "GET", "/simulator", nil, cookie, ""), 200)
	w = request(h, "POST", "/simulator", url.Values{"csrf": {csrf}, "price": {"300"}, "credits": {"10"}, "model": {"fixed"}, "hosting": {"120"}, "monthly": {"60"}}, cookie, testOrigin)
	expect(t, w, 200)
	for _, text := range []string{"parcial", "Custo alto", "R$ 2.000000"} {
		if !strings.Contains(w.Body.String(), text) {
			t.Fatalf("missing output %q", text)
		}
	}
	if len(s.changes) != 0 || len(s.sales) != 0 {
		t.Fatal("simulation has side effects")
	}
}
