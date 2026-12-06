package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestSupportDedupAcrossConnectionsAndRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "app.db")
	a, b := openTest(t, path), openTest(t, path)
	must(t, a.EnsureSupportSchema(ctx))
	must(t, b.EnsureSupportSchema(ctx))
	const report = "linha 1\nlinha 2"
	var ids [20]int64
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			var err error
			ids[i], err = []*Store{a, b}[i%2].SaveSupport(ctx, "bot", "chat", "event", report)
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for _, id := range ids {
		if id < 1 || id != ids[0] {
			t.Fatalf("dedup protocols %v", ids)
		}
	}
	must(t, a.Close())
	must(t, b.Close())
	c := openTest(t, path)
	must(t, c.EnsureSupportSchema(ctx))
	id, err := c.SaveSupport(ctx, "bot", "chat", "event", "other text")
	must(t, err)
	got, err := c.GetSupport(ctx, id)
	must(t, err)
	if id != ids[0] || got.Text != report || got.Status != SupportNew || got.CreatedAt.IsZero() {
		t.Fatalf("unexpected persisted report: %+v", got)
	}
	for _, parts := range [][2]string{{"other-bot", "chat"}, {"bot", "other-chat"}} {
		other, err := c.SaveSupport(ctx, parts[0], parts[1], "event", "other report")
		must(t, err)
		if other <= id {
			t.Fatalf("different source returned protocol %d <= %d", other, id)
		}
	}
	var events int
	must(t, c.db.QueryRowContext(ctx, `SELECT count(*) FROM credit_events`).Scan(&events))
	if events != 0 {
		t.Fatalf("support generated %d ledger events", events)
	}
}

func TestSupportListStatusValidationAndRateLimit(t *testing.T) {
	ctx := t.Context()
	s := openTest(t, filepath.Join(t.TempDir(), "app.db"))
	if id, err := s.SaveSupport(ctx, "bot", "chat", "event", "report"); id != 0 || err == nil {
		t.Fatalf("missing schema must fail without protocol: %d, %v", id, err)
	}
	must(t, s.EnsureSupportSchema(ctx))
	for _, text := range []string{"\u2003", "a\x00b", "\xff", strings.Repeat("é", MaxSupportTextRunes+1)} {
		if id, err := s.SaveSupport(ctx, "bot", "chat", "event", text); id != 0 || !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid text result: %d, %v", id, err)
		}
	}
	var ids []int64
	for i := range supportRateLimit {
		id, err := s.SaveSupport(ctx, "bot", "chat", fmt.Sprint(i), strings.Repeat("💬", MaxSupportTextRunes))
		must(t, err)
		ids = append(ids, id)
	}
	if id, err := s.SaveSupport(ctx, "bot", "chat", "overflow", "report"); id != 0 || !errors.Is(err, ErrSupportRateLimited) {
		t.Fatalf("expected rate limit, got %d, %v", id, err)
	}
	if id, err := s.SaveSupport(ctx, "bot", "chat", "0", ""); id != ids[0] || err != nil {
		t.Fatalf("dedup should precede limits: %d, %v", id, err)
	}
	must(t, s.UpdateSupportStatus(ctx, ids[1], SupportNew, SupportInReview))
	if err := s.UpdateSupportStatus(ctx, ids[1], SupportNew, SupportResolved); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale update: %v", err)
	}
	if err := s.UpdateSupportStatus(ctx, ids[len(ids)-1]+1, SupportNew, SupportResolved); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing update: %v", err)
	}
	inReview, err := s.ListSupport(ctx, SupportInReview, 0, 10)
	must(t, err)
	if len(inReview) != 1 || inReview[0].Protocol != ids[1] || inReview[0].Excerpt != strings.Repeat("💬", supportSummaryRunes)+"…" {
		t.Fatalf("wrong filtered summaries: %+v", inReview)
	}
	first, err := s.ListSupport(ctx, "", 0, 2)
	must(t, err)
	if len(first) != 2 || first[0].Protocol != ids[len(ids)-1] || first[1].Protocol != ids[len(ids)-2] {
		t.Fatalf("wrong first page: %+v", first)
	}
	older, err := s.ListSupport(ctx, "", first[1].Protocol, 2)
	must(t, err)
	if len(older) != 2 || older[0].Protocol != ids[len(ids)-3] || older[1].Protocol != ids[len(ids)-4] {
		t.Fatalf("wrong next page: %+v", older)
	}
	_, err = s.db.ExecContext(ctx, `UPDATE support_reports SET created_at=?`, nowMillis()-supportRateWindow.Milliseconds()-1000)
	must(t, err)
	_, err = s.SaveSupport(ctx, "bot", "chat", "after-window", "report")
	must(t, err)
}
