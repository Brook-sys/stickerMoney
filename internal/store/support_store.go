package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxSupportTextRunes = 2000
	MaxSupportPageSize  = 100
	supportSummaryRunes = 160
	supportRateLimit    = 5
	supportRateWindow   = time.Hour
)

// ErrSupportRateLimited means a new report would exceed the per-chat limit.
var ErrSupportRateLimited = errors.New("store: support report rate limit reached")

type SupportStatus string

const (
	SupportNew      SupportStatus = "new"
	SupportInReview SupportStatus = "in_review"
	SupportResolved SupportStatus = "resolved"
)

func (s SupportStatus) Valid() bool {
	return s == SupportNew || s == SupportInReview || s == SupportResolved
}

// SupportSummary omits source identifiers and includes only an excerpt.
type SupportSummary struct {
	Protocol  int64
	CreatedAt time.Time
	Status    SupportStatus
	Excerpt   string
}

// SupportReport omits source identifiers; those are stored only for linking,
// rate limiting and deduplication, not returned to the admin inbox.
type SupportReport struct {
	Protocol  int64
	CreatedAt time.Time
	Status    SupportStatus
	Text      string
}

const supportSchema = `
CREATE TABLE IF NOT EXISTS support_reports (
 protocol INTEGER PRIMARY KEY AUTOINCREMENT,
 bot TEXT NOT NULL, chat TEXT NOT NULL, message_id TEXT NOT NULL,
 report TEXT NOT NULL CHECK(length(report) BETWEEN 1 AND 2000),
 status TEXT NOT NULL DEFAULT 'new' CHECK(status IN ('new','in_review','resolved')),
 created_at INTEGER NOT NULL,
 UNIQUE(bot,chat,message_id)
);
CREATE INDEX IF NOT EXISTS support_reports_status_protocol ON support_reports(status,protocol DESC);
CREATE INDEX IF NOT EXISTS support_reports_source_time ON support_reports(bot,chat,created_at);
`

// EnsureSupportSchema installs the support inbox before its writers or readers
// start. It is safe to call again when opening an existing database.
func (s *Store) EnsureSupportSchema(ctx context.Context) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, supportSchema)
		return err
	})
}

// SaveSupport returns the existing protocol if the source message was already
// saved, without altering the original report. It returns a protocol only after
// the transaction commits. Reports do not use the credit ledger.
func (s *Store) SaveSupport(ctx context.Context, bot, chat, messageID, text string) (int64, error) {
	for _, part := range []string{bot, chat, messageID} {
		if len(part) > 256 || strings.TrimSpace(part) == "" || !utf8.ValidString(part) || strings.ContainsRune(part, 0) {
			return 0, ErrInvalid
		}
	}
	var protocol int64
	err := s.write(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT protocol FROM support_reports WHERE bot=? AND chat=? AND message_id=?`, bot, chat, messageID).Scan(&protocol)
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if len(text) > MaxSupportTextRunes*utf8.UTFMax || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
			return ErrInvalid
		}
		text = strings.TrimSpace(text)
		if text == "" || utf8.RuneCountInString(text) > MaxSupportTextRunes {
			return ErrInvalid
		}
		now := nowMillis()
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (
			SELECT 1 FROM support_reports WHERE bot=? AND chat=? AND created_at>? LIMIT ?
		)`, bot, chat, now-supportRateWindow.Milliseconds(), supportRateLimit).Scan(&count); err != nil {
			return err
		}
		if count >= supportRateLimit {
			return ErrSupportRateLimited
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO support_reports(bot,chat,message_id,report,created_at) VALUES(?,?,?,?,?)`, bot, chat, messageID, text, now)
		if err != nil {
			return err
		}
		protocol, err = result.LastInsertId()
		return err
	})
	if err != nil {
		return 0, err
	}
	return protocol, nil
}

// ListSupport returns newest protocols first. Empty status matches all reports;
// use the last protocol of a page as before to fetch the next page (0 starts).
func (s *Store) ListSupport(ctx context.Context, status SupportStatus, before int64, limit int) ([]SupportSummary, error) {
	if (status != "" && !status.Valid()) || before < 0 || limit < 1 || limit > MaxSupportPageSize {
		return nil, ErrInvalid
	}
	query := `SELECT protocol,created_at,status,substr(report,1,?),length(report)>? FROM support_reports WHERE protocol>0`
	args := []any{supportSummaryRunes, supportSummaryRunes}
	if before > 0 {
		query += ` AND protocol<?`
		args = append(args, before)
	}
	if status != "" {
		query += ` AND status=?`
		args = append(args, status)
	}
	query += ` ORDER BY protocol DESC LIMIT ?`
	rows, err := s.db.QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SupportSummary, 0, limit)
	for rows.Next() {
		var item SupportSummary
		var at int64
		var truncated bool
		if err := rows.Scan(&item.Protocol, &at, &item.Status, &item.Excerpt, &truncated); err != nil {
			return nil, err
		}
		item.CreatedAt = decodeTime(at)
		item.Excerpt = strings.Join(strings.Fields(item.Excerpt), " ")
		if truncated {
			item.Excerpt += "…"
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) GetSupport(ctx context.Context, protocol int64) (SupportReport, error) {
	if protocol < 1 {
		return SupportReport{}, ErrInvalid
	}
	item := SupportReport{Protocol: protocol}
	var at int64
	if err := s.db.QueryRowContext(ctx, `SELECT created_at,status,report FROM support_reports WHERE protocol=?`, protocol).Scan(&at, &item.Status, &item.Text); err != nil {
		return SupportReport{}, notFound(err)
	}
	item.CreatedAt = decodeTime(at)
	return item, nil
}

// UpdateSupportStatus rejects a stale status form instead of overwriting a
// newer status. All three statuses may be selected, including reopening.
func (s *Store) UpdateSupportStatus(ctx context.Context, protocol int64, expected, status SupportStatus) error {
	if protocol < 1 || !expected.Valid() || !status.Valid() {
		return ErrInvalid
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE support_reports SET status=? WHERE protocol=? AND status=?`, status, protocol, expected)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil || n > 0 {
			return err
		}
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM support_reports WHERE protocol=?`, protocol).Scan(&exists); err != nil {
			return notFound(err)
		}
		return ErrConflict
	})
}
