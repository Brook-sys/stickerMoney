package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func openTest(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func admitTest(t *testing.T, s *Store, chat, id string) Job {
	t.Helper()
	j, dup, err := s.Admit(context.Background(), Admission{Bot: "bot", Chat: chat, MessageID: id, InputRef: "locator", MaxJobs: 30})
	if err != nil || dup || j.State != JobQueued {
		t.Fatalf("admit: %+v, duplicate=%v, err=%v", j, dup, err)
	}
	return j
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentAdmissionDedupAndCredits(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "db?#%.sqlite")
	stores := []*Store{openTest(t, p), openTest(t, p)}
	var accepted, rejected, dups atomic.Int32
	var wg sync.WaitGroup
	for i := range 60 {
		wg.Go(func() {
			j, dup, err := stores[i%2].Admit(ctx, Admission{Bot: "bot", Chat: "chat", MessageID: fmt.Sprint(i % 30), InputRef: "locator"})
			if err != nil {
				t.Error(err)
				return
			}
			if dup {
				dups.Add(1)
				return
			}
			switch {
			case j.State == JobQueued && j.Credit == CreditFree:
				accepted.Add(1)
			case j.State == JobRejected && j.Reason == RejectNoCredit && j.InputRef == "":
				rejected.Add(1)
			default:
				t.Errorf("unexpected job %+v", j)
			}
		})
	}
	wg.Wait()
	if accepted.Load() != 2 || rejected.Load() != 28 || dups.Load() != 30 {
		t.Fatalf("admission %d/%d/%d", accepted.Load(), rejected.Load(), dups.Load())
	}
	b, err := stores[0].Balance(ctx, "bot", "chat")
	must(t, err)
	if b.Free != 0 || b.Paid != 0 {
		t.Fatalf("balance %+v", b)
	}
}

func TestConcurrentClaimsFairnessAndCapacity(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "store.sqlite")
	s := openTest(t, p)
	other := openTest(t, p)
	first := admitTest(t, s, "A", "1")
	second := admitTest(t, s, "A", "2")
	third := admitTest(t, s, "B", "1")
	full, dup, err := s.Admit(ctx, Admission{Bot: "bot", Chat: "C", MessageID: "1", MaxJobs: 3, InputRef: "must not retain"})
	must(t, err)
	if full.Reason != RejectCapacity || dup || full.InputRef != "" {
		t.Fatalf("full: %+v %v", full, dup)
	}
	var wg sync.WaitGroup
	var hits atomic.Int32
	for i := range 12 {
		wg.Go(func() {
			db := s
			if i%2 == 0 {
				db = other
			}
			j, err := db.Claim(ctx)
			if errors.Is(err, ErrNotFound) {
				return
			}
			if err != nil {
				t.Error(err)
				return
			}
			if j.ID != first.ID && j.ID != third.ID {
				t.Errorf("claimed unexpected job %+v", j)
			}
			hits.Add(1)
		})
	}
	wg.Wait()
	if hits.Load() != 2 {
		t.Fatalf("claims=%d", hits.Load())
	}
	must(t, s.Fail(ctx, first.ID, 1, "invalid_media"))
	must(t, s.Fail(ctx, third.ID, 1, "invalid_media"))
	b2 := admitTest(t, s, "B", "2")
	j, err := s.Claim(ctx)
	must(t, err)
	if j.ID != second.ID && j.ID != b2.ID {
		t.Fatalf("claimed %+v", j)
	}
	// C never claimed, so even a newly admitted C job outranks pending A/B.
	must(t, s.Fail(ctx, j.ID, j.Attempt, "invalid_media"))
	c := admitTest(t, s, "C", "2")
	j, err = s.Claim(ctx)
	must(t, err)
	if j.ID != c.ID {
		t.Fatalf("fairness claimed %+v, want %d", j, c.ID)
	}
	full, dup, err = s.Admit(ctx, Admission{Bot: "bot", Chat: "C", MessageID: "1"})
	must(t, err)
	if !dup || full.State != JobRejected {
		t.Fatalf("rejected replay: %+v %v", full, dup)
	}
}

func TestRecoveryFencesStaleWorkerAndClearsLocator(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "store.sqlite")
	s := openTest(t, p)
	a := admitTest(t, s, "A", "1")
	b := admitTest(t, s, "B", "1")
	_, err := s.Claim(ctx)
	must(t, err)
	_, err = s.Claim(ctx)
	must(t, err)
	must(t, s.BeginSend(ctx, b.ID, 1, "transport-reference"))
	if err := s.BeginSend(ctx, b.ID, 1, "transport-reference"); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate send: %v", err)
	}
	must(t, s.Close())
	s = openTest(t, p)
	r, err := s.Recover(ctx, 2)
	must(t, err)
	if r.Requeued != 1 || r.Uncertain != 1 {
		t.Fatalf("recover: %+v", r)
	}
	j, err := s.GetJob(ctx, b.ID)
	must(t, err)
	if j.State != JobUncertain || j.InputRef != "" || j.OutputRef != "transport-reference" {
		t.Fatalf("uncertain: %+v", j)
	}
	j, err = s.Claim(ctx)
	must(t, err)
	if j.ID != a.ID || j.Attempt != 2 || j.InputRef != "locator" {
		t.Fatalf("retry: %+v", j)
	}
	if err := s.Fail(ctx, a.ID, 1, "stale"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale fail: %v", err)
	}
	if _, err := s.Claim(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("uncertain retried: %v", err)
	}
	must(t, s.BeginSend(ctx, a.ID, 2, "a-ref"))
	must(t, s.Deliver(ctx, a.ID, 2, "a-ref"))
	must(t, s.Deliver(ctx, a.ID, 2, "a-ref"))
	must(t, s.ResolveUncertain(ctx, b.ID, false, "manual_release"))
	must(t, s.ResolveUncertain(ctx, b.ID, false, "manual_release"))
	if err := s.ResolveUncertain(ctx, b.ID, true, "late_ack"); !errors.Is(err, ErrConflict) {
		t.Fatalf("settled twice: %v", err)
	}
	after, err := s.GetJob(ctx, a.ID)
	must(t, err)
	if after.InputRef != "" {
		t.Fatalf("terminal locator: %+v", after)
	}
	ba, err := s.Balance(ctx, "bot", "A")
	must(t, err)
	bb, err := s.Balance(ctx, "bot", "B")
	must(t, err)
	if ba.Free != 1 || bb.Free != 2 {
		t.Fatalf("settled balances %+v %+v", ba, bb)
	}
}

func TestOrderFreezeGrantExactlyOnceAndStats(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "db.sqlite")
	s := openTest(t, p)
	start := time.Now().Add(-time.Second)
	offer, err := s.SaveOffer(ctx, Offer{ID: "starter", Name: "Starter", Active: true, Credits: 10, PriceCents: 300}, 0, "admin")
	must(t, err)
	n := NewOrder{ID: "order", Bot: "bot", Chat: "chat", OfferID: offer.ID, OfferVersion: offer.Version, Provider: "fake"}
	o, err := s.CreateOrder(ctx, n)
	must(t, err)
	offer.PriceCents = 400
	offer.Credits = 20
	_, err = s.SaveOffer(ctx, offer, offer.Version, "admin")
	must(t, err)
	n.ID = "stale"
	if _, err := s.CreateOrder(ctx, n); !errors.Is(err, ErrStaleOffer) {
		t.Fatalf("stale: %v", err)
	}
	must(t, s.BindPayment(ctx, o.ID, "ref"))
	must(t, s.ExpireOrder(ctx, o.ID))
	must(t, s.SetSalesPaused(ctx, true))
	pay := Payment{OrderID: o.ID, Provider: "fake", ProviderRef: "ref", AmountCents: 400, Currency: "BRL"}
	if _, err := s.ConfirmPayment(ctx, pay); !errors.Is(err, ErrPaymentMismatch) {
		t.Fatalf("bad amount: %v", err)
	}
	pay.AmountCents = 300
	must(t, s.Close())
	s = openTest(t, p)
	other := openTest(t, p)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			db := s
			if i%2 == 0 {
				db = other
			}
			paid, err := db.ConfirmPayment(ctx, pay)
			if err != nil || paid.State != OrderPaid || paid.Credits != 10 || paid.PriceCents != 300 {
				t.Errorf("confirm: %+v %v", paid, err)
			}
		})
	}
	wg.Wait()
	balance, err := s.Balance(ctx, "bot", "chat")
	must(t, err)
	if balance != (Balance{Free: 2, Paid: 10}) {
		t.Fatalf("balance %+v", balance)
	}
	for i := range 3 {
		j := admitTest(t, s, "chat", fmt.Sprint(i))
		if (i < 2 && j.Credit != CreditFree) || (i == 2 && j.Credit != CreditPaid) {
			t.Fatalf("credit order %+v", j)
		}
		_, err := s.Claim(ctx)
		must(t, err)
		must(t, s.BeginSend(ctx, j.ID, 1, ""))
		must(t, s.Deliver(ctx, j.ID, 1, "out"))
	}
	must(t, s.RecordRefund(ctx, pay))
	must(t, s.RecordRefund(ctx, pay))
	fresh, err := s.RecordInbound(ctx, "bot", "chat", "0")
	must(t, err)
	if fresh {
		t.Fatal("duplicate inbound")
	}
	st, err := s.Stats(ctx, start, time.Now().Add(time.Second))
	must(t, err)
	if st.People != 1 || st.NewPeople != 1 || st.Buyers != 1 || st.Purchases != 1 || st.GrossCents != 300 || st.Refunds != 1 || st.RefundedCents != 300 || st.FreeDeliveries != 2 || st.PaidDeliveries != 1 || st.PaidWithoutGrant != 0 {
		t.Fatalf("stats %+v", st)
	}
}

func TestSalesCompareAndAudit(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, filepath.Join(t.TempDir(), "db.sqlite"))
	must(t, s.CompareSalesPaused(ctx, false, true, "operator"))
	if err := s.CompareSalesPaused(ctx, false, false, "stale"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale sales change: %v", err)
	}
	must(t, s.CompareSalesPaused(ctx, true, true, "no-op"))
	paused, err := s.SalesPaused(ctx)
	must(t, err)
	if !paused {
		t.Fatal("sales unexpectedly enabled")
	}
	var actor string
	var rows int
	must(t, s.db.QueryRowContext(ctx, `SELECT COUNT(*), MIN(actor) FROM sales_audit`).Scan(&rows, &actor))
	if rows != 1 || actor != "operator" {
		t.Fatalf("audit: rows=%d actor=%q", rows, actor)
	}
}

func TestCancelOldestQueuedWhileProcessing(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, filepath.Join(t.TempDir(), "db.sqlite"))
	a := admitTest(t, s, "A", "1")
	b := admitTest(t, s, "A", "2")
	_, err := s.Claim(ctx)
	must(t, err)
	j, err := s.CancelQueuedForUser(ctx, "bot", "A", "cancelled")
	must(t, err)
	if j.ID != b.ID || j.InputRef != "" {
		t.Fatalf("cancelled %+v", j)
	}
	if _, err := s.CancelQueuedForUser(ctx, "bot", "A", "cancelled"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel in-flight: %v", err)
	}
	jobs, err := s.DelayedJobs(ctx, time.Now().Add(time.Second), 10)
	must(t, err)
	if len(jobs) != 1 || jobs[0].ID != a.ID || jobs[0].InputRef != "" {
		t.Fatalf("notice candidates: %+v", jobs)
	}
}

func TestDelayCancelExpiryAndStageMetrics(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "db.sqlite")
	s := openTest(t, p)
	a := admitTest(t, s, "A", "1")
	b := admitTest(t, s, "A", "2")
	cutoff := time.Now().Add(time.Second)
	claimed, err := s.ClaimDelayNotice(ctx, a.ID, cutoff)
	must(t, err)
	if !claimed {
		t.Fatal("notice not claimed")
	}
	must(t, s.Close())
	s = openTest(t, p)
	claimed, err = s.ClaimDelayNotice(ctx, a.ID, cutoff)
	must(t, err)
	if claimed {
		t.Fatal("notice duplicated after reopen")
	}
	j, err := s.RecentJob(ctx, "bot", "A")
	must(t, err)
	if j.ID != b.ID {
		t.Fatalf("recent %+v", j)
	}
	must(t, s.CancelQueued(ctx, b.ID, "cancelled"))
	must(t, s.CancelQueued(ctx, b.ID, "cancelled"))
	expired, err := s.ExpireQueued(ctx, cutoff)
	must(t, err)
	if len(expired) != 1 || expired[0].ID != a.ID || expired[0].InputRef != "" {
		t.Fatalf("expired %+v", expired)
	}
	c := admitTest(t, s, "A", "3")
	_, err = s.Claim(ctx)
	must(t, err)
	cpu := 2 * time.Second
	peak := int64(1024)
	m := StageMetric{JobID: c.ID, Attempt: 1, Stage: "convert", Outcome: "ok", Wall: time.Second, CPU: &cpu, PeakBytes: &peak}
	must(t, s.RecordStage(ctx, m))
	must(t, s.RecordStage(ctx, m))
	must(t, s.Close())
	s = openTest(t, p)
	metrics, err := s.StageMetrics(ctx, cutoff.Add(-time.Minute), cutoff, 10)
	must(t, err)
	if len(metrics) != 1 || metrics[0].CPU == nil || *metrics[0].CPU != cpu || metrics[0].PeakBytes == nil || *metrics[0].PeakBytes != peak {
		t.Fatalf("metrics %+v", metrics)
	}
	n, err := s.PruneStageMetrics(ctx, cutoff, 10)
	must(t, err)
	if n != 1 {
		t.Fatalf("pruned=%d", n)
	}
}
