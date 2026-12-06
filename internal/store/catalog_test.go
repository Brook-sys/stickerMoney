package store

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestCatalogIngressAndRanking(t *testing.T) {
	ctx := t.Context()
	s := openTest(t, filepath.Join(t.TempDir(), "catalog.db"))
	_, err := s.RecordInbound(ctx, "legacy", "legacy", "legacy")
	must(t, err)
	in := InboundObservation{Bot: "bot", Chat: "opaque@lid", MessageID: "hello", DisplayName: "Érica A.", Phone: "+5511987654321"}
	fresh, err := s.TrackInbound(ctx, in)
	must(t, err)
	if !fresh {
		t.Fatal("new inbound not registered")
	}
	in.DisplayName = "duplicate cannot edit profile"
	fresh, err = s.TrackInbound(ctx, in)
	must(t, err)
	if fresh {
		t.Fatal("redelivery was treated as new")
	}
	p, err := s.ListCatalogUsers(ctx, CatalogQuery{Search: "éRICA", Filter: "nonpaying"})
	must(t, err)
	if len(p.Users) != 1 || p.MessagesSince.IsZero() {
		t.Fatalf("search: %+v", p)
	}
	u := p.Users[0]
	if u.MaskedPhone != "••••4321" || u.Available != 0 || u.Messages != 1 || u.Delivered != 0 || u.LastActivity.Before(p.MessagesSince) {
		t.Fatalf("tracked catalog row: %+v", u)
	}
	d, err := s.GetCatalogUser(ctx, u.ID)
	must(t, err)
	if d.Phone != "5511987654321" || d.CreditRevision != 0 || d.Chat != in.Chat {
		t.Fatalf("detail: %+v", d)
	}
	p, err = s.ListCatalogUsers(ctx, CatalogQuery{Search: "+5511987654321"})
	must(t, err)
	if len(p.Users) != 1 || p.Users[0].ID != u.ID {
		t.Fatalf("phone search: %+v", p)
	}
	_, err = s.TrackInbound(ctx, InboundObservation{Bot: "other", Chat: in.Chat, MessageID: in.MessageID})
	must(t, err)
	p, err = s.ListCatalogUsers(ctx, CatalogQuery{Sort: "messages", Ascending: true, Limit: 1, Offset: 1})
	must(t, err)
	if len(p.Users) != 1 || !p.HasNext || p.Users[0].ID != u.ID {
		t.Fatalf("stable rank: %+v", p)
	}
	fresh, err = s.TrackInbound(ctx, InboundObservation{Bot: "bot", Chat: in.Chat, MessageID: "video"})
	must(t, err)
	if !fresh {
		t.Fatal("video not fresh")
	}
	j := admitTest(t, s, in.Chat, "video")
	found, err := s.JobForMessage(ctx, "bot", in.Chat, "video")
	must(t, err)
	if found.ID != j.ID {
		t.Fatalf("wrong job for inbound: %+v", found)
	}
	if _, err := s.JobForMessage(ctx, "bot", in.Chat, "not-a-job"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown inbound: %v", err)
	}
	if j.State != JobQueued || j.Credit != CreditFree {
		t.Fatalf("tracking interfered with eligibility: %+v", j)
	}
	d, err = s.GetCatalogUser(ctx, u.ID)
	must(t, err)
	if d.Messages != 2 || d.Balance.Free != 1 || d.Reserved.Free != 1 {
		t.Fatalf("after admission: %+v", d)
	}
}

func TestCatalogRealSpendingAndRefunds(t *testing.T) {
	ctx := t.Context()
	s := openTest(t, filepath.Join(t.TempDir(), "catalog.db"))
	_, err := s.TrackInbound(ctx, InboundObservation{Bot: "bot", Chat: "buyer", MessageID: "hello"})
	must(t, err)
	p, err := s.ListCatalogUsers(ctx, CatalogQuery{})
	must(t, err)
	id := p.Users[0].ID
	_, err = s.SaveOffer(ctx, Offer{ID: "test", Name: "Teste", Credits: 1, PriceCents: 300, Active: true}, 0, "test")
	must(t, err)
	// Use verified local states to test what the report actually reconciles.
	for _, o := range []struct {
		id, provider, state string
		paidAt, refundedAt  int64
	}{
		{"paid", "mercadopago", "paid", 1, 0}, {"fully-refunded", "mercadopago", "refunded", 1, 2},
		{"reversed-before-approval", "mercadopago", "refunded", 0, 2}, {"pending", "mercadopago", "pending", 0, 0},
		{"fake", "fake", "paid", 1, 0}, {"sandbox", "mercadopago_test", "paid", 1, 0},
	} {
		_, err := s.db.ExecContext(ctx, `INSERT INTO orders(id,user_id,offer_id,offer_version,offer_name,credits,price_cents,currency,provider,state,created_at,paid_at,refunded_at) VALUES(?,?,'test',1,'Teste',1,300,'BRL',?,?,1,?,?)`, o.id, id, o.provider, o.state, o.paidAt, o.refundedAt)
		must(t, err)
	}
	d, err := s.GetCatalogUser(ctx, id)
	must(t, err)
	if len(d.Orders) != 6 || d.GrossCents != 600 || d.RefundedCents != 300 || d.NetCents != 300 {
		t.Fatalf("commercial summary: %+v", d)
	}
	p, err = s.ListCatalogUsers(ctx, CatalogQuery{Filter: "paying", Sort: "spend"})
	must(t, err)
	if len(p.Users) != 1 || p.Users[0].NetCents != 300 {
		t.Fatalf("paying filter: %+v", p)
	}
	_, err = s.db.ExecContext(ctx, `UPDATE orders SET state='refunded',refunded_at=3 WHERE id='paid'`)
	must(t, err)
	p, err = s.ListCatalogUsers(ctx, CatalogQuery{Filter: "nonpaying"})
	must(t, err)
	if len(p.Users) != 1 || p.Users[0].NetCents != 0 {
		t.Fatalf("fully refunded user: %+v", p)
	}
}

func TestManualAdjustmentIdempotencyAndReservationIsolation(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "catalog.db")
	s := openTest(t, path)
	other := openTest(t, path)
	_, err := s.TrackInbound(ctx, InboundObservation{Bot: "bot", Chat: "chat", MessageID: "hello"})
	must(t, err)
	p, err := s.ListCatalogUsers(ctx, CatalogQuery{})
	must(t, err)
	uid := p.Users[0].ID
	var wg sync.WaitGroup
	for _, db := range []*Store{s, other} {
		wg.Go(func() {
			a, err := db.ApplyCreditAdjustment(ctx, CreditAdjustment{Operation: "same-operation-id", Reason: "cortesia", UserID: uid, Delta: 3})
			if err != nil || a.Before != 0 || a.After != 3 {
				t.Errorf("adjustment replay: %+v %v", a, err)
			}
		})
	}
	wg.Wait()
	d, err := s.GetCatalogUser(ctx, uid)
	must(t, err)
	if len(d.Adjustments) != 1 || d.Balance.Manual != 3 || d.Balance.Free != 0 {
		t.Fatalf("duplicate adjustments: %+v", d)
	}
	apply := func(operation string, delta int64, detail CatalogDetail, want error) {
		t.Helper()
		_, err := s.ApplyCreditAdjustment(ctx, CreditAdjustment{Operation: operation, Reason: "teste", UserID: uid, Delta: delta, ExpectedBalance: detail.Available, CreditRevision: detail.CreditRevision})
		if !errors.Is(err, want) {
			t.Fatalf("adjustment %s: got %v want %v", operation, err, want)
		}
	}
	apply("negative-too-large", -4, d, ErrInvalid)
	apply("same-operation-id", 1, d, ErrConflict)
	j := admitTest(t, s, "chat", "free-one")
	if j.Credit != CreditFree {
		t.Fatalf("free should take precedence: %+v", j)
	}
	// A grant of 2 plus a reservation of 1 changes the preview balance.
	apply("stale-credit-adjustment", 1, d, ErrConflict)
	admitTest(t, s, "chat", "free-two")
	j = admitTest(t, s, "chat", "manual-reserve")
	d, err = s.GetCatalogUser(ctx, uid)
	must(t, err)
	if d.Balance.Manual != 2 || d.Reserved.Manual != 1 || d.Reserved.Free != 2 {
		t.Fatalf("wrong reservation origin: %+v", d)
	}
	apply("not-from-reserved", -3, d, ErrInvalid)
	apply("remove-only-available", -2, d, nil)
	must(t, s.CancelQueued(ctx, j.ID, "test"))
	d, err = s.GetCatalogUser(ctx, uid)
	must(t, err)
	if d.Balance.Manual != 1 || d.Reserved.Manual != 0 || d.Reserved.Free != 2 || d.GrossCents != 0 || len(d.Adjustments) != 2 {
		t.Fatalf("release did not restore manual balance: %+v", d)
	}
	j = admitTest(t, s, "chat", "returned-manual")
	must(t, s.CancelQueued(ctx, j.ID, "test"))
	apply("net-same-revision-changed", 1, d, ErrConflict)
	b, err := s.Balance(ctx, "bot", "chat")
	must(t, err)
	if b.Paid != 1 || b.Manual != 1 || b.Free != 0 {
		t.Fatalf("bot balance: %+v", b)
	}
	for range 3 {
		job, err := s.Claim(ctx)
		must(t, err)
		must(t, s.BeginSend(ctx, job.ID, job.Attempt, ""))
		must(t, s.Deliver(ctx, job.ID, job.Attempt, "out"))
		if job.MessageID == "free-two" {
			admitTest(t, s, "chat", "manual-to-deliver")
		}
	}
	d, err = s.GetCatalogUser(ctx, uid)
	must(t, err)
	stats, err := s.Stats(ctx, time.Now().Add(-time.Minute), time.Now().Add(time.Minute))
	must(t, err)
	if d.Delivered != 3 || d.Balance.Total() != 0 || stats.FreeDeliveries != 2 || stats.PaidDeliveries != 0 {
		t.Fatalf("incorrect delivery metrics: detail=%+v stats=%+v", d, stats)
	}
}
