package bot

import (
	"context"
	"strings"
	"testing"
	"time"
)

type maintainedStore struct {
	*fakeStore
	reported map[string]bool
}

func (m *maintainedStore) Maintain(_ context.Context, now time.Time, ttl, warn time.Duration) (expired, delayed []Job, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.jobs {
		j := &m.jobs[i]
		age := now.Sub(j.QueuedAt)
		if ttl > 0 && age >= ttl && j.State == Queued {
			j.State = Expired
			m.credits++
			expired = append(expired, *j)
		} else if warn > 0 && age >= warn && (j.State == Queued || j.State == Processing) && !m.reported[j.ID] {
			m.reported[j.ID] = true
			delayed = append(delayed, *j)
		}
	}
	return expired, delayed, nil
}

func (m *maintainedStore) JobState(_ context.Context, id string) (State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.jobs {
		if j.ID == id {
			return j.State, nil
		}
	}
	return "", nil
}

func TestDelayNoticeOnceThenExpirationAndNoStaleNotice(t *testing.T) {
	s := &maintainedStore{fakeStore: &fakeStore{credits: 1}, reported: map[string]bool{}}
	f := &fakeTransport{}
	cfg := reasonableConfig()
	cfg.DelayNotice = 10 * time.Millisecond
	cfg.QueueTTL = 80 * time.Millisecond
	e := makeEngine(t, cfg, s, f, nil)
	handle(t, e, video("a", "queued"))
	// No worker is needed to test maintenance; run it directly so the job
	// remains queued until expiration. Drive durable checks with a fake clock.
	ctx := context.Background()
	j := s.jobs[0]
	_, delayed, _ := s.Maintain(ctx, j.QueuedAt.Add(40*time.Millisecond), cfg.QueueTTL, cfg.DelayNotice)
	if len(delayed) != 1 {
		t.Fatal("missing delay notice")
	}
	e.delay(ctx, s, delayed[0])
	_, repeated, _ := s.Maintain(ctx, j.QueuedAt.Add(50*time.Millisecond), cfg.QueueTTL, cfg.DelayNotice)
	if len(repeated) != 0 {
		t.Fatal("repeated delay notice")
	}
	expired, _, _ := s.Maintain(ctx, j.QueuedAt.Add(time.Second), cfg.QueueTTL, cfg.DelayNotice)
	if len(expired) != 1 || s.credits != 1 {
		t.Fatal("expiration did not release credit")
	}
	e.delay(ctx, s, delayed[0]) // stale candidate after terminal transition
	if len(f.texts) != 2 || !strings.Contains(f.texts[1], "demorando") || len(f.downloads) != 0 {
		t.Fatalf("unexpected notifications: %v", f.texts)
	}
}
