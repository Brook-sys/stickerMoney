package admin

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type activityTestStore struct {
	fakeStore
	days   []ActivityDay
	err    error
	window Window
	calls  int
}

func (s *activityTestStore) DailyActivity(_ context.Context, w Window) ([]ActivityDay, error) {
	s.calls++
	s.window = w
	return s.days, s.err
}

func TestMetricsDailyCharts(t *testing.T) {
	loc := time.FixedZone("TEST", -3*3600)
	now := time.Date(2026, 3, 5, 15, 0, 0, 0, loc)
	start := time.Date(2026, 2, 27, 0, 0, 0, 0, loc)
	s := &activityTestStore{days: make([]ActivityDay, 7)}
	for i := range s.days {
		s.days[i].Start = start.AddDate(0, 0, i)
	}
	s.days[0].Purchases, s.days[1].Purchases, s.days[2].FreeDeliveries = 1, 2, 5
	h, err := New(Config{Origin: testOrigin, Username: "operator", Password: testPassword, SessionTTL: time.Minute, Location: loc}, s)
	if err != nil {
		t.Fatal(err)
	}
	h.now = func() time.Time { return now }
	expect(t, request(h, "GET", "/metrics?period=7", nil, nil, ""), 303)
	if s.calls != 0 {
		t.Fatal("unauthenticated chart queried store")
	}
	cookie, _ := signIn(t, h)
	w := request(h, "GET", "/metrics?period=7&profile=v1&min_duration=1,5", nil, cookie, "")
	expect(t, w, 200)
	if s.calls != 1 || !s.window.Start.Equal(start) || !s.window.End.Equal(now) || s.query.Profile != "v1" {
		t.Fatalf("chart calls = %d, window = %+v; telemetry filters = %+v", s.calls, s.window, s.query)
	}
	body := w.Body.String()
	for _, text := range []string{"Atividade por dia", "Maior contagem diária: 2", "27/02", "05/03", `style="width:50%"`, `style="width:0%"`, `class="metrics-bar-count">0`, `href="/metrics?period=7"`, `value="1.5"`, "Sem dados", "Nenhuma tentativa corresponde"} {
		if !strings.Contains(body, text) {
			t.Errorf("missing output %q", text)
		}
	}
	if w.Header().Get("Cache-Control") != "no-store" || strings.Contains(body, "<script") {
		t.Fatal("metrics must remain private and script-free")
	}

	s.days = []ActivityDay{{Start: start}}
	w = request(h, "GET", "/metrics?period=7", nil, cookie, "")
	expect(t, w, 200)
	if !strings.Contains(w.Body.String(), "Nenhuma compra confirmada ou entrega registrada") {
		t.Error("missing empty chart state")
	}
	s.err = errors.New("private connection diagnostics")
	s.telemetry.Truncated = true
	w = request(h, "GET", "/metrics?period=7", nil, cookie, "")
	expect(t, w, 200)
	if !strings.Contains(w.Body.String(), "Não foi possível consultar a atividade diária agora.") || strings.Contains(w.Body.String(), "private connection diagnostics") {
		t.Error("chart failure must show only a generic message")
	}
	if !strings.Contains(w.Body.String(), "Nenhuma correspondência na amostra parcial") {
		t.Error("missing incomplete empty telemetry state")
	}
}
