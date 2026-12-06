package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/Brook-sys/stickerMoney/internal/admin"
	"github.com/Brook-sys/stickerMoney/internal/capacity"
	"github.com/Brook-sys/stickerMoney/internal/store"
)

type panelWithSupport struct {
	panelStore
	admin.SupportStore
}

type panelPhoto struct{ p panelStore }

type panelWithPhoto struct {
	panelStore
	panelPhoto
}

type panelWithSupportAndPhoto struct {
	panelWithSupport
	panelPhoto
}

func makePanel(cfg settings, p panelStore) (*admin.Handler, error) {
	var source admin.Store = p
	if os.Getenv("STICKER_SUPPORT_INBOX") == "1" {
		withSupport := panelWithSupport{panelStore: p, SupportStore: p.db}
		source = withSupport
		if p.photo != nil {
			source = panelWithSupportAndPhoto{withSupport, panelPhoto{p}}
		}
	} else if p.photo != nil {
		source = panelWithPhoto{p, panelPhoto{p}}
	}
	return admin.New(admin.Config{Username: "admin", Password: cfg.adminPassword, Origin: cfg.adminOrigin, BehindTLSProxy: true, PrivateHTTP: cfg.adminPrivate, PaymentMode: cfg.provider, EnableCreditWrites: os.Getenv("STICKER_ADMIN_CREDIT_WRITES") == "1"}, source)
}

// runPanel previews the isolated simulated database without a WhatsApp session.
func runPanel(ctx context.Context, state string) error {
	cfg, err := config(state, func(key string) string {
		switch key {
		case "STICKER_PAYMENT":
			return "off"
		case "STICKER_ACCEPT_PUBLIC":
			return "1"
		case "STICKER_WEBHOOK_ADDR":
			return ""
		default:
			return os.Getenv(key)
		}
	})
	if err != nil {
		return err
	}
	if cfg.adminAddr == "" {
		return errors.New("configure STICKER_ADMIN_ADDR para abrir o painel")
	}
	unlock, err := lockState(state)
	if err != nil {
		return err
	}
	defer unlock()
	db, err := store.Open(ctx, filepath.Join(state, databaseName("fake")))
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.EnsureSupportSchema(ctx); err != nil {
		return err
	}
	if err := (appStore{db: db}).start(ctx); err != nil {
		return err
	}
	h, err := makePanel(cfg, panelStore{db: db, connected: func() bool { return false }, samples: &resourceSamples{}})
	if err != nil {
		return err
	}
	failures := make(chan error, 1)
	stop, err := listener(ctx, cfg.adminAddr, h, failures)
	if err != nil {
		return err
	}
	defer stop()
	select {
	case <-ctx.Done():
		return nil
	case err := <-failures:
		return err
	}
}

type panelStore struct {
	db        *store.Store
	state     string
	workers   int
	connected func() bool
	samples   *resourceSamples
	photo     func(context.Context, string, string) ([]byte, string, error)
}

func (p panelStore) ListMediaDiagnostics(ctx context.Context, q store.MediaDiagnosticQuery) ([]store.MediaDiagnostic, error) {
	return p.db.ListMediaDiagnostics(ctx, q)
}

func (p panelStore) ListCatalogUsers(ctx context.Context, q store.CatalogQuery) (store.CatalogPage, error) {
	return p.db.ListCatalogUsers(ctx, q)
}

func (p panelStore) GetCatalogUser(ctx context.Context, id int64) (store.CatalogDetail, error) {
	return p.db.GetCatalogUser(ctx, id)
}

func (p panelStore) ApplyCreditAdjustment(ctx context.Context, a store.CreditAdjustment) (store.CreditAudit, error) {
	return p.db.ApplyCreditAdjustment(ctx, a)
}

func (photo panelPhoto) CatalogPhoto(ctx context.Context, id int64) ([]byte, string, error) {
	p := photo.p
	account, chat, err := p.db.CatalogPhotoTarget(ctx, id)
	if err != nil {
		return nil, "", err
	}
	return p.photo(ctx, account, chat)
}

type resourceSamples struct {
	mu   sync.Mutex
	last capacity.Snapshot
}

func cvOffer(o store.Offer) admin.Offer {
	return admin.Offer{ID: o.ID, Version: int64(o.Version), Name: o.Name, PriceCents: o.PriceCents, Credits: int64(o.Credits), SortOrder: int64(o.Position), Active: o.Active}
}
func (p panelStore) ListOffers(ctx context.Context) ([]admin.Offer, error) {
	rows, err := p.db.ListOffers(ctx, false)
	out := make([]admin.Offer, 0, len(rows))
	for _, o := range rows {
		out = append(out, cvOffer(o))
	}
	return out, err
}
func (p panelStore) ApplyOfferChange(ctx context.Context, c admin.OfferChange) error {
	o := c.After
	if c.Before == nil {
		var b [6]byte
		if _, err := rand.Read(b[:]); err != nil {
			return err
		}
		o.ID = hex.EncodeToString(b[:])
		o.Version = 0
	}
	_, err := p.db.SaveOffer(ctx, store.Offer{ID: o.ID, Name: o.Name, PriceCents: o.PriceCents, Credits: int(o.Credits), Position: int(o.SortOrder), Active: o.Active}, int(o.Version), c.Actor)
	if errors.Is(err, store.ErrConflict) {
		return admin.ErrConflict
	}
	return err
}
func (p panelStore) SalesPaused(ctx context.Context) (bool, error) { return p.db.SalesPaused(ctx) }
func (p panelStore) ApplySalesChange(ctx context.Context, c admin.SalesChange) error {
	err := p.db.CompareSalesPaused(ctx, c.BeforePaused, c.AfterPaused, c.Actor)
	if errors.Is(err, store.ErrConflict) {
		return admin.ErrConflict
	}
	return err
}
func (p panelStore) StickerBranding(ctx context.Context) (admin.BrandingSettings, error) {
	b, err := p.db.StickerBranding(ctx)
	return admin.BrandingSettings{Version: b.Version, Branding: b.Branding}, err
}

func (p panelStore) ApplyBrandingChange(ctx context.Context, c admin.BrandingChange) error {
	err := p.db.SaveStickerBranding(ctx, store.BrandingSettings{Version: c.Before.Version, Branding: c.After.Branding}, c.Actor)
	if errors.Is(err, store.ErrConflict) {
		return admin.ErrConflict
	}
	return err
}

func ptr[T any](v T) *T { return &v }
func (p panelStore) Metrics(ctx context.Context, w admin.Window) (admin.Metrics, error) {
	s, err := p.db.Stats(ctx, w.Start, w.End)
	if err != nil {
		return admin.Metrics{}, err
	}
	m := admin.Metrics{People: &s.People, NewPeople: &s.NewPeople, ReturningPeople: &s.ReturningPeople, Buyers: &s.Buyers, Purchases: &s.Purchases, PaidWithoutGrant: &s.PaidWithoutGrant, Refunds: &s.Refunds, GrossCents: &s.GrossCents, RefundedCents: &s.RefundedCents, NetCents: ptr(s.GrossCents - s.RefundedCents), FreeDelivered: &s.FreeDeliveries, PaidDelivered: &s.PaidDeliveries, Failures: &s.Failed, PendingReservations: &s.OpenReservations, Rejections: &s.Rejected, Uncertain: &s.Uncertain, Queue: &s.Queued, ActiveWorkers: ptr(s.Processing + s.Sending), WorkerLimit: ptr(int64(p.workers)), WhatsAppConnected: ptr(p.connected())}
	if !s.OldestQueuedAt.IsZero() {
		m.OldestQueued = ptr(max(0, time.Since(s.OldestQueuedAt)))
	}
	now := capacity.Sample(os.TempDir())
	if now.MemoryBytes > 0 {
		m.ContainerRAMBytes = ptr(now.MemoryBytes)
	}
	if now.FreeDiskBytes > 0 {
		m.TempDiskFreeBytes = ptr(now.FreeDiskBytes)
	}
	if p.samples != nil {
		p.samples.mu.Lock()
		prev := p.samples.last
		if delta := now.At.Sub(prev.At); !prev.At.IsZero() && delta >= time.Second && now.CPUUsageMicros >= prev.CPUUsageMicros {
			m.ContainerCPUPercent = ptr(100 * float64(now.CPUUsageMicros-prev.CPUUsageMicros) / float64(delta.Microseconds()))
		}
		if prev.At.IsZero() || now.At.Sub(prev.At) >= time.Second {
			p.samples.last = now
		}
		p.samples.mu.Unlock()
	}
	rows, err := p.db.StageMetrics(ctx, w.Start, w.End, 1001)
	if err != nil {
		return m, err
	}
	if len(rows) <= 1000 {
		var waits, converts, deliveries []time.Duration
		cuts := int64(0)
		for _, v := range rows {
			switch v.Stage {
			case "wait":
				waits = append(waits, v.Wall)
			case "convert":
				converts = append(converts, v.Wall)
				if v.Outcome == "cut" {
					cuts++
				}
			case "upload":
				deliveries = append(deliveries, v.Wall)
			}
		}
		m.Cuts = &cuts
		m.Wait = latency(waits)
		m.Convert = latency(converts)
		m.Deliver = latency(deliveries)
	}
	return m, nil
}
func (p panelStore) DailyActivity(ctx context.Context, w admin.Window) ([]admin.ActivityDay, error) {
	days, err := p.db.DailyActivity(ctx, w.Start, w.End)
	if err != nil {
		return nil, err
	}
	result := make([]admin.ActivityDay, 0, len(days))
	for _, d := range days {
		result = append(result, admin.ActivityDay(d))
	}
	return result, nil
}

func latency(vals []time.Duration) admin.Latency {
	if len(vals) == 0 {
		return admin.Latency{}
	}
	slices.Sort(vals)
	n := len(vals)
	return admin.Latency{Samples: int64(n), P50: vals[(50*n+99)/100-1], P95: vals[(95*n+99)/100-1]}
}
func (p panelStore) AttemptTelemetry(ctx context.Context, q admin.TelemetryQuery) (admin.AttemptPage, error) {
	rows, err := p.db.StageMetrics(ctx, q.Start, q.End, 4001)
	if err != nil {
		return admin.AttemptPage{}, err
	}
	type key struct {
		id      int64
		attempt int
	}
	index := map[key]int{}
	all := []admin.Attempt{}
	for _, r := range rows {
		k := key{r.JobID, r.Attempt}
		i, ok := index[k]
		if !ok {
			i = len(all)
			index[k] = i
			all = append(all, admin.Attempt{At: r.At, Profile: r.Profile, Credit: string(r.Credit)})
		}
		a := &all[i]
		switch r.Stage {
		case "wait":
			a.Wait = ptr(r.Wall)
		case "download":
			a.Download = ptr(r.Wall)
			a.InputBytes = ptr(r.InputBytes)
		case "convert":
			a.Convert = ptr(r.Wall)
			a.PeakRAMBytes = r.PeakBytes
			if r.CPU != nil {
				a.CPUSeconds = ptr(r.CPU.Seconds())
			}
			a.OutputBytes = ptr(r.OutputBytes)
			a.OutputSeconds = ptr(r.OutputDuration.Seconds())
		case "upload":
			a.Upload = ptr(r.Wall)
		case "total":
			a.WorkerActive = ptr(r.Wall)
			a.Outcome = r.Outcome
		}
	}
	page := admin.AttemptPage{Truncated: len(rows) > 4000}
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	for _, a := range all {
		if (q.Profile != "" && q.Profile != a.Profile) || (q.Outcome != "" && q.Outcome != a.Outcome) || (q.Credit != "" && q.Credit != a.Credit) {
			continue
		}
		if (q.MinOutputSeconds > 0 && (a.OutputSeconds == nil || *a.OutputSeconds < q.MinOutputSeconds)) || (q.MaxOutputSeconds > 0 && (a.OutputSeconds == nil || *a.OutputSeconds > q.MaxOutputSeconds)) {
			continue
		}
		if len(page.Attempts) == limit {
			page.Truncated = true
			break
		}
		page.Attempts = append(page.Attempts, a)
	}
	return page, nil
}
