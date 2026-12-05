// Package payment creates hosted checkouts and retrieves authoritative payment
// snapshots. It does not grant credits or order payment transitions.
package payment

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	ProviderFake            = "fake"
	ProviderMercadoPago     = "mercadopago"
	ProviderMercadoPagoTest = "mercadopago_test"
	CurrencyBRL             = "BRL"
	StatusPending           = "pending"
	StatusApproved          = "approved"
	StatusRejected          = "rejected"
	StatusCancelled         = "cancelled"
	StatusRefunded          = "refunded"
	StatusChargedBack       = "charged_back"
)

var (
	ErrInvalidCheckout     = errors.New("invalid checkout request")
	ErrInvalidNotification = errors.New("invalid payment notification")
	ErrInvalidSignature    = errors.New("invalid webhook signature")
	ErrUnsupportedTopic    = errors.New("unsupported notification topic")
	ErrNotFound            = errors.New("payment not found")
)

type Gateway interface {
	CreateCheckout(ctx context.Context, request CheckoutRequest) (Checkout, error)
	FetchPayment(ctx context.Context, id string) (Payment, error)
	// NotificationID authenticates and parses a notification for this provider.
	// It returns a resource ID, not an event ID or a financial status.
	NotificationID(r *http.Request) (string, error)
}

type CheckoutRequest struct {
	ExternalReference string
	Title             string
	AmountCents       int64
	Currency          string // BRL
}

type Checkout struct {
	ID  string // Checkout/preference ID, not the Mercado Pago payment ID.
	URL string
}

// Payment is a provider snapshot, not a webhook event. Callers must verify
// provider, reference, amount and currency against immutable order data before
// applying it idempotently, using separate rules for refunds and stale updates.
type Payment struct {
	ID                string
	ExternalReference string
	Status            string
	StatusDetail      string
	Method            string
	CollectorID       string // Provider payment method ID, e.g. "pix".
	AmountCents       int64
	RefundedCents     int64
	Currency          string
	UpdatedAt         time.Time
}

func (r CheckoutRequest) valid() bool {
	return r.AmountCents > 0 && r.Currency == CurrencyBRL && strings.TrimSpace(r.Title) != "" &&
		strings.TrimSpace(r.ExternalReference) != ""
}

// notificationQuery never falls back to a body ID, a top-level event ID, or an
// IPN id/topic pair. The webhook URL should subscribe only to payment events.
func notificationQuery(r *http.Request) (url.Values, string, error) {
	if r == nil || r.URL == nil || r.Method != http.MethodPost {
		return nil, "", ErrInvalidNotification
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["data.id"]) != 1 || q.Get("data.id") == "" {
		return nil, "", ErrInvalidNotification
	}
	return q, q.Get("data.id"), nil
}

func checkTopic(q url.Values) error {
	if topics := q["type"]; len(topics) > 1 {
		return ErrInvalidNotification
	} else if len(topics) == 1 && topics[0] != "payment" {
		return ErrUnsupportedTopic
	}
	return nil
}

func validID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}
