package payment

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"sync"
	"time"
)

// Fake stores simulated payments in memory and never contacts a provider. A
// fake checkout has no real buyer-facing destination; all state is lost on
// restart. Do not expose fake payment mutation to unauthenticated callers.
type Fake struct {
	mu       sync.RWMutex
	payments map[string]Payment
}

func NewFake() *Fake {
	return &Fake{payments: make(map[string]Payment)}
}

var _ Gateway = (*Fake)(nil)

func (f *Fake) CreateCheckout(ctx context.Context, request CheckoutRequest) (Checkout, error) {
	if err := ctx.Err(); err != nil {
		return Checkout{}, err
	}
	if !request.valid() {
		return Checkout{}, ErrInvalidCheckout
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return Checkout{}, err
	}
	id := "fake" + hex.EncodeToString(raw[:])
	f.SetPayment(Payment{
		ID: id, ExternalReference: request.ExternalReference,
		Status: StatusPending, AmountCents: request.AmountCents,
		Currency: request.Currency, UpdatedAt: time.Now().UTC(),
	})
	return Checkout{ID: id, URL: "https://checkout.example.invalid/fake/" + id}, nil
}

func (f *Fake) FetchPayment(ctx context.Context, id string) (Payment, error) {
	if err := ctx.Err(); err != nil {
		return Payment{}, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	p, ok := f.payments[id]
	if !ok {
		return Payment{}, ErrNotFound
	}
	return p, nil
}

// SetPayment replaces a simulated snapshot for tests and local operator tools.
func (f *Fake) SetPayment(p Payment) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.payments == nil {
		f.payments = make(map[string]Payment)
	}
	f.payments[p.ID] = p
}

// NotificationID parses an unsigned fake notification. Use only on trusted
// local/test routes. It does not create or update any fake payment.
func (f *Fake) NotificationID(r *http.Request) (string, error) {
	q, id, err := notificationQuery(r)
	if err != nil || !validID(id) {
		return "", ErrInvalidNotification
	}
	if err := checkTopic(q); err != nil {
		return "", err
	}
	return id, nil
}
