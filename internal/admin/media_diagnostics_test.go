package admin

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Brook-sys/stickerMoney/internal/store"
)

type diagnosticsPanelStore struct {
	fakeStore
	calls int
	query store.MediaDiagnosticQuery
}

func (s *diagnosticsPanelStore) ListMediaDiagnostics(_ context.Context, q store.MediaDiagnosticQuery) ([]store.MediaDiagnostic, error) {
	s.calls++
	s.query = q
	return []store.MediaDiagnostic{{JobID: 903, Attempt: 1, Stage: "opus", Code: "decoder_unsupported", Severity: "error", At: q.To.Add(-time.Second), Detail: `{"audio_codec":"aac"}`}}, nil
}

func TestMediaDiagnosticsPanelAuthAndFilters(t *testing.T) {
	loc := time.FixedZone("TEST", -3*3600)
	now := time.Date(2026, 3, 5, 15, 0, 0, 0, loc)
	s := &diagnosticsPanelStore{}
	h, err := New(Config{Origin: testOrigin, Username: "operator", Password: testPassword, SessionTTL: time.Minute, Location: loc}, s)
	if err != nil {
		t.Fatal(err)
	}
	h.now = func() time.Time { return now }
	route := "/diagnostics?period=7&stage=opus&severity=error&code=decoder_unsupported"
	expect(t, request(h, "GET", route, nil, nil, ""), 303)
	if s.calls != 0 {
		t.Fatal("unauthenticated query")
	}
	cookie, _ := signIn(t, h)
	w := request(h, "GET", route, nil, cookie, "")
	expect(t, w, 200)
	if s.calls != 1 || s.query.Stage != "opus" || s.query.Code != "decoder_unsupported" || s.query.Severity != "error" || !s.query.To.Equal(now) || !s.query.From.Equal(time.Date(2026, 2, 27, 0, 0, 0, 0, loc)) {
		t.Fatalf("unexpected filters: %+v", s.query)
	}
	if w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), "decoder_unsupported") || !strings.Contains(w.Body.String(), "audio_codec") {
		t.Fatal("catalog entry missing or response cacheable")
	}
	expect(t, request(h, "GET", "/diagnostics?severity=unknown", nil, cookie, ""), 400)
	if s.calls != 1 {
		t.Fatal("invalid filter queried store")
	}
}
