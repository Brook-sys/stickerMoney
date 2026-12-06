package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

type Offer struct {
	ID, Name, Actor            string
	Version, Credits, Position int
	PriceCents                 int64
	Active                     bool
	CreatedAt                  time.Time
}

const offerColumns = `v.offer_id,v.name,v.actor,v.version,v.credits,v.position,v.price_cents,v.active,v.created_at`

func scanOffer(row scanner) (o Offer, err error) {
	var at int64
	err = notFound(row.Scan(&o.ID, &o.Name, &o.Actor, &o.Version, &o.Credits, &o.Position, &o.PriceCents, &o.Active, &at))
	o.CreatedAt = decodeTime(at)
	return
}

// SaveOffer creates a version using compare-and-swap on expectedVersion (zero
// for a new plan). Deactivation is a version with Offer.Active false.
func (s *Store) SaveOffer(ctx context.Context, o Offer, expectedVersion int, actor string) (Offer, error) {
	o.Name = strings.TrimSpace(o.Name)
	if o.ID == "" || o.Name == "" || strings.TrimSpace(actor) == "" || o.Credits <= 0 || o.PriceCents <= 0 || o.Position < 0 || expectedVersion < 0 {
		return Offer{}, ErrInvalid
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		var current int
		err := tx.QueryRowContext(ctx, `SELECT current_version FROM offers WHERE id=?`, o.ID).Scan(&current)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if current != expectedVersion {
			return ErrConflict
		}
		at := nowMillis()
		o.Version, o.Actor, o.CreatedAt = current+1, actor, decodeTime(at)
		if _, err := tx.ExecContext(ctx, `INSERT INTO offers VALUES(?,?) ON CONFLICT(id) DO UPDATE SET current_version=excluded.current_version`, o.ID, o.Version); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO offer_versions VALUES(?,?,?,?,?,?,?,?,?)`, o.ID, o.Version, o.Name, o.PriceCents, o.Credits, o.Position, o.Active, actor, at)
		return err
	})
	if err != nil {
		return Offer{}, err
	}
	return o, nil
}

func (s *Store) ListOffers(ctx context.Context, activeOnly bool) ([]Offer, error) {
	return s.listOffers(ctx, ` FROM offers o JOIN offer_versions v ON v.offer_id=o.id AND v.version=o.current_version
	 WHERE (NOT ? OR v.active) ORDER BY v.position,v.offer_id`, activeOnly)
}

func (s *Store) OfferHistory(ctx context.Context, id string) ([]Offer, error) {
	return s.listOffers(ctx, ` FROM offer_versions v WHERE v.offer_id=? ORDER BY v.version DESC`, id)
}

func (s *Store) listOffers(ctx context.Context, clause string, args ...any) ([]Offer, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+offerColumns+clause, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var offers []Offer
	for rows.Next() {
		o, err := scanOffer(rows)
		if err != nil {
			return nil, err
		}
		offers = append(offers, o)
	}
	return offers, rows.Err()
}

func (s *Store) SetSalesPaused(ctx context.Context, paused bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE settings SET value=? WHERE name='sales_paused'`, paused)
	return err
}

// CompareSalesPaused changes and audits the sales setting in one transaction.
func (s *Store) CompareSalesPaused(ctx context.Context, before, after bool, actor string) error {
	if strings.TrimSpace(actor) == "" {
		return ErrInvalid
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		var current bool
		if err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE name='sales_paused'`).Scan(&current); err != nil {
			return err
		}
		if current != before {
			return ErrConflict
		}
		if current == after {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE settings SET value=? WHERE name='sales_paused'`, after); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO sales_audit(before_paused,after_paused,actor,at) VALUES(?,?,?,?)`, before, after, actor, nowMillis())
		return err
	})
}

func (s *Store) SalesPaused(ctx context.Context) (paused bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE name='sales_paused'`).Scan(&paused)
	return
}

type OrderState string

const (
	OrderPending  OrderState = "pending"
	OrderExpired  OrderState = "expired"
	OrderPaid     OrderState = "paid"
	OrderRefunded OrderState = "refunded"
)

type NewOrder struct {
	ID, Bot, Chat, OfferID, Provider string
	OfferVersion                     int
}

type Order struct {
	NewOrder
	OfferName, ProviderRef, Currency string
	PriceCents                       int64
	Credits                          int
	State                            OrderState
	CreatedAt, PaidAt, RefundedAt    time.Time
}

type Payment struct {
	OrderID, Provider, ProviderRef, Currency string
	AmountCents                              int64
}

const orderColumns = `o.id,u.bot,u.chat,o.offer_id,o.provider,o.offer_version,o.offer_name,
 COALESCE(o.provider_ref,''),o.currency,o.price_cents,o.credits,o.state,o.created_at,o.paid_at,o.refunded_at`
const ordersFrom = ` FROM orders o JOIN users u ON u.id=o.user_id `

func scanOrder(row scanner) (o Order, err error) {
	var created, paid, refunded int64
	err = notFound(row.Scan(&o.ID, &o.Bot, &o.Chat, &o.OfferID, &o.Provider, &o.OfferVersion, &o.OfferName,
		&o.ProviderRef, &o.Currency, &o.PriceCents, &o.Credits, &o.State, &created, &paid, &refunded))
	o.CreatedAt, o.PaidAt, o.RefundedAt = decodeTime(created), decodeTime(paid), decodeTime(refunded)
	return
}

// CreateOrder freezes the current active version. The caller assigns the
// order ID, which must be reused to retry the same purchase intent.
func (s *Store) CreateOrder(ctx context.Context, n NewOrder) (o Order, err error) {
	if n.ID == "" || n.Bot == "" || n.Chat == "" || n.OfferID == "" || n.Provider == "" || n.OfferVersion < 1 {
		return Order{}, ErrInvalid
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		var err error
		o, err = scanOrder(tx.QueryRowContext(ctx, `SELECT `+orderColumns+ordersFrom+`WHERE o.id=?`, n.ID))
		if err == nil {
			if o.NewOrder != n {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		var paused bool
		if err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE name='sales_paused'`).Scan(&paused); err != nil {
			return err
		}
		if paused {
			return ErrSalesPaused
		}
		offer, err := scanOffer(tx.QueryRowContext(ctx, `SELECT `+offerColumns+` FROM offers o JOIN offer_versions v
		 ON v.offer_id=o.id AND v.version=o.current_version WHERE o.id=? AND v.version=? AND v.active`, n.OfferID, n.OfferVersion))
		if errors.Is(err, ErrNotFound) {
			return ErrStaleOffer
		}
		if err != nil {
			return err
		}
		uid, err := ensureUser(ctx, tx, n.Bot, n.Chat)
		if err != nil {
			return err
		}
		at := nowMillis()
		if _, err := tx.ExecContext(ctx, `INSERT INTO orders(id,user_id,offer_id,offer_version,offer_name,credits,price_cents,currency,provider,state,created_at)
		 VALUES(?,?,?,?,?,?,?,'BRL',?,'pending',?)`, n.ID, uid, n.OfferID, n.OfferVersion, offer.Name, offer.Credits, offer.PriceCents, n.Provider, at); err != nil {
			return err
		}
		o = Order{NewOrder: n, OfferName: offer.Name, Currency: "BRL", Credits: offer.Credits, PriceCents: offer.PriceCents, State: OrderPending, CreatedAt: decodeTime(at)}
		return nil
	})
	if err != nil {
		return Order{}, err
	}
	return
}

func (s *Store) GetOrder(ctx context.Context, id string) (Order, error) {
	return scanOrder(s.db.QueryRowContext(ctx, `SELECT `+orderColumns+ordersFrom+`WHERE o.id=?`, id))
}

func (s *Store) PendingOrders(ctx context.Context, limit int) ([]Order, error) {
	if limit < 1 || limit > 1000 {
		return nil, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+orderColumns+ordersFrom+`WHERE o.state='pending' ORDER BY o.created_at,o.id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var orders []Order
	for rows.Next() {
		o, err := scanOrder(rows)
		if err != nil {
			return nil, err
		}
		orders = append(orders, o)
	}
	return orders, rows.Err()
}

// BindPayment associates the charge returned by the provider with the already
// persisted order. It is idempotent and never reassigns a reference.
func (s *Store) BindPayment(ctx context.Context, id, providerRef string) error {
	if id == "" || providerRef == "" {
		return ErrInvalid
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		o, err := scanOrder(tx.QueryRowContext(ctx, `SELECT `+orderColumns+ordersFrom+`WHERE o.id=?`, id))
		if err != nil {
			return err
		}
		if o.ProviderRef == providerRef {
			return nil
		}
		if o.ProviderRef != "" || o.State == OrderPaid || o.State == OrderRefunded {
			return ErrConflict
		}
		var occupied bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM orders WHERE provider=? AND provider_ref=?)`, o.Provider, providerRef).Scan(&occupied); err != nil {
			return err
		}
		if occupied {
			return ErrConflict
		}
		_, err = tx.ExecContext(ctx, `UPDATE orders SET provider_ref=? WHERE id=?`, providerRef, id)
		return err
	})
}

func (s *Store) ExpireOrder(ctx context.Context, id string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var state OrderState
		if err := tx.QueryRowContext(ctx, `SELECT state FROM orders WHERE id=?`, id).Scan(&state); err != nil {
			return notFound(err)
		}
		if state != OrderPending {
			return nil
		}
		_, err := tx.ExecContext(ctx, `UPDATE orders SET state='expired' WHERE id=?`, id)
		return err
	})
}

// ConfirmPayment must receive a payment independently verified by the provider
// adapter against its configured merchant account, never raw webhook fields.
// The independently verified reference must already be bound to this order.
func (s *Store) ConfirmPayment(ctx context.Context, p Payment) (o Order, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		var err error
		o, err = scanOrder(tx.QueryRowContext(ctx, `SELECT `+orderColumns+ordersFrom+`WHERE o.id=?`, p.OrderID))
		if err != nil {
			return err
		}
		if p.Provider != o.Provider || p.ProviderRef == "" || p.ProviderRef != o.ProviderRef || p.Currency != o.Currency || p.AmountCents != o.PriceCents {
			return ErrPaymentMismatch
		}
		if o.State == OrderPaid || o.State == OrderRefunded {
			return nil
		}
		at := nowMillis()
		if _, err := tx.ExecContext(ctx, `INSERT INTO credit_events(operation,user_id,credit,kind,delta,at,order_id)
		 SELECT ?,user_id,'paid','grant',credits,?,id FROM orders WHERE id=?`, "order:"+o.ID, at, o.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE orders SET state='paid',paid_at=? WHERE id=?`, at, o.ID); err != nil {
			return err
		}
		o.State, o.PaidAt = OrderPaid, decodeTime(at)
		return nil
	})
	if err != nil {
		return Order{}, err
	}
	return
}

// ApplyVerified atomically binds an authenticated payment and applies its terminal
// state. A refund seen before approval blocks delayed approval of that payment.
func (s *Store) ApplyVerified(ctx context.Context, p Payment, reversed bool) (granted bool, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		o, err := scanOrder(tx.QueryRowContext(ctx, `SELECT `+orderColumns+ordersFrom+`WHERE o.id=?`, p.OrderID))
		if err != nil {
			return err
		}
		if p.Provider != o.Provider || p.ProviderRef == "" || p.Currency != o.Currency || p.AmountCents != o.PriceCents {
			return ErrPaymentMismatch
		}
		if o.ProviderRef != "" && o.ProviderRef != p.ProviderRef {
			return ErrPaymentMismatch
		}
		if o.ProviderRef == "" {
			var occupied bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM orders WHERE provider=? AND provider_ref=?)`, p.Provider, p.ProviderRef).Scan(&occupied); err != nil {
				return err
			}
			if occupied {
				return ErrConflict
			}
			if _, err := tx.ExecContext(ctx, `UPDATE orders SET provider_ref=? WHERE id=?`, p.ProviderRef, o.ID); err != nil {
				return err
			}
		}
		if o.State == OrderRefunded {
			return nil
		}
		at := nowMillis()
		if reversed {
			_, err := tx.ExecContext(ctx, `UPDATE orders SET state='refunded',refunded_at=? WHERE id=?`, at, o.ID)
			return err
		}
		if o.State == OrderPaid {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO credit_events(operation,user_id,credit,kind,delta,at,order_id)
   SELECT ?,user_id,'paid','grant',credits,?,id FROM orders WHERE id=?`, "order:"+o.ID, at, o.ID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE orders SET state='paid',paid_at=? WHERE id=?`, at, o.ID)
		granted = err == nil
		return err
	})
	return granted && err == nil, err
}

// ApplyPayment is an alias for ConfirmPayment.
func (s *Store) ApplyPayment(ctx context.Context, p Payment) (Order, error) {
	return s.ConfirmPayment(ctx, p)
}

// RecordRefund records a verified full refund for manual review. It never
// issues a refund or removes credits that may have been used or reserved.
func (s *Store) RecordRefund(ctx context.Context, p Payment) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		o, err := scanOrder(tx.QueryRowContext(ctx, `SELECT `+orderColumns+ordersFrom+`WHERE o.id=?`, p.OrderID))
		if err != nil {
			return err
		}
		if p.Provider != o.Provider || p.ProviderRef == "" || p.ProviderRef != o.ProviderRef || p.Currency != o.Currency || p.AmountCents != o.PriceCents {
			return ErrPaymentMismatch
		}
		if o.State == OrderRefunded {
			return nil
		}
		if o.State != OrderPaid {
			return ErrConflict
		}
		_, err = tx.ExecContext(ctx, `UPDATE orders SET state='refunded',refunded_at=? WHERE id=?`, nowMillis(), o.ID)
		return err
	})
}
