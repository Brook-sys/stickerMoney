package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Brook-sys/stickerMoney/internal/store"
)

func TestPrivatePanelBrandingSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), databaseName("mercadopago"))
	db, err := store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	h, err := makePanel(settings{adminPrivate: true, provider: "mercadopago"}, panelStore{db: db})
	if err != nil {
		t.Fatal(err)
	}
	const origin = "http://localhost:18081"
	page := httptest.NewRecorder()
	h.ServeHTTP(page, httptest.NewRequest(http.MethodGet, origin+"/branding", nil))
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(page.Body.String())
	if page.Code != http.StatusOK || len(csrf) != 2 || len(page.Result().Cookies()) != 1 {
		t.Fatalf("could not open private branding form: HTTP %d", page.Code)
	}
	v := url.Values{"csrf": {csrf[1]}, "version": {"0"}, "package": {" Meu pacote "}, "author": {" Autora "}, "mark": {" Minha marca "}}
	r := httptest.NewRequest(http.MethodPost, origin+"/branding/save", strings.NewReader(v.Encode()))
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(page.Result().Cookies()[0])
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, r)
	if resp.Code != http.StatusSeeOther || resp.Header().Get("Location") != "/branding?saved=1" {
		t.Fatalf("branding save: HTTP %d", resp.Code)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.StickerBranding(t.Context())
	if err != nil || got.Version != 1 || got.Package != "Meu pacote" || got.Author != "Autora" || got.Mark != "Minha marca" {
		t.Fatalf("branding did not survive reopen: %+v (%v)", got, err)
	}
}

func TestPanelEditsRealSQLiteWithoutChangingExistingOrder(t *testing.T) {
	db := testDB(t)
	old, err := db.CreateOrder(t.Context(), store.NewOrder{ID: "existing", Bot: "account", Chat: "chat", OfferID: "dez", OfferVersion: 1, Provider: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	const origin = "https://ops.example.test"
	const testingPassword = "not-a-live-password-123"
	h, err := makePanel(settings{adminOrigin: origin, adminPassword: testingPassword}, panelStore{db: db, connected: func() bool { return false }})
	if err != nil {
		t.Fatal(err)
	}
	req := func(method, path string, v url.Values, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(v.Encode()))
		if method == "POST" {
			r.Header.Set("Origin", origin)
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: HTTP %d want %d", method, path, w.Code, want)
		}
		return w
	}
	field := func(w *httptest.ResponseRecorder, name string) string {
		t.Helper()
		v := regexp.MustCompile(`name="` + name + `" value="([\w-]+)"`).FindStringSubmatch(w.Body.String())
		if len(v) != 2 {
			t.Fatalf("missing %s", name)
		}
		return v[1]
	}
	p := req("GET", "/login", nil, nil, 200)
	signed := req("POST", "/login", url.Values{"username": {"admin"}, "password": {testingPassword}, "csrf": {field(p, "csrf")}}, p.Result().Cookies()[0], 303)
	var session *http.Cookie
	for _, c := range signed.Result().Cookies() {
		if c.Value != "" && c.MaxAge > 0 {
			session = c
		}
	}
	if session == nil || !session.Secure || !session.HttpOnly {
		t.Fatal("missing secure session")
	}
	csrf := field(req("GET", "/offers", nil, session, 200), "csrf")
	preview := req("POST", "/offers/preview", url.Values{"csrf": {csrf}, "id": {"dez"}, "version": {"1"}, "name": {"Básico"}, "price": {"450"}, "credits": {"10"}, "sort": {"1"}, "active": {"yes"}}, session, 200)
	req("POST", "/confirm", url.Values{"csrf": {csrf}, "preview": {field(preview, "preview")}}, session, 303)
	offers, err := db.OfferHistory(t.Context(), "dez")
	if err != nil || len(offers) != 2 || offers[0].Version != 2 || offers[0].PriceCents != 450 || offers[0].Actor != "admin" {
		t.Fatalf("history: %+v %v", offers, err)
	}
	persisted, err := db.GetOrder(t.Context(), old.ID)
	if err != nil || persisted.PriceCents != 300 || persisted.OfferVersion != 1 {
		t.Fatalf("frozen order: %+v %v", persisted, err)
	}
	req("GET", "/metrics", nil, session, 200)
}
