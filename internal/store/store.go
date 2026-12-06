// Package store persists the bot's jobs, credit ledger, and simulated commerce.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

var (
	ErrNotFound        = errors.New("store: not found")
	ErrConflict        = errors.New("store: conflicting state")
	ErrInvalid         = errors.New("store: invalid input")
	ErrStaleOffer      = errors.New("store: stale or unavailable offer")
	ErrSalesPaused     = errors.New("store: sales paused")
	ErrPaymentMismatch = errors.New("store: payment does not match order")
)

type Store struct{ db *sql.DB }

// Open opens a local database file. It does not recover jobs automatically: the
// owner calls Recover before accepting events or starting workers.
func Open(ctx context.Context, path string) (*Store, error) {
	if path == "" || path == ":memory:" {
		return nil, ErrInvalid
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: abs, RawQuery: "_busy_timeout=2500&_foreign_keys=on&_journal_mode=WAL&_synchronous=FULL&_txlock=immediate"}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("store migration: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) write(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func nowMillis() int64 { return time.Now().UnixMilli() }
func decodeTime(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

type scanner interface{ Scan(...any) error }

func (s *Store) migrate(ctx context.Context) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
			return err
		}
		migrations := []string{schemaV1, schemaV2, brandingSchema, catalogSchema, framingSchema, mediaDiagnosticSchema}
		if version < 0 || version > len(migrations) {
			return fmt.Errorf("unsupported schema version %d", version)
		}
		for ; version < len(migrations); version++ {
			if _, err := tx.ExecContext(ctx, migrations[version]); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version=%d`, version+1)); err != nil {
				return err
			}
		}
		return pruneMediaDiagnostics(ctx, tx, time.Now().Add(-MediaDiagnosticRetention).UnixMilli())
	})
}

const schemaV1 = `
CREATE TABLE users (
 id INTEGER PRIMARY KEY, bot TEXT NOT NULL, chat TEXT NOT NULL,
 last_claim INTEGER NOT NULL DEFAULT 0, UNIQUE(bot,chat)
);
CREATE TABLE inbound (
 user_id INTEGER NOT NULL REFERENCES users(id), message_id TEXT NOT NULL, at INTEGER NOT NULL,
 PRIMARY KEY(user_id,message_id)
);
CREATE INDEX inbound_at ON inbound(at,user_id);
CREATE TABLE jobs (
 id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id), message_id TEXT NOT NULL,
 input_ref TEXT NOT NULL DEFAULT '', output_ref TEXT NOT NULL DEFAULT '', reason TEXT NOT NULL DEFAULT '',
 state TEXT NOT NULL CHECK(state IN ('queued','processing','sending','delivered','failed','uncertain','rejected','expired')),
 credit TEXT CHECK(credit IN ('free','paid')), attempt INTEGER NOT NULL DEFAULT 0,
 reserved_bytes INTEGER NOT NULL DEFAULT 0 CHECK(reserved_bytes>=0),
 created_at INTEGER NOT NULL, claimed_at INTEGER NOT NULL DEFAULT 0,
 updated_at INTEGER NOT NULL, uncertain_at INTEGER NOT NULL DEFAULT 0,
 delay_notice_at INTEGER NOT NULL DEFAULT 0,
 UNIQUE(user_id,message_id)
);
CREATE UNIQUE INDEX one_active_job_per_user ON jobs(user_id) WHERE state IN ('processing','sending');
CREATE INDEX jobs_queue ON jobs(user_id,id) WHERE state='queued';
CREATE INDEX jobs_updated_at ON jobs(updated_at);
CREATE TABLE offers (
 id TEXT PRIMARY KEY, current_version INTEGER NOT NULL
);
CREATE TABLE offer_versions (
 offer_id TEXT NOT NULL REFERENCES offers(id), version INTEGER NOT NULL CHECK(version>0),
 name TEXT NOT NULL, price_cents INTEGER NOT NULL CHECK(price_cents>0), credits INTEGER NOT NULL CHECK(credits>0),
 position INTEGER NOT NULL CHECK(position>=0), active INTEGER NOT NULL CHECK(active IN (0,1)),
 actor TEXT NOT NULL, created_at INTEGER NOT NULL, PRIMARY KEY (offer_id, version)
);
CREATE TABLE settings (name TEXT PRIMARY KEY, value INTEGER NOT NULL);
INSERT INTO settings VALUES ('sales_paused',0), ('claim_sequence',0);
CREATE TABLE orders (
 id TEXT PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id),
 offer_id TEXT NOT NULL, offer_version INTEGER NOT NULL,
 offer_name TEXT NOT NULL, credits INTEGER NOT NULL CHECK(credits>0),
 price_cents INTEGER NOT NULL CHECK(price_cents>0), currency TEXT NOT NULL CHECK(currency='BRL'),
 provider TEXT NOT NULL, provider_ref TEXT,
 state TEXT NOT NULL CHECK(state IN ('pending','expired','paid','refunded')),
 created_at INTEGER NOT NULL, paid_at INTEGER NOT NULL DEFAULT 0, refunded_at INTEGER NOT NULL DEFAULT 0,
 FOREIGN KEY(offer_id,offer_version) REFERENCES offer_versions(offer_id,version),
 UNIQUE(provider,provider_ref)
);
CREATE INDEX orders_paid_at ON orders(paid_at);
CREATE INDEX orders_pending ON orders(created_at,id) WHERE state='pending';
CREATE TABLE credit_events (
 operation TEXT PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id),
 credit TEXT NOT NULL CHECK(credit IN ('free','paid')),
 kind TEXT NOT NULL CHECK(kind IN ('grant','reserve','consume','release','adjust')),
 delta INTEGER NOT NULL, at INTEGER NOT NULL,
 job_id INTEGER REFERENCES jobs(id), order_id TEXT REFERENCES orders(id),
 CHECK((kind='grant' AND delta>0) OR (kind='reserve' AND delta=-1) OR
       (kind='consume' AND delta=0) OR (kind='release' AND delta=1) OR kind='adjust')
);
CREATE INDEX credit_user ON credit_events(user_id,credit);
CREATE UNIQUE INDEX credit_job_reserve ON credit_events(job_id) WHERE kind='reserve';
CREATE UNIQUE INDEX credit_job_terminal ON credit_events(job_id) WHERE kind IN ('consume','release');
CREATE UNIQUE INDEX credit_order_grant ON credit_events(order_id) WHERE kind='grant';
CREATE UNIQUE INDEX credit_free_grant ON credit_events(user_id) WHERE kind='grant' AND credit='free';
CREATE TRIGGER credit_events_no_update BEFORE UPDATE ON credit_events BEGIN SELECT RAISE(ABORT,'immutable credit ledger'); END;
CREATE TRIGGER credit_events_no_delete BEFORE DELETE ON credit_events BEGIN SELECT RAISE(ABORT,'immutable credit ledger'); END;
CREATE TABLE stage_metrics (
 job_id INTEGER NOT NULL REFERENCES jobs(id), attempt INTEGER NOT NULL CHECK(attempt>0),
 stage TEXT NOT NULL, profile TEXT NOT NULL, outcome TEXT NOT NULL,
 wall_ns INTEGER NOT NULL, cpu_ns INTEGER, peak_bytes INTEGER,
 input_bytes INTEGER NOT NULL, output_bytes INTEGER NOT NULL, output_ns INTEGER NOT NULL,
 at INTEGER NOT NULL, PRIMARY KEY(job_id,attempt,stage)
);
CREATE INDEX stage_metrics_at ON stage_metrics(at);
`

const schemaV2 = `
CREATE TABLE sales_audit (
 id INTEGER PRIMARY KEY, before_paused INTEGER NOT NULL CHECK(before_paused IN (0,1)),
 after_paused INTEGER NOT NULL CHECK(after_paused IN (0,1)), actor TEXT NOT NULL, at INTEGER NOT NULL
);
CREATE INDEX jobs_user_recent ON jobs(user_id,id DESC);
CREATE INDEX jobs_delay_candidate ON jobs(created_at,id) WHERE delay_notice_at=0 AND state IN ('queued','processing');
`

func ensureIdentity(ctx context.Context, tx *sql.Tx, bot, chat string) (int64, error) {
	var id int64
	if bot == "" || chat == "" {
		return 0, ErrInvalid
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO users(bot,chat) VALUES(?,?) ON CONFLICT(bot,chat) DO NOTHING`, bot, chat); err != nil {
		return 0, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE bot=? AND chat=?`, bot, chat).Scan(&id); err != nil {
		return 0, err
	}
	return id, nil
}

func ensureUser(ctx context.Context, tx *sql.Tx, bot, chat string) (int64, error) {
	id, err := ensureIdentity(ctx, tx, bot, chat)
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO credit_events(operation,user_id,credit,kind,delta,at)
	 VALUES(?,?,'free','grant',2,?) ON CONFLICT(operation) DO NOTHING`, fmt.Sprintf("initial:%d", id), id, nowMillis())
	return id, err
}

func recordInbound(ctx context.Context, tx *sql.Tx, user int64, message string, at int64) (bool, error) {
	if message == "" {
		return false, ErrInvalid
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO inbound VALUES(?,?,?) ON CONFLICT(user_id,message_id) DO NOTHING`, user, message, at)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n != 0, err
}

// RecordInbound records a private message already filtered by the adapter.
func (s *Store) RecordInbound(ctx context.Context, bot, chat, messageID string) (fresh bool, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		uid, err := ensureUser(ctx, tx, bot, chat)
		if err != nil {
			return err
		}
		fresh, err = recordInbound(ctx, tx, uid, messageID, nowMillis())
		return err
	})
	return
}

// Balance keeps Paid as the legacy aggregate of all non-free credits. Manual
// is the subset of Paid originating in owner-panel adjustments.
type Balance struct{ Free, Paid, Manual int }

func balance(ctx context.Context, tx *sql.Tx, uid int64) (Balance, error) {
	b, _, err := catalogBalances(ctx, tx, uid)
	return Balance{Free: int(b.Free), Paid: int(b.Purchased + b.Manual), Manual: int(b.Manual)}, err
}

func (s *Store) Balance(ctx context.Context, bot, chat string) (b Balance, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		uid, err := ensureUser(ctx, tx, bot, chat)
		if err != nil {
			return err
		}
		b, err = balance(ctx, tx, uid)
		return err
	})
	return
}
