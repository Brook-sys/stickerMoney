package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const catalogSchema = `
INSERT INTO settings(name,value) VALUES('catalog_since',CAST(strftime('%s','now') AS INTEGER)*1000);
CREATE TABLE catalog_profiles (
 user_id INTEGER PRIMARY KEY REFERENCES users(id),
 display_name TEXT NOT NULL DEFAULT '', username TEXT NOT NULL DEFAULT '', phone TEXT NOT NULL DEFAULT '',
 folded_name TEXT NOT NULL DEFAULT '', folded_username TEXT NOT NULL DEFAULT '',
 messages INTEGER NOT NULL DEFAULT 0, last_seen INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE manual_job_credits (job_id INTEGER PRIMARY KEY REFERENCES jobs(id));
CREATE TABLE manual_credit_audit (
 operation TEXT PRIMARY KEY REFERENCES credit_events(operation),
 user_id INTEGER NOT NULL REFERENCES users(id), reason TEXT NOT NULL, delta INTEGER NOT NULL,
 before_balance INTEGER NOT NULL, after_balance INTEGER NOT NULL, at INTEGER NOT NULL,
 credit_revision INTEGER NOT NULL, source TEXT NOT NULL CHECK(source='owner_panel')
);
CREATE INDEX manual_credit_user ON manual_credit_audit(user_id,at DESC,operation);
CREATE INDEX catalog_orders_user ON orders(user_id,created_at DESC,id);
CREATE INDEX catalog_inbound_user_at ON inbound(user_id,at DESC);
CREATE TRIGGER manual_credit_no_update BEFORE UPDATE ON manual_credit_audit BEGIN SELECT RAISE(ABORT,'immutable manual credit audit'); END;
CREATE TRIGGER manual_credit_no_delete BEFORE DELETE ON manual_credit_audit BEGIN SELECT RAISE(ABORT,'immutable manual credit audit'); END;
`

// InboundObservation is an already accepted private inbound event. Never fill
// profile fields from contact syncing or derive Phone from an opaque chat ID.
type InboundObservation struct {
	Bot, Chat, MessageID         string
	DisplayName, Username, Phone string
}

// TrackInbound records only identity and deduplicated activity, not message
// content or credits. Call before routing all accepted private events. For
// video retries, continue to use Admit's separate job deduplication.
func (s *Store) TrackInbound(ctx context.Context, in InboundObservation) (fresh bool, err error) {
	if !validateKey(in.Bot, in.Chat, in.MessageID) {
		return false, ErrInvalid
	}
	in.DisplayName, in.Username = catalogProfileField(in.DisplayName), catalogProfileField(in.Username)
	in.Phone = strings.TrimPrefix(strings.TrimSpace(in.Phone), "+")
	if len(in.Phone) < 5 || len(in.Phone) > 15 || strings.IndexFunc(in.Phone, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		in.Phone = ""
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		uid, err := ensureIdentity(ctx, tx, in.Bot, in.Chat)
		if err != nil {
			return err
		}
		at := nowMillis()
		fresh, err = recordInbound(ctx, tx, uid, in.MessageID, at)
		if err != nil || !fresh {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO catalog_profiles(user_id,display_name,username,phone,folded_name,folded_username,messages,last_seen)
		 VALUES(?,?,?,?,?,?,1,?) ON CONFLICT(user_id) DO UPDATE SET
		 display_name=COALESCE(NULLIF(excluded.display_name,''),display_name),
		 username=COALESCE(NULLIF(excluded.username,''),username), phone=COALESCE(NULLIF(excluded.phone,''),phone),
		 folded_name=COALESCE(NULLIF(excluded.folded_name,''),folded_name),
		 folded_username=COALESCE(NULLIF(excluded.folded_username,''),folded_username),
		 messages=messages+1,last_seen=MAX(last_seen,excluded.last_seen)`, uid, in.DisplayName, in.Username, in.Phone, strings.ToLower(in.DisplayName), strings.ToLower(in.Username), at)
		return err
	})
	return fresh && err == nil, err
}

func catalogProfileField(raw string) string {
	raw = strings.TrimSpace(raw)
	if !utf8.ValidString(raw) || utf8.RuneCountInString(raw) > 100 || strings.ContainsFunc(raw, unicode.IsControl) {
		return ""
	}
	return raw
}

// CatalogQuery supports payment filters all/paying/nonpaying and the sorts
// activity/spend/delivered/messages. The zero value requests the first page.
type CatalogQuery struct {
	Search, Filter, Sort string
	Ascending            bool
	Limit, Offset        int
}

type CatalogPage struct {
	Users         []CatalogUser
	HasNext       bool
	MessagesSince time.Time
}

type CatalogUser struct {
	ID                                 int64
	DisplayName, Username, MaskedPhone string
	Available, Delivered, Messages     int64
	NetCents                           int64
	LastActivity                       time.Time
}

type CatalogBalances struct{ Free, Purchased, Manual int64 }

func (b CatalogBalances) Total() int64 { return b.Free + b.Purchased + b.Manual }

type CatalogDetail struct {
	CatalogUser
	Bot, Chat, Phone                  string
	Balance, Reserved                 CatalogBalances
	GrossCents, RefundedCents         int64
	Failed, Uncertain, CreditRevision int64
	MessagesSince                     time.Time
	Orders                            []CatalogOrder
	Adjustments                       []CreditAudit
	MoreOrders, MoreAdjustments       bool
}

type CatalogOrder struct {
	ID, Name, Provider            string
	State                         OrderState
	PriceCents                    int64
	CreatedAt, PaidAt, RefundedAt time.Time
}

// Count only recorded real BRL payments. A reversal seen before local approval
// is displayed in history, but must not offset another locally approved order.
const realApproval = `provider='mercadopago' AND paid_at>0`
const realRefund = realApproval + ` AND refunded_at>0`

func catalogSince(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (time.Time, error) {
	var t int64
	err := db.QueryRowContext(ctx, `SELECT value FROM settings WHERE name='catalog_since'`).Scan(&t)
	return decodeTime(t), err
}

func (s *Store) ListCatalogUsers(ctx context.Context, q CatalogQuery) (CatalogPage, error) {
	q.Search = strings.TrimSpace(q.Search)
	if q.Limit == 0 {
		q.Limit = 25
	}
	if q.Limit < 1 || q.Limit > 100 || q.Offset < 0 || q.Offset > 1_000_000 || len(q.Search) > 200 || !utf8.ValidString(q.Search) || strings.ContainsFunc(q.Search, unicode.IsControl) {
		return CatalogPage{}, ErrInvalid
	}
	filter := ""
	switch q.Filter {
	case "", "all":
	case "paying":
		filter = "WHERE net>0"
	case "nonpaying":
		filter = "WHERE net<=0"
	default:
		return CatalogPage{}, ErrInvalid
	}
	var order string
	switch q.Sort {
	case "", "activity":
		order = "activity"
	case "spend":
		order = "net"
	case "delivered":
		order = "delivered"
	case "messages":
		order = "messages"
	default:
		return CatalogPage{}, ErrInvalid
	}
	direction := " DESC"
	if q.Ascending {
		direction = " ASC"
	}
	since, err := catalogSince(ctx, s.db)
	if err != nil {
		return CatalogPage{}, err
	}
	// The work for ranking scales with matched users and the corresponding
	// ledger/history. Uses per-user indexes, and does not pull raw rows into Go.
	// Compute balances only for returned rows; balances are not used to rank.
	rows, err := s.db.QueryContext(ctx, `WITH matching AS (
	 SELECT u.id,COALESCE(p.display_name,'') name,COALESCE(p.username,'') username,COALESCE(p.phone,'') phone,
	 COALESCE(p.messages,0) messages,COALESCE(p.last_seen,0) seen
	 FROM users u LEFT JOIN catalog_profiles p ON p.user_id=u.id
	 WHERE ?1='' OR CAST(u.id AS TEXT)=?1 OR instr(lower(u.chat),?1)>0
	 OR instr(p.folded_name,?1)>0 OR instr(p.folded_username,?1)>0 OR (?2<>'' AND instr(p.phone,?2)>0)
	 ), ranked AS MATERIALIZED (
	 SELECT m.*,COALESCE((SELECT SUM(price_cents) FROM orders WHERE user_id=m.id AND `+realApproval+` AND refunded_at=0),0) net,
	 (SELECT COUNT(*) FROM jobs WHERE user_id=m.id AND state='delivered') delivered,
	 MAX(m.seen,COALESCE((SELECT MAX(at) FROM inbound WHERE user_id=m.id),0)) activity
	 FROM matching m
	 ), subset AS (
	 SELECT * FROM ranked `+filter+` ORDER BY `+order+direction+`,id LIMIT ?3 OFFSET ?4
	 ) SELECT id,name,username,phone,messages,delivered,net,activity,
	 COALESCE((SELECT SUM(delta) FROM credit_events WHERE user_id=subset.id),0) FROM subset
	 ORDER BY `+order+direction+`,id`, strings.ToLower(q.Search), strings.TrimPrefix(q.Search, "+"), q.Limit+1, q.Offset)
	if err != nil {
		return CatalogPage{}, err
	}
	defer rows.Close()
	p := CatalogPage{MessagesSince: since}
	for rows.Next() {
		var u CatalogUser
		var phone string
		var at int64
		if err := rows.Scan(&u.ID, &u.DisplayName, &u.Username, &phone, &u.Messages, &u.Delivered, &u.NetCents, &at, &u.Available); err != nil {
			return CatalogPage{}, err
		}
		if len(phone) >= 5 {
			u.MaskedPhone = "••••" + phone[len(phone)-4:]
		}
		u.LastActivity = decodeTime(at)
		p.Users = append(p.Users, u)
	}
	if len(p.Users) > q.Limit {
		p.HasNext, p.Users = true, p.Users[:q.Limit]
	}
	return p, rows.Err()
}

// Legacy rows continue to store free/paid. The companion tables distinguish
// manual adjustments and reservations (including their release/consume rows)
// without rewriting prior immutable events or misclassifying purchased credits.
func catalogBalances(ctx context.Context, tx *sql.Tx, uid int64) (b CatalogBalances, revision int64, err error) {
	var paid int64
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(e.delta) FILTER(WHERE e.credit='free'),0),
	 COALESCE(SUM(e.delta) FILTER(WHERE e.credit='paid'),0),
	 COALESCE(SUM(e.delta) FILTER(WHERE a.operation IS NOT NULL OR j.job_id IS NOT NULL),0), COUNT(*)
	 FROM credit_events e LEFT JOIN manual_credit_audit a ON a.operation=e.operation
	 LEFT JOIN manual_job_credits j ON j.job_id=e.job_id WHERE e.user_id=?`, uid).Scan(&b.Free, &paid, &b.Manual, &revision)
	b.Purchased = paid - b.Manual
	return
}

const catalogHistoryLimit = 50

func (s *Store) GetCatalogUser(ctx context.Context, id int64) (d CatalogDetail, err error) {
	if id < 1 {
		return CatalogDetail{}, ErrInvalid
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		var at int64
		err := tx.QueryRowContext(ctx, `SELECT u.bot,u.chat,COALESCE(p.display_name,''),COALESCE(p.username,''),COALESCE(p.phone,''),
		 COALESCE(p.messages,0),MAX(COALESCE(p.last_seen,0),COALESCE((SELECT MAX(at) FROM inbound WHERE user_id=u.id),0))
		 FROM users u LEFT JOIN catalog_profiles p ON p.user_id=u.id WHERE u.id=?`, id).Scan(&d.Bot, &d.Chat, &d.DisplayName, &d.Username, &d.Phone, &d.Messages, &at)
		if err != nil {
			return notFound(err)
		}
		d.ID, d.LastActivity = id, decodeTime(at)
		if d.MessagesSince, err = catalogSince(ctx, tx); err != nil {
			return err
		}
		if d.Balance, d.CreditRevision, err = catalogBalances(ctx, tx, id); err != nil {
			return err
		}
		d.Available = d.Balance.Total()
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(price_cents) FILTER(WHERE `+realApproval+`),0),
		 COALESCE(SUM(price_cents) FILTER(WHERE `+realRefund+`),0) FROM orders WHERE user_id=?`, id).Scan(&d.GrossCents, &d.RefundedCents); err != nil {
			return err
		}
		d.NetCents = d.GrossCents - d.RefundedCents
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FILTER(WHERE state='delivered'),
		 COUNT(*) FILTER(WHERE state='failed'), COUNT(*) FILTER(WHERE state='uncertain') FROM jobs WHERE user_id=?`, id).Scan(&d.Delivered, &d.Failed, &d.Uncertain); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FILTER(WHERE e.credit='free'),
		 COUNT(*) FILTER(WHERE e.credit='paid' AND m.job_id IS NULL), COUNT(*) FILTER(WHERE m.job_id IS NOT NULL)
		 FROM credit_events e LEFT JOIN manual_job_credits m ON m.job_id=e.job_id
		 WHERE e.user_id=? AND e.kind='reserve' AND NOT EXISTS(SELECT 1 FROM credit_events t
		 WHERE t.job_id=e.job_id AND t.kind IN ('consume','release'))`, id).Scan(&d.Reserved.Free, &d.Reserved.Purchased, &d.Reserved.Manual); err != nil {
			return err
		}
		if err := loadCatalogOrders(ctx, tx, &d); err != nil {
			return err
		}
		return loadCatalogAdjustments(ctx, tx, &d)
	})
	if err != nil {
		return CatalogDetail{}, err
	}
	return
}

func loadCatalogOrders(ctx context.Context, tx *sql.Tx, d *CatalogDetail) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,offer_name,provider,state,price_cents,created_at,paid_at,refunded_at
	 FROM orders WHERE user_id=? ORDER BY created_at DESC,id LIMIT ?`, d.ID, catalogHistoryLimit+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var o CatalogOrder
		var created, paid, refunded int64
		if err := rows.Scan(&o.ID, &o.Name, &o.Provider, &o.State, &o.PriceCents, &created, &paid, &refunded); err != nil {
			return err
		}
		o.CreatedAt, o.PaidAt, o.RefundedAt = decodeTime(created), decodeTime(paid), decodeTime(refunded)
		d.Orders = append(d.Orders, o)
	}
	if len(d.Orders) > catalogHistoryLimit {
		d.MoreOrders, d.Orders = true, d.Orders[:catalogHistoryLimit]
	}
	return rows.Err()
}

func loadCatalogAdjustments(ctx context.Context, tx *sql.Tx, d *CatalogDetail) error {
	rows, err := tx.QueryContext(ctx, `SELECT `+auditColumns+` FROM manual_credit_audit
	 WHERE user_id=? ORDER BY at DESC,operation LIMIT ?`, d.ID, catalogHistoryLimit+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		a, err := scanCreditAudit(rows)
		if err != nil {
			return err
		}
		d.Adjustments = append(d.Adjustments, a)
	}
	if len(d.Adjustments) > catalogHistoryLimit {
		d.MoreAdjustments, d.Adjustments = true, d.Adjustments[:catalogHistoryLimit]
	}
	return rows.Err()
}

// UserLabel never substitutes a phone or opaque identifier for a missing name.
func (u CatalogUser) UserLabel() string {
	if u.DisplayName != "" {
		return u.DisplayName
	}
	if u.Username != "" {
		return u.Username
	}
	return fmt.Sprintf("Usuário %s", strconv.FormatInt(u.ID, 10))
}
