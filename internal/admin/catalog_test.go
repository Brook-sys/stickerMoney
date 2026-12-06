package admin

import (
	"context"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Brook-sys/stickerMoney/internal/store"
)

type catalogTestStore struct {
	*fakeStore
	CatalogStore
	photo []byte
	media string
	loads int
}

func (s *catalogTestStore) CatalogPhoto(context.Context, int64) ([]byte, string, error) {
	s.loads++
	return s.photo, s.media, nil
}

func catalogFixture(t *testing.T, enableWrites bool) (*Handler, *catalogTestStore, *store.Store) {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.TrackInbound(t.Context(), store.InboundObservation{Bot: "bot", Chat: "opaque@lid", MessageID: "1", DisplayName: "<script> Ana", Phone: "+5511987654321"})
	if err != nil {
		t.Fatal(err)
	}
	s := &catalogTestStore{fakeStore: &fakeStore{}, CatalogStore: db, photo: []byte{0xff, 0xd8, 0xff, 0x00}, media: "image/jpeg"}
	h, err := New(Config{Origin: testOrigin, Username: "operator", Password: testPassword, SessionTTL: time.Minute, EnableCreditWrites: enableWrites}, s)
	if err != nil {
		t.Fatal(err)
	}
	return h, s, db
}

func TestCatalogReadOnlyAndPhoto(t *testing.T) {
	h, s, _ := catalogFixture(t, false)
	expect(t, request(h, "GET", "/users", nil, nil, ""), 303)
	expect(t, request(h, "GET", "/users/photo?id=1", nil, nil, ""), 303)
	if s.loads != 0 {
		t.Fatal("unauthenticated photo lookup")
	}
	cookie, csrf := signIn(t, h)
	list := request(h, "GET", "/users", nil, cookie, "")
	expect(t, list, 200)
	for _, want := range []string{"&lt;script&gt; Ana", "••••4321", "Não pagante", "Desde"} {
		if !strings.Contains(strings.ToLower(list.Body.String()), strings.ToLower(want)) {
			t.Errorf("list missing %q", want)
		}
	}
	if strings.Contains(list.Body.String(), "5511987654321") || strings.Contains(list.Body.String(), "opaque@lid") || strings.Contains(list.Body.String(), "/users/photo") {
		t.Fatal("list exposes identifiers or loads photos")
	}
	search := url.Values{"csrf": {csrf}, "search": {"5511987654321"}, "filter": {"nonpaying"}}
	expect(t, request(h, "POST", "/users/search", search, cookie, "https://other.example.test"), 403)
	searched := request(h, "POST", "/users/search", search, cookie, testOrigin)
	expect(t, searched, 200)
	if !strings.Contains(searched.Body.String(), "/users/detail?id=1") {
		t.Fatal("phone search did not find the row")
	}
	detail := request(h, "GET", "/users/detail?id=1", nil, cookie, "")
	expect(t, detail, 200)
	if !strings.Contains(detail.Body.String(), "5511987654321") || !strings.Contains(detail.Body.String(), "/users/photo?id=1") || !strings.Contains(detail.Body.String(), "somente leitura") || !strings.Contains(detail.Header().Get("Content-Security-Policy"), "img-src 'self'") {
		t.Fatal("detail missing private fields, photo, or read-only state")
	}
	photo := request(h, "GET", "/users/photo?id=1", nil, cookie, "")
	expect(t, photo, 200)
	if photo.Header().Get("Cache-Control") != "no-store" || photo.Header().Get("Content-Type") != "image/jpeg" || s.loads != 1 {
		t.Fatal("photo route did not use private bounded response")
	}
	s.photo = []byte("<svg onload=alert(1)>")
	expect(t, request(h, "GET", "/users/photo?id=1", nil, cookie, ""), 404)
	expect(t, request(h, "POST", "/users/credits/preview", url.Values{"csrf": {csrf}}, cookie, testOrigin), 403)
}

func TestCatalogCreditPreviewConflictAndReplay(t *testing.T) {
	h, _, db := catalogFixture(t, true)
	cookie, csrf := signIn(t, h)
	values := url.Values{"csrf": {csrf}, "id": {"1"}, "count": {"3"}, "action": {"add"}, "reason": {"<teste>"}}
	preview := request(h, http.MethodPost, "/users/credits/preview", values, cookie, testOrigin)
	expect(t, preview, 200)
	if !strings.Contains(preview.Body.String(), "Saldo após o ajuste") || !strings.Contains(preview.Body.String(), "&lt;teste&gt;") {
		t.Fatal("credit preview incomplete")
	}
	form := url.Values{"csrf": {csrf}, "preview": {field(t, preview, "preview")}}
	expect(t, request(h, "POST", "/confirm", form, cookie, "https://other.example.test"), 403)
	if _, _, err := db.Admit(t.Context(), store.Admission{Bot: "bot", Chat: "opaque@lid", MessageID: "video"}); err != nil {
		t.Fatal(err)
	}
	expect(t, request(h, "POST", "/confirm", form, cookie, testOrigin), 409)
	preview = request(h, "POST", "/users/credits/preview", values, cookie, testOrigin)
	expect(t, preview, 200)
	form.Set("preview", field(t, preview, "preview"))
	for range 2 {
		expect(t, request(h, "POST", "/confirm", form, cookie, testOrigin), 303)
	}
	d, err := db.GetCatalogUser(t.Context(), 1)
	if err != nil || d.Balance.Manual != 3 || len(d.Adjustments) != 1 || d.Reserved.Free != 1 {
		t.Fatalf("unexpected result: %+v %v", d, err)
	}
	values.Set("action", "remove")
	values.Set("count", "4")
	expect(t, request(h, "POST", "/users/credits/preview", values, cookie, testOrigin), 400)
}
