package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Brook-sys/stickerMoney/internal/store"
)

func TestPrivatePanelMediaDiagnostics(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "diagnostics.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	job, _, err := db.Admit(ctx, store.Admission{Bot: "test-bot", Chat: "123456@s.whatsapp.net", MessageID: "private-message", InputRef: "private-input-path"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Claim(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	rows := []store.MediaDiagnostic{
		{Stage: "probe", Code: "recent_probe_warning", Severity: "warning", At: now.Add(-2 * time.Minute), Detail: `{"width":512,"video_codec":"h264"}`},
		{Stage: "probe", Code: "probe_error_only", Severity: "error", At: now.Add(-2 * time.Minute)},
		{Stage: "convert", Code: "convert_warning_only", Severity: "warning", At: now.Add(-2 * time.Minute)},
		{Stage: "probe", Code: "old_probe_warning", Severity: "warning", At: now.Add(-10 * 24 * time.Hour)},
	}
	for _, row := range rows {
		row.JobID, row.Attempt = job.ID, 1
		if err := db.RecordMediaDiagnostic(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	p := panelStore{db: db}
	h, err := makePanel(settings{adminPrivate: true}, p)
	if err != nil {
		t.Fatal(err)
	}
	get := func(url string, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, url, nil))
		if w.Code != want {
			t.Fatalf("GET %s: %d, want %d", url, w.Code, want)
		}
		return w
	}
	w := get("http://localhost/diagnostics?period=7&stage=probe&severity=warning", http.StatusOK)
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("private diagnostic response must not be cached")
	}
	body := w.Body.String()
	for _, visible := range []string{"recent_probe_warning", "h264", "Diagnósticos de mídia", `href="/diagnostics"`} {
		if !strings.Contains(body, visible) {
			t.Errorf("missing %q", visible)
		}
	}
	for _, hidden := range []string{"probe_error_only", "convert_warning_only", "old_probe_warning", "test-bot", "123456@s.whatsapp.net", "private-message", "private-input-path"} {
		if strings.Contains(body, hidden) {
			t.Errorf("rendered %q", hidden)
		}
	}
	if b := get("http://localhost/diagnostics?period=30", http.StatusOK).Body.String(); !strings.Contains(b, "old_probe_warning") {
		t.Fatal("30-day window omitted the older diagnostic")
	}
	if b := get("http://localhost/diagnostics?stage=upload", http.StatusOK).Body.String(); !strings.Contains(b, "Nenhum diagnóstico encontrado") {
		t.Fatal("empty state missing")
	}
	for _, query := range []string{"period=31", "stage=bad%40jid", "stage=a&stage=b", "severity=debug", "stage=%ff"} {
		get("http://localhost/diagnostics?"+query, http.StatusBadRequest)
	}
	get("http://public.example/diagnostics", http.StatusMisdirectedRequest)
	for i := range 200 {
		d := store.MediaDiagnostic{JobID: job.ID, Attempt: 1, Stage: "probe", Code: fmt.Sprintf("filler_%03d", i), Severity: "warning", At: now.Add(-time.Minute)}
		if err := db.RecordMediaDiagnostic(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	b := get("http://localhost/diagnostics?period=7&stage=probe&severity=warning", http.StatusOK).Body.String()
	if !strings.Contains(b, "Exibindo os 200 diagnósticos mais recentes") || !strings.Contains(b, "filler_199") || strings.Contains(b, "recent_probe_warning") {
		t.Fatal("expected only the newest 200 matching rows with a truncation notice")
	}

	h, err = makePanel(settings{adminOrigin: "https://admin.example", adminPassword: "testing-only-password"}, p)
	if err != nil {
		t.Fatal(err)
	}
	w = get("https://admin.example/diagnostics", http.StatusSeeOther)
	if w.Header().Get("Location") != "/login" || strings.Contains(w.Body.String(), "recent_probe_warning") {
		t.Fatal("diagnostics exposed without HTTPS-mode login")
	}
}
