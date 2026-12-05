package bot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeStore struct {
	mu       sync.Mutex
	jobs     []Job
	refused  map[Key]Decision
	credits  int
	capacity int
	lastChat string
}

func (s *fakeStore) Admit(_ context.Context, key Key, video Video) (Admission, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, j := range s.jobs {
		if j.Key == key {
			return Admission{Duplicate, j}, nil
		}
	}
	if decision, ok := s.refused[key]; ok {
		return Admission{Decision: decision}, nil
	}
	refuse := func(decision Decision) Admission {
		if s.refused == nil {
			s.refused = make(map[Key]Decision)
		}
		s.refused[key] = decision
		return Admission{Decision: decision}
	}
	var pending int
	for _, j := range s.jobs {
		if j.State == Queued || j.State == Processing || j.State == Sending {
			pending++
		}
	}
	if s.capacity > 0 && pending >= s.capacity {
		return refuse(QueueFull), nil
	}
	if s.credits == 0 {
		return refuse(NoCredit), nil
	}
	s.credits--
	job := Job{ID: fmt.Sprint(len(s.jobs) + 1), Key: key, Video: video, State: Queued, QueuedAt: time.Now()}
	s.jobs = append(s.jobs, job)
	return Admission{Accepted, job}, nil
}

func (s *fakeStore) Balance(context.Context, Key) (Credit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Credit{Free: s.credits}, nil
}

func (s *fakeStore) Status(_ context.Context, key Key) (Job, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.jobs) - 1; i >= 0; i-- {
		j := s.jobs[i]
		if j.AccountID == key.AccountID && j.ChatID == key.ChatID {
			return j, true, nil
		}
	}
	return Job{}, false, nil
}

func (s *fakeStore) Claim(context.Context) (Job, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	busy := map[string]bool{}
	for _, j := range s.jobs {
		if j.State == Processing || j.State == Sending {
			busy[j.ChatID] = true
		}
	}
	idx := -1
	for i, j := range s.jobs {
		if j.State == Queued && !busy[j.ChatID] {
			if idx < 0 {
				idx = i
			}
			if j.ChatID != s.lastChat {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		return Job{}, false, nil
	}
	s.jobs[idx].State = Processing
	s.lastChat = s.jobs[idx].ChatID
	return s.jobs[idx], true, nil
}

func (s *fakeStore) BeginSend(_ context.Context, id string) error {
	return s.set(id, Processing, Sending)
}

func (s *fakeStore) Complete(ctx context.Context, id string, c Completion) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if c.State == Failed || c.State == Delivered {
		err := s.set(id, Sending, c.State)
		if err != nil && c.State == Failed {
			return s.set(id, Processing, c.State)
		}
		return err
	}
	return s.set(id, Sending, c.State)
}

func (s *fakeStore) set(id string, from, to State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, job := range s.jobs {
		if job.ID == id && job.State == from {
			s.jobs[i].State = to
			if to == Failed || to == Canceled {
				s.credits++
			}
			return nil
		}
	}
	return errors.New("unexpected transition")
}

func (s *fakeStore) CancelQueued(_ context.Context, key Key) (Job, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.jobs) - 1; i >= 0; i-- {
		j := &s.jobs[i]
		if j.AccountID == key.AccountID && j.ChatID == key.ChatID && j.State == Queued {
			j.State = Canceled
			s.credits++
			return *j, true, nil
		}
	}
	return Job{}, false, nil
}

type fakeTransport struct {
	mu        sync.Mutex
	texts     []string
	replies   []Key
	downloads []Key
	sends     []Key
	download  func(context.Context, Key) ([]byte, error)
	send      func(context.Context, Key) (SendResult, error)
}

func (f *fakeTransport) Download(ctx context.Context, k Key, _ Video, _ int64) ([]byte, error) {
	f.mu.Lock()
	f.downloads = append(f.downloads, k)
	f.mu.Unlock()
	if f.download != nil {
		return f.download(ctx, k)
	}
	return []byte{1}, nil
}

func (f *fakeTransport) SendSticker(ctx context.Context, k Key, _ Sticker) (SendResult, error) {
	f.mu.Lock()
	f.sends = append(f.sends, k)
	f.mu.Unlock()
	if f.send != nil {
		return f.send(ctx, k)
	}
	return SendResult{Delivery: Sent, Ref: "sent"}, nil
}

func (f *fakeTransport) SendText(_ context.Context, k Key, msg string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.texts = append(f.texts, msg)
	f.replies = append(f.replies, k)
	return nil
}

func video(chat, id string) Event {
	return Event{Key: Key{"account", chat, id}, Private: true, Video: &Video{Ref: id, MIME: "video/mp4", SizeBytes: 5}}
}

func reasonableConfig() Config {
	cfg := DefaultConfig()
	cfg.PollInterval = 5 * time.Millisecond
	cfg.CallTimeout = time.Second
	return cfg
}

func makeEngine(t *testing.T, cfg Config, s Store, f *fakeTransport, shop Shop) *Engine {
	t.Helper()
	e, err := New(cfg, s, f, ConvertFunc(func(context.Context, []byte) (Sticker, error) {
		return Sticker{WebP: []byte{1}, Opus: []byte{2}, Seconds: 5, Cut: true}, nil
	}), shop)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func handle(t *testing.T, e *Engine, events ...Event) {
	t.Helper()
	if err := e.HandleBatch(context.Background(), events); err != nil {
		t.Fatal(err)
	}
}

func start(t *testing.T, e *Engine) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx) }()
	stop := sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Error("worker did not stop")
		}
	})
	t.Cleanup(stop)
	return stop
}

func await(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for !condition() {
		select {
		case <-deadline:
			t.Fatal("condition did not become true")
		case <-tick.C:
		}
	}
}

func TestBatchReservesPerVideoAndNeverDownloadsRefused(t *testing.T) {
	for _, credits := range []int{10, 30} {
		t.Run(fmt.Sprint(credits), func(t *testing.T) {
			s, f := &fakeStore{credits: credits}, &fakeTransport{}
			e := makeEngine(t, reasonableConfig(), s, f, nil)
			events := make([]Event, 30)
			for i := range events {
				events[i] = video("a", fmt.Sprint(i))
			}
			handle(t, e, events...)
			if len(f.texts) != 1 || (credits == 10 && !strings.Contains(f.texts[0], "Sem créditos")) {
				t.Fatalf("unexpected batch response: %v", f.texts)
			}
			if credits == 10 && f.replies[0] != events[10].Key {
				t.Fatalf("should quote first refusal, got %v", f.replies)
			}
			handle(t, e, events[0]) // replay before the workers start
			stop := start(t, e)
			await(t, func() bool {
				s.mu.Lock()
				defer s.mu.Unlock()
				return len(s.jobs) == credits && s.jobs[credits-1].State == Delivered
			})
			stop()
			if len(f.downloads) != credits || len(f.sends) != credits || s.credits != 0 {
				t.Fatalf("downloads %d, sends %d, balance %d", len(f.downloads), len(f.sends), s.credits)
			}
			if len(f.texts) != credits+2 || !strings.Contains(f.texts[2], "5 segundos") {
				t.Fatalf("unexpected cut notices: %v", f.texts)
			}
			if credits == 10 {
				// Recharge and replay an old refusal: only a new message is admitted.
				s.credits++
				e2 := makeEngine(t, reasonableConfig(), s, f, nil)
				handle(t, e2, events[10], video("a", "reenvio"))
				if len(s.jobs) != 11 || s.jobs[10].MessageID != "reenvio" {
					t.Fatalf("replayed refusal was admitted: %+v", s.jobs)
				}
			}
		})
	}
}

func TestFairWorkersAndIgnoredEvents(t *testing.T) {
	s, f := &fakeStore{credits: 5}, &fakeTransport{}
	blocks := make(chan struct{})
	f.download = func(ctx context.Context, key Key) ([]byte, error) {
		if key.ChatID == "a" {
			select {
			case <-blocks:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return []byte{1}, nil
	}
	cfg := reasonableConfig()
	cfg.Workers = 2
	e := makeEngine(t, cfg, s, f, nil)
	group, self, invalid := video("a", "g"), video("a", "s"), video("a", "bad")
	group.Private = false
	self.FromSelf = true
	invalid.Video.SizeBytes = cfg.MaxInputBytes + 1
	handle(t, e, group, self, invalid, video("a", "a1"), video("a", "a2"), video("b", "b1"))
	start(t, e)
	await(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.jobs) == 3 && s.jobs[0].State == Processing && s.jobs[2].State == Delivered
	})
	s.mu.Lock()
	state := s.jobs[1].State
	s.mu.Unlock()
	if state != Queued {
		t.Errorf("second job for same chat should wait, got %s", state)
	}
	close(blocks)
}

func TestCancellationDuringSendIsUncertainAndNotRetried(t *testing.T) {
	s, f := &fakeStore{credits: 1}, &fakeTransport{}
	sending := make(chan struct{}, 1)
	f.send = func(ctx context.Context, _ Key) (SendResult, error) {
		sending <- struct{}{}
		<-ctx.Done()
		return SendResult{Ref: "maybe"}, ctx.Err()
	}
	e := makeEngine(t, reasonableConfig(), s, f, nil)
	event := video("a", "1")
	handle(t, e, event)
	stop := start(t, e)
	select {
	case <-sending:
	case <-time.After(time.Second):
		t.Fatal("send did not start")
	}
	stop()
	if s.jobs[0].State != Uncertain || s.credits != 0 || len(f.sends) != 1 {
		t.Fatalf("got jobs %+v, balance %d, sends %d", s.jobs, s.credits, len(f.sends))
	}
	// Simulate a restart against the same durable queue.
	e2 := makeEngine(t, reasonableConfig(), s, f, nil)
	handle(t, e2, event)
	if !strings.Contains(strings.ToLower(f.texts[len(f.texts)-1]), "em verificação") {
		t.Fatalf("replay didn't return uncertain status: %v", f.texts)
	}
	start(t, e2)()
	if len(f.sends) != 1 {
		t.Fatal("uncertain send was retried")
	}
}

func TestCommandsCancelAndCapacity(t *testing.T) {
	s, f := &fakeStore{credits: 2, capacity: 1}, &fakeTransport{}
	shop := BuyFunc(func(_ context.Context, k Key, selection string) (string, error) {
		if k.MessageID != "buy" || selection != "dez:1" {
			return "", errors.New("wrong selection or message key")
		}
		return "Pacote simulado", nil
	})
	e := makeEngine(t, reasonableConfig(), s, f, shop)
	handle(t, e, video("a", "1"), video("a", "2"))
	cmd := func(id, text string) { handle(t, e, Event{Key: Key{"account", "a", id}, Private: true, Text: text}) }
	cmd("state", "/STATUS")
	cmd("cancel", "cancelar")
	cmd("balance", "saldo")
	cmd("buy", " /COMPRAR   dez:1 ")
	cmd("help", "ajuda")
	e.StopAdmissions()
	cmd("paused", "comprar")
	checks := []string{"Fila cheia", "Na fila", "Cancelei", "Grátis: 2", "Pacote simulado", "O que você quer fazer?", "pausadas"}
	for i, fragment := range checks {
		if len(f.texts) <= i || !strings.Contains(f.texts[i], fragment) {
			t.Fatalf("response %d should contain %q: %v", i, fragment, f.texts)
		}
	}
	if len(f.downloads) != 0 || s.jobs[0].State != Canceled || s.credits != 2 {
		t.Fatal("unexpected cancellation result")
	}
}

func TestProvenFailureReleases(t *testing.T) {
	for _, send := range []bool{false, true} {
		s, f := &fakeStore{credits: 1}, &fakeTransport{}
		if send {
			f.send = func(context.Context, Key) (SendResult, error) {
				return SendResult{Delivery: NotSent}, errors.New("rejected")
			}
		} else {
			f.download = func(context.Context, Key) ([]byte, error) { return nil, ErrInvalidMedia }
		}
		e := makeEngine(t, reasonableConfig(), s, f, nil)
		handle(t, e, video("a", "one"))
		stop := start(t, e)
		await(t, func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.jobs[0].State == Failed
		})
		stop()
		if s.credits != 1 || (!send && len(f.sends) != 0) {
			t.Fatalf("balance %d sends %d", s.credits, len(f.sends))
		}
	}
}
