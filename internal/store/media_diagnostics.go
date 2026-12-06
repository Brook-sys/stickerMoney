package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

const (
	MediaDiagnosticRetention = 30 * 24 * time.Hour
	MediaDiagnosticTokenMax  = 64
)

const mediaDiagnosticSchema = `
CREATE TABLE media_diagnostics (
 job_id INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
 attempt INTEGER NOT NULL CHECK(attempt>0),
 stage TEXT NOT NULL, code TEXT NOT NULL,
 severity TEXT NOT NULL CHECK(severity IN ('info','warning','error')),
 detail TEXT NOT NULL,
 at INTEGER NOT NULL,
 PRIMARY KEY(job_id,attempt,stage,code)
);
CREATE INDEX media_diagnostics_at ON media_diagnostics(at DESC,job_id DESC,attempt DESC,stage,code);
`

// MediaDiagnostic contains only technical metadata, never content, external
// identifiers, paths, tool output or raw errors. Stage and Code must be
// constants owned by the caller (not values derived from media or users).
// Detail is empty or a JSON object of up to 512 input bytes. Its only allowed
// keys are width/height (0–65535), duration_ms/audio_ms (0–86400000),
// input_bytes/output_bytes/webp_bytes/opus_bytes (0–1073741824),
// rotation_degrees (-360–360), exit_code (-1–255), channels (0–256),
// sample_rate (0–768000), stream_count (0–65535), container, video_codec,
// and audio_codec. The last three must come from FFmpeg's registered
// format_name/codec_name identifiers, never media tags or arbitrary strings.
// Codec names are single 1–64 byte lowercase ASCII tokens (letters, digits,
// underscores, hyphens; starting with a letter or digit). Container allows
// comma-separated tokens (at most 128 bytes total). Other values are integers.
type MediaDiagnostic struct {
	JobID                 int64
	Attempt               int
	Stage, Code, Severity string
	Detail                string
	At                    time.Time
}

// ValidMediaDiagnosticToken accepts 1–64 ASCII characters: a lowercase letter
// followed by lowercase letters, digits, underscores or hyphens.
func ValidMediaDiagnosticToken(token string) bool {
	return len(token) > 0 && token[0] >= 'a' && token[0] <= 'z' && validDiagnosticToken(token)
}

func validDiagnosticToken(token string) bool {
	if len(token) == 0 || len(token) > MediaDiagnosticTokenMax ||
		!(token[0] >= 'a' && token[0] <= 'z' || token[0] >= '0' && token[0] <= '9') {
		return false
	}
	for _, c := range token[1:] {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func ValidMediaDiagnosticSeverity(severity string) bool {
	return severity == "info" || severity == "warning" || severity == "error"
}

func validDiagnosticMediaName(name string, container bool) bool {
	if !container {
		return validDiagnosticToken(name)
	}
	if len(name) > 128 {
		return false
	}
	for _, token := range strings.Split(name, ",") {
		if !validDiagnosticToken(token) {
			return false
		}
	}
	return true
}

// Serialize only the approved fields, never the caller-supplied JSON text.
func canonicalDiagnosticDetail(detail string) (string, error) {
	if detail == "" {
		return "", nil
	}
	var raw map[string]json.RawMessage
	if len(detail) > 512 || json.Unmarshal([]byte(detail), &raw) != nil || raw == nil {
		return "", ErrInvalid
	}
	fields := make(map[string]any, len(raw))
	for key, value := range raw {
		var lo, hi int64
		switch key {
		case "container", "video_codec", "audio_codec":
			var name string
			if json.Unmarshal(value, &name) != nil || !validDiagnosticMediaName(name, key == "container") {
				return "", ErrInvalid
			}
			fields[key] = name
			continue
		case "width", "height", "stream_count":
			hi = 65535
		case "duration_ms", "audio_ms":
			hi = 86400000
		case "input_bytes", "output_bytes", "webp_bytes", "opus_bytes":
			hi = 1 << 30
		case "rotation_degrees":
			lo, hi = -360, 360
		case "exit_code":
			lo, hi = -1, 255
		case "channels":
			hi = 256
		case "sample_rate":
			hi = 768000
		default:
			return "", ErrInvalid
		}
		n, err := strconv.ParseInt(string(value), 10, 64)
		if err != nil || n < lo || n > hi {
			return "", ErrInvalid
		}
		fields[key] = n
	}
	safe, err := json.Marshal(fields)
	return string(safe), err
}

// RecordMediaDiagnostic retains the first event per (job, attempt, stage,
// code), including for retries after a job advances to a later attempt. At is
// stored with millisecond precision; zero uses the current time. Events older
// than retention are ignored; future timestamps are invalid.
func (s *Store) RecordMediaDiagnostic(ctx context.Context, d MediaDiagnostic) error {
	if d.JobID <= 0 || d.Attempt <= 0 || !ValidMediaDiagnosticToken(d.Stage) || !ValidMediaDiagnosticToken(d.Code) || !ValidMediaDiagnosticSeverity(d.Severity) {
		return ErrInvalid
	}
	detail, err := canonicalDiagnosticDetail(d.Detail)
	if err != nil {
		return err
	}
	now := time.Now()
	at := now.UnixMilli()
	if !d.At.IsZero() {
		at = d.At.UnixMilli()
	}
	if at > now.UnixMilli() {
		return ErrInvalid
	}
	before := now.Add(-MediaDiagnosticRetention).UnixMilli()
	return s.write(ctx, func(tx *sql.Tx) error {
		var attempts int
		if err := tx.QueryRowContext(ctx, `SELECT attempt FROM jobs WHERE id=?`, d.JobID).Scan(&attempts); err != nil {
			return notFound(err)
		}
		if d.Attempt > attempts {
			return ErrConflict
		}
		if err := pruneMediaDiagnostics(ctx, tx, before); err != nil || at < before {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO media_diagnostics(job_id,attempt,stage,code,severity,detail,at)
		 VALUES(?,?,?,?,?,?,?) ON CONFLICT(job_id,attempt,stage,code) DO NOTHING`, d.JobID, d.Attempt, d.Stage, d.Code, d.Severity, detail, at)
		return err
	})
}

func pruneMediaDiagnostics(ctx context.Context, tx *sql.Tx, before int64) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM media_diagnostics WHERE at<?`, before)
	return err
}

type MediaDiagnosticQuery struct {
	From, To              time.Time
	Stage, Severity, Code string // Empty filters match all values.
	Limit                 int    // 1–1000
}

// ListMediaDiagnostics returns newest first in [From, To), restricted to
// retention even if the database has not had a recent diagnostic write.
func (s *Store) ListMediaDiagnostics(ctx context.Context, q MediaDiagnosticQuery) ([]MediaDiagnostic, error) {
	if q.From.IsZero() || q.To.IsZero() || q.To.Before(q.From) || q.Limit < 1 || q.Limit > 1000 ||
		(q.Stage != "" && !ValidMediaDiagnosticToken(q.Stage)) || (q.Severity != "" && !ValidMediaDiagnosticSeverity(q.Severity)) ||
		(q.Code != "" && !ValidMediaDiagnosticToken(q.Code)) {
		return nil, ErrInvalid
	}
	query := `SELECT job_id,attempt,stage,code,severity,detail,at FROM media_diagnostics WHERE at>=? AND at<?`
	args := []any{max(q.From.UnixMilli(), time.Now().Add(-MediaDiagnosticRetention).UnixMilli()), q.To.UnixMilli()}
	if q.Stage != "" {
		query += ` AND stage=?`
		args = append(args, q.Stage)
	}
	if q.Severity != "" {
		query += ` AND severity=?`
		args = append(args, q.Severity)
	}
	if q.Code != "" {
		query += ` AND code=?`
		args = append(args, q.Code)
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY at DESC,job_id DESC,attempt DESC,stage,code LIMIT ?`, append(args, q.Limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MediaDiagnostic
	for rows.Next() {
		var d MediaDiagnostic
		var at int64
		if err := rows.Scan(&d.JobID, &d.Attempt, &d.Stage, &d.Code, &d.Severity, &d.Detail, &at); err != nil {
			return nil, err
		}
		d.At = decodeTime(at)
		out = append(out, d)
	}
	return out, rows.Err()
}
