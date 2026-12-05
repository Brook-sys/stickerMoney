package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/Brook-sys/stickerMoney/internal/store"
)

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
