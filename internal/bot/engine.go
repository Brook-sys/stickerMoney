package bot

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

type Config struct {
	// Workers is explicit: zero pauses new conversions and purchases.
	Workers               int
	MaxInputBytes         int64
	PollInterval          time.Duration
	JobTimeout            time.Duration
	CallTimeout           time.Duration
	QueueTTL, DelayNotice time.Duration
	Support               string
	SaveSupport           func(context.Context, Key, string) (int64, error)
	Advanced              bool
	MediaCompatibility    bool
	// OnError receives fixed operational categories from workers. It must be
	// safe for concurrent calls and return promptly.
	OnError func(error)
	// Observe runs once after a worker completion is committed. It returns true
	// only if an error diagnostic was saved for technical review. It must be
	// safe for concurrent calls and return promptly; it is not a durable outbox.
	Observe func(Observation) bool
}

func DefaultConfig() Config {
	return Config{
		Workers: 1, MaxInputBytes: 16 << 20, PollInterval: time.Second,
		JobTimeout: 60 * time.Second, CallTimeout: 5 * time.Second,
		QueueTTL: 15 * time.Minute, DelayNotice: 30 * time.Second,
	}
}

type Engine struct {
	cfg       Config
	store     Store
	transport Transport
	converter Converter
	shop      Shop
	wake      chan struct{}
	started   atomic.Bool
	stopping  atomic.Bool
	// A bounded lock set orders acknowledgements and notices against the
	// send boundary without holding locks across media network or conversion.
	chats         [64]chan struct{}
	interactiveMu sync.Mutex
	interactive   map[interactiveKey]interactiveSession
}

func New(cfg Config, store Store, transport Transport, converter Converter, shop Shop) (*Engine, error) {
	if store == nil || transport == nil || (cfg.Workers > 0 && converter == nil) {
		return nil, errors.New("bot: missing dependency")
	}
	if cfg.Workers < 0 || cfg.MaxInputBytes < 0 || cfg.PollInterval < 0 ||
		cfg.JobTimeout < 0 || cfg.CallTimeout < 0 || cfg.QueueTTL < 0 || cfg.DelayNotice < 0 {
		return nil, errors.New("bot: negative limit")
	}
	d := DefaultConfig()
	if cfg.MaxInputBytes == 0 {
		cfg.MaxInputBytes = d.MaxInputBytes
	}
	if cfg.PollInterval == 0 {
		cfg.PollInterval = d.PollInterval
	}
	if cfg.JobTimeout == 0 {
		cfg.JobTimeout = d.JobTimeout
	}
	if cfg.CallTimeout == 0 {
		cfg.CallTimeout = d.CallTimeout
	}
	e := &Engine{cfg: cfg, store: store, transport: transport, converter: converter, shop: shop, wake: make(chan struct{}, cfg.Workers)}
	for i := range e.chats {
		e.chats[i] = make(chan struct{}, 1)
	}
	return e, nil
}

// StopAdmissions suspends videos and purchases, but allows text commands and
// lets workers continue draining the store. Cancel Run's context after the
// caller's drain deadline; recover unfinished work before starting a new Run.
func (e *Engine) StopAdmissions() { e.stopping.Store(true) }

// Run services the durable queue until ctx is canceled. It may be called once.
// The caller should recover durable state before Run and stop admissions before
// initiating shutdown. Dependencies must observe context deadlines.
func (e *Engine) Run(ctx context.Context) error {
	if !e.started.CompareAndSwap(false, true) {
		return errors.New("bot: engine already started")
	}
	var workers sync.WaitGroup
	for i := 0; i < e.cfg.Workers; i++ {
		workers.Add(1)
		go func() { defer workers.Done(); e.worker(ctx) }()
	}
	if m, ok := e.store.(Maintenance); ok && (e.cfg.QueueTTL > 0 || e.cfg.DelayNotice > 0) {
		workers.Add(1)
		go func() { defer workers.Done(); e.maintain(ctx, m) }()
	}
	<-ctx.Done()
	e.StopAdmissions()
	workers.Wait()
	return nil
}

func (e *Engine) signal() {
	for range cap(e.wake) {
		select {
		case e.wake <- struct{}{}:
		default:
			return
		}
	}
}

func (e *Engine) lockChat(ctx context.Context, key Key) (func(), error) {
	var h uint32 = 2166136261
	for _, s := range []string{key.AccountID, "\x00", key.ChatID} {
		for i := 0; i < len(s); i++ {
			h = (h ^ uint32(s[i])) * 16777619
		}
	}
	l := e.chats[h%uint32(len(e.chats))]
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case l <- struct{}{}:
		return func() { <-l }, nil
	}
}

func (e *Engine) text(ctx context.Context, k Key, msg string) error {
	ctx, cancel := context.WithTimeout(ctx, e.cfg.CallTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	return e.transport.SendText(ctx, k, msg)
}

func (e *Engine) report(stage string) {
	if e.cfg.OnError != nil {
		e.cfg.OnError(fmt.Errorf("bot: %s", stage))
	}
}
