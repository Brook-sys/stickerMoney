package payment

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFakeDoesNotTrustNotificationBody(t *testing.T) {
	f := NewFake()
	ctx := context.Background()
	checkout, err := f.CreateCheckout(ctx, sampleCheckout)
	if err != nil || checkout.ID == "" || checkout.URL == "" {
		t.Fatalf("checkout: %+v, %v", checkout, err)
	}
	r := httptest.NewRequest("POST", "/notify?data.id="+checkout.ID, strings.NewReader(`{"status":"approved"}`))
	id, err := f.NotificationID(r)
	if err != nil || id != checkout.ID {
		t.Fatalf("notification: %q, %v", id, err)
	}
	p, err := f.FetchPayment(ctx, id)
	if err != nil || p.Status != StatusPending || p.AmountCents != sampleCheckout.AmountCents || p.ExternalReference != sampleCheckout.ExternalReference {
		t.Fatalf("unexpected fake payment: %+v (%v)", p, err)
	}
	p.Status = StatusApproved
	f.SetPayment(p)
	if got, err := f.FetchPayment(ctx, id); err != nil || got.Status != StatusApproved {
		t.Fatalf("change via SetPayment not reflected: %+v (%v)", got, err)
	}
	if _, err := NewFake().FetchPayment(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("fake state not isolated: %v", err)
	}
}
