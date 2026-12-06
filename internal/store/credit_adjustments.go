package store

import (
	"context"
	"database/sql"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// MaxCreditAdjustment is the conservative cap on a single panel adjustment.
const MaxCreditAdjustment = 1000
const CreditAdjustmentSource = "owner_panel"

type CreditAdjustment struct {
	Operation, Reason               string
	UserID, Delta                   int64
	ExpectedBalance, CreditRevision int64
}

type CreditAudit struct {
	Operation, Reason, Source string
	UserID, Delta             int64
	Before, After             int64
	At                        time.Time
	CreditRevision            int64
}

const auditColumns = `operation,reason,user_id,delta,before_balance,after_balance,at,credit_revision,source`

func scanCreditAudit(row scanner) (a CreditAudit, err error) {
	var at int64
	err = notFound(row.Scan(&a.Operation, &a.Reason, &a.UserID, &a.Delta, &a.Before, &a.After, &at, &a.CreditRevision, &a.Source))
	a.At = decodeTime(at)
	return
}

// CanAdjustCatalogCredits checks the same limits before preview and within the
// confirmation transaction. Negative adjustments may debit only unreserved manual credit.
func CanAdjustCatalogCredits(b CatalogBalances, delta int64, reason string) bool {
	reason = strings.TrimSpace(reason)
	if delta == 0 || delta < -MaxCreditAdjustment || delta > MaxCreditAdjustment || reason == "" || !utf8.ValidString(reason) || utf8.RuneCountInString(reason) > 300 || strings.ContainsFunc(reason, unicode.IsControl) {
		return false
	}
	total := b.Total()
	if delta < 0 {
		return b.Manual >= -delta && total >= -delta
	}
	return total >= -delta && total <= math.MaxInt64-delta
}

// ApplyCreditAdjustment writes the immutable credit event and its owner-panel
// audit together. Matching retries return the original result; an operation ID
// cannot be reused for a different mutation. Revision detects intervening
// ledger activity even if the aggregate balance returns to its former value.
func (s *Store) ApplyCreditAdjustment(ctx context.Context, c CreditAdjustment) (a CreditAudit, err error) {
	c.Reason = strings.TrimSpace(c.Reason)
	if c.UserID < 1 || len(c.Operation) < 16 || len(c.Operation) > 80 || strings.ContainsFunc(c.Operation, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	}) || c.CreditRevision < 0 {
		return CreditAudit{}, ErrInvalid
	}
	c.Operation = "panel:" + c.Operation
	err = s.write(ctx, func(tx *sql.Tx) error {
		var err error
		a, err = scanCreditAudit(tx.QueryRowContext(ctx, `SELECT `+auditColumns+` FROM manual_credit_audit WHERE operation=?`, c.Operation))
		if err == nil {
			if a.UserID != c.UserID || a.Delta != c.Delta || a.Reason != c.Reason || a.Before != c.ExpectedBalance || a.CreditRevision != c.CreditRevision {
				return ErrConflict
			}
			return nil
		}
		if err != ErrNotFound {
			return err
		}
		var id int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id=?`, c.UserID).Scan(&id); err != nil {
			return notFound(err)
		}
		b, revision, err := catalogBalances(ctx, tx, id)
		if err != nil {
			return err
		}
		if b.Total() != c.ExpectedBalance || revision != c.CreditRevision {
			return ErrConflict
		}
		if !CanAdjustCatalogCredits(b, c.Delta, c.Reason) {
			return ErrInvalid
		}
		at := nowMillis()
		a = CreditAudit{Operation: c.Operation, Reason: c.Reason, UserID: c.UserID, Delta: c.Delta, Before: b.Total(), After: b.Total() + c.Delta, At: decodeTime(at), CreditRevision: revision, Source: CreditAdjustmentSource}
		if _, err := tx.ExecContext(ctx, `INSERT INTO credit_events(operation,user_id,credit,kind,delta,at)
		 VALUES(?,?,'paid','adjust',?,?)`, a.Operation, id, a.Delta, at); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO manual_credit_audit(`+auditColumns+`) VALUES(?,?,?,?,?,?,?,?,?)`, a.Operation, a.Reason, id, a.Delta, a.Before, a.After, at, a.CreditRevision, a.Source)
		return err
	})
	if err != nil {
		return CreditAudit{}, err
	}
	return
}
