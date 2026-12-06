package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMediaDiagnosticsPersistenceFiltersAndRetention(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "db.sqlite")
	s := openTest(t, path)
	job := admitTest(t, s, "private-chat", "private-message")
	_, err := s.Claim(ctx)
	must(t, err)
	now := time.Now().UTC().Truncate(time.Millisecond)
	base := MediaDiagnostic{JobID: job.ID, Attempt: 1, Stage: "probe", Code: "first", Severity: "warning", Detail: ` { "width":512, "duration_ms":200 } `, At: now.Add(-time.Minute)}
	must(t, s.RecordMediaDiagnostic(ctx, base))
	d := base
	d.Severity, d.Detail = "error", `{"width":1}`
	must(t, s.RecordMediaDiagnostic(ctx, d))
	d.Code, d.Detail, d.At = "second", "", now.Add(-time.Second)
	must(t, s.RecordMediaDiagnostic(ctx, d))
	d.Stage = "convert"
	must(t, s.RecordMediaDiagnostic(ctx, d))

	// Simulate a row that expired while the store was idle.
	seedExpired := func(code string) {
		t.Helper()
		_, err := s.db.ExecContext(ctx, `INSERT INTO media_diagnostics VALUES(?,1,'probe',?,'info','',?)`, job.ID, code, now.Add(-MediaDiagnosticRetention-time.Hour).UnixMilli())
		must(t, err)
	}
	seedExpired("expired")
	q := MediaDiagnosticQuery{From: now.Add(-40 * 24 * time.Hour), To: now, Limit: 10}
	rows, err := s.ListMediaDiagnostics(ctx, q)
	must(t, err)
	if len(rows) != 3 || rows[2].Code != "first" {
		t.Fatalf("all retained results: %+v", rows)
	}
	d.Code, d.At = "backfill", now.Add(-MediaDiagnosticRetention-time.Hour)
	must(t, s.RecordMediaDiagnostic(ctx, d))
	var n int
	must(t, s.db.QueryRowContext(ctx, `SELECT count(*) FROM media_diagnostics`).Scan(&n))
	if n != 3 {
		t.Fatalf("physical retention after write: %d rows", n)
	}
	seedExpired("expired_again")
	must(t, s.Close())
	s = openTest(t, path)
	must(t, s.db.QueryRowContext(ctx, `SELECT count(*) FROM media_diagnostics`).Scan(&n))
	if n != 3 {
		t.Fatalf("physical retention after open: %d rows", n)
	}
	q.From, q.To, q.Stage = base.At, now.Add(-time.Second), "probe" // excludes second precisely
	rows, err = s.ListMediaDiagnostics(ctx, q)
	must(t, err)
	if len(rows) != 1 || rows[0].JobID != job.ID || rows[0].Attempt != 1 || rows[0].Code != "first" || rows[0].Severity != "warning" || rows[0].Detail != `{"duration_ms":200,"width":512}` || !rows[0].At.Equal(base.At) {
		t.Fatalf("filtered results: %+v", rows)
	}
	q.Stage, q.Severity, q.To, q.Limit = "probe", "", now, 1
	rows, err = s.ListMediaDiagnostics(ctx, q)
	must(t, err)
	if len(rows) != 1 || rows[0].Code != "second" {
		t.Fatalf("newest match: %+v", rows)
	}
}

func TestRecordMediaDiagnosticRejectsUnsafeFields(t *testing.T) {
	ctx := t.Context()
	s := openTest(t, filepath.Join(t.TempDir(), "db.sqlite"))
	job := admitTest(t, s, "chat", "message")
	_, err := s.Claim(ctx)
	must(t, err)
	base := MediaDiagnostic{JobID: job.ID, Attempt: 1, Stage: "probe", Code: "failure", Severity: "error"}
	for _, detail := range []string{
		"decoder said hello", `"token"`, `null`, `[]`, `{"jid":"1@s.whatsapp.net"}`,
		`{"width":"1"}`, `{"height":null}`, `{"width":90000}`, `{"width":1.5}`,
		`{"width":{"a":2}}`, `{"exit_code":1} {}`, strings.Repeat(" ", 512) + "{}",
		`{"audio_codec":"1@s.whatsapp.net"}`, `{"video_codec":"dir/name"}`,
		`{"container":"mov,,mp4"}`, `{"video_codec":"h264,avc"}`, `{"sample_rate":800000}`,
	} {
		d := base
		d.Detail = detail
		if err := s.RecordMediaDiagnostic(ctx, d); !errors.Is(err, ErrInvalid) {
			t.Errorf("unsafe detail %q returned %v", detail, err)
		}
	}
	for _, tc := range []struct {
		change func(*MediaDiagnostic)
		want   error
	}{
		{func(d *MediaDiagnostic) { d.JobID = 0 }, ErrInvalid},
		{func(d *MediaDiagnostic) { d.Attempt = 0 }, ErrInvalid},
		{func(d *MediaDiagnostic) { d.JobID++ }, ErrNotFound},
		{func(d *MediaDiagnostic) { d.Attempt++ }, ErrConflict},
		{func(d *MediaDiagnostic) { d.Stage = "1@s.whatsapp.net" }, ErrInvalid},
		{func(d *MediaDiagnostic) { d.Code = "x/path" }, ErrInvalid},
		{func(d *MediaDiagnostic) { d.Severity = "debug" }, ErrInvalid},
		{func(d *MediaDiagnostic) { d.At = time.Now().Add(time.Hour) }, ErrInvalid},
	} {
		d := base
		tc.change(&d)
		if err := s.RecordMediaDiagnostic(ctx, d); !errors.Is(err, tc.want) {
			t.Errorf("invalid event %+v returned %v, want %v", d, err, tc.want)
		}
	}
	var n int
	must(t, s.db.QueryRowContext(ctx, `SELECT count(*) FROM media_diagnostics`).Scan(&n))
	if n != 0 {
		t.Fatalf("invalid events persisted: %d", n)
	}
	must(t, s.RecordMediaDiagnostic(ctx, base))
	q := MediaDiagnosticQuery{From: time.Now().Add(-time.Minute), To: time.Now().Add(time.Minute), Limit: 1}
	rows, err := s.ListMediaDiagnostics(ctx, q)
	must(t, err)
	if len(rows) != 1 || rows[0].At.IsZero() || rows[0].Detail != "" {
		t.Fatalf("default fields: %+v", rows)
	}
	base.Code = "media_profile"
	base.Detail = `{"audio_codec":"aac","audio_ms":5500,"channels":2,"container":"mov,mp4,m4a,3gp,3g2,mj2","opus_bytes":5000,"sample_rate":48000,"stream_count":2,"video_codec":"h264","webp_bytes":70000}`
	must(t, s.RecordMediaDiagnostic(ctx, base))
	q.Limit = 2
	rows, err = s.ListMediaDiagnostics(ctx, q)
	must(t, err)
	for _, row := range rows {
		if row.Code == base.Code && row.Detail == base.Detail {
			return
		}
	}
	t.Fatalf("rich profile not persisted: %+v", rows)
}
