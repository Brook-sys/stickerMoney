package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestDailyActivityCalendarBoundaries(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, filepath.Join(t.TempDir(), "db.sqlite"))
	loc, err := time.LoadLocation("America/New_York")
	must(t, err)
	// The second day has only 23 hours; the third is empty.
	start := time.Date(2026, 3, 7, 0, 0, 0, 0, loc)
	second, third, end := start.AddDate(0, 0, 1), start.AddDate(0, 0, 2), start.AddDate(0, 0, 3)
	if third.Sub(second) != 23*time.Hour {
		t.Fatal("fixture must cover a DST change")
	}
	offer, err := s.SaveOffer(ctx, Offer{ID: "starter", Name: "Starter", Active: true, Credits: 10, PriceCents: 300}, 0, "admin")
	must(t, err)
	for i, at := range []time.Time{start.Add(-time.Millisecond), start, second, end} {
		id := fmt.Sprint(i)
		order, err := s.CreateOrder(ctx, NewOrder{ID: id, Bot: "bot", Chat: "chat", OfferID: offer.ID, OfferVersion: offer.Version, Provider: "fake"})
		must(t, err)
		_, err = s.db.ExecContext(ctx, "UPDATE orders SET paid_at=? WHERE id=?", at.UnixMilli(), order.ID)
		must(t, err)
	}
	for i, at := range []time.Time{second.Add(-time.Millisecond), third.Add(-time.Millisecond), end} {
		job := admitTest(t, s, fmt.Sprint(i), fmt.Sprint(i))
		credit := CreditFree
		if i == 1 {
			credit = CreditPaid
		}
		_, err := s.db.ExecContext(ctx, "UPDATE jobs SET state='delivered',credit=?,updated_at=? WHERE id=?", credit, at.UnixMilli(), job.ID)
		must(t, err)
	}
	got, err := s.DailyActivity(ctx, start, end)
	must(t, err)
	want := []ActivityDay{{Start: start, Purchases: 1, FreeDeliveries: 1}, {Start: second, Purchases: 1, PaidDeliveries: 1}, {Start: third}}
	if len(got) != len(want) {
		t.Fatalf("buckets: %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("bucket %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
	total, err := s.Stats(ctx, start, end)
	must(t, err)
	if total.Purchases != 2 || total.FreeDeliveries != 1 || total.PaidDeliveries != 1 {
		t.Fatalf("stats disagrees with buckets: %+v", total)
	}
	if _, err := s.DailyActivity(ctx, start, start.AddDate(0, 0, 31)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected day cap, got %v", err)
	}
	if empty, err := s.DailyActivity(ctx, start, start); err != nil || len(empty) != 0 {
		t.Fatalf("empty interval: %+v, %v", empty, err)
	}
}
