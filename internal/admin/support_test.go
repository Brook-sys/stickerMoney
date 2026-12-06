package admin

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Brook-sys/stickerMoney/internal/store"
)

type testSupportStore struct {
	*fakeStore
	SupportStore
	db *store.Store
}

func newSupportTestStore(t *testing.T) testSupportStore {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.EnsureSupportSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	return testSupportStore{fakeStore: &fakeStore{}, SupportStore: db, db: db}
}

func TestSupportInboxAuthEscapingAndStatus(t *testing.T) {
	s := newSupportTestStore(t)
	h, err := New(Config{Origin: testOrigin, Username: "operator", Password: testPassword, SessionTTL: time.Minute}, s)
	if err != nil {
		t.Fatal(err)
	}
	const excerpt = "<script>alert(1)</script>"
	const tail = "full-report-only"
	id, err := s.db.SaveSupport(t.Context(), "source-bot", "source-chat", "source-id", excerpt+"\n"+strings.Repeat("x", 200)+tail)
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/support/detail?id=%d", id)
	anon := request(h, http.MethodGet, path, nil, nil, "")
	expect(t, anon, http.StatusSeeOther)
	if anon.Header().Get("Location") != "/login" || strings.Contains(anon.Body.String(), tail) {
		t.Fatal("anonymous detail exposed report")
	}
	cookie, csrf := signIn(t, h)
	panel := request(h, http.MethodGet, "/offers", nil, cookie, "")
	if !strings.Contains(panel.Body.String(), `href="/support"`) {
		t.Fatal("support missing from navigation with the optional interface")
	}
	page := request(h, http.MethodGet, "/support?status=new", nil, cookie, "")
	expect(t, page, http.StatusOK)
	if !strings.Contains(page.Body.String(), "&lt;script&gt;") || strings.Contains(page.Body.String(), tail) {
		t.Fatal("list must show escaped excerpt only")
	}
	detail := request(h, http.MethodGet, path, nil, cookie, "")
	expect(t, detail, http.StatusOK)
	if detail.Header().Get("Cache-Control") != "no-store" || !strings.Contains(detail.Body.String(), tail) || !strings.Contains(detail.Body.String(), "&lt;script&gt;") {
		t.Fatal("detail must show escaped full report with cache disabled")
	}
	for _, value := range []string{excerpt, "source-bot", "source-chat", "source-id"} {
		if strings.Contains(detail.Body.String(), value) || strings.Contains(page.Body.String(), value) {
			t.Fatal("inbox exposed an identifier or unescaped report")
		}
	}
	values := url.Values{"csrf": {csrf}, "id": {strconv.FormatInt(id, 10)}, "expected": {"new"}, "status": {"in_review"}}
	const update = "/support/status"
	expect(t, request(h, http.MethodPost, update, values, nil, testOrigin), http.StatusUnauthorized)
	expect(t, request(h, http.MethodPost, update, values, cookie, "https://other.example.test"), http.StatusForbidden)
	values.Set("csrf", "wrong-token")
	expect(t, request(h, http.MethodPost, update, values, cookie, testOrigin), http.StatusForbidden)
	got, err := s.GetSupport(t.Context(), id)
	if err != nil || got.Status != store.SupportNew {
		t.Fatalf("rejected requests changed status: %+v, %v", got, err)
	}
	values.Set("csrf", csrf)
	values.Set("status", "arbitrary")
	expect(t, request(h, http.MethodPost, update, values, cookie, testOrigin), http.StatusBadRequest)
	values.Set("status", "in_review")
	saved := request(h, http.MethodPost, update, values, cookie, testOrigin)
	expect(t, saved, http.StatusSeeOther)
	if saved.Header().Get("Location") != path+"&saved=1" {
		t.Fatal("status update did not redirect to the report")
	}
	expect(t, request(h, http.MethodPost, update, values, cookie, testOrigin), http.StatusConflict)
	filtered := request(h, http.MethodGet, "/support?status=new", nil, cookie, "")
	expect(t, filtered, http.StatusOK)
	if !strings.Contains(filtered.Body.String(), "Nenhum relato") {
		t.Fatal("status filter still shows the updated report")
	}
}

func TestSupportInboxDisabledWithoutSupportStore(t *testing.T) {
	h := newTestHandler(t, &fakeStore{})
	if h.supportEnabled() {
		t.Fatal("support enabled without the optional interface")
	}
	cookie, _ := signIn(t, h)
	expect(t, request(h, http.MethodGet, "/support", nil, cookie, ""), http.StatusNotFound)
	panel := request(h, http.MethodGet, "/offers", nil, cookie, "")
	if strings.Contains(panel.Body.String(), `href="/support"`) {
		t.Fatal("support appears in navigation without the optional interface")
	}
}

func TestSupportInboxPrivateHTTPOptInKeepsOriginAndCSRF(t *testing.T) {
	s := newSupportTestStore(t)
	h, err := New(Config{PrivateHTTP: true}, s)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.db.SaveSupport(t.Context(), "bot", "chat", "event", "private report")
	if err != nil {
		t.Fatal(err)
	}
	const origin = "http://localhost:8081"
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
	page := send(http.MethodGet, fmt.Sprintf("/support/detail?id=%d", id), nil, nil, "")
	expect(t, page, http.StatusOK)
	if len(page.Result().Cookies()) != 1 || !strings.Contains(page.Body.String(), "private report") || strings.Contains(page.Body.String(), `action="/logout"`) {
		t.Fatal("unexpected private-mode support detail")
	}
	cookie := page.Result().Cookies()[0]
	csrf := field(t, page, "csrf")
	form := url.Values{"csrf": {csrf}, "id": {strconv.FormatInt(id, 10)}, "expected": {"new"}, "status": {"resolved"}}
	const update = "/support/status"
	expect(t, send(http.MethodPost, update, form, cookie, ""), http.StatusForbidden)
	expect(t, send(http.MethodPost, update, form, cookie, "http://other.example.test"), http.StatusForbidden)
	expect(t, send(http.MethodPost, update, form, nil, origin), http.StatusUnauthorized)
	form.Del("csrf")
	expect(t, send(http.MethodPost, update, form, cookie, origin), http.StatusForbidden)
	form.Set("csrf", csrf)
	expect(t, send(http.MethodPost, update, form, cookie, origin), http.StatusSeeOther)
}
