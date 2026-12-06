// Package admin serves the private, single-operator administration panel.
package admin

import (
	"context"
	"errors"
	"time"
)

// Config has no default credentials. Use a generated secret and mount the
// handler only on the private administrative listener.
type Config struct {
	Username string
	Password string // At least 16 bytes; use a high-entropy generated value.
	Origin   string // Required HTTPS origin, with no path (e.g. https://admin.example.test).
	// BehindTLSProxy allows plain HTTP from a trusted TLS terminator. The proxy
	// must preserve Host, block plain HTTP ingress, and exclusively reach this listener.
	BehindTLSProxy bool
	PrivateHTTP    bool   // No login; bind exclusively to a trusted private network or loopback.
	PaymentMode    string // Display only; never controls payments.
	// EnableCreditWrites opts in to manual adjustments. Set only after verifying
	// the listener is restricted to the owner, including in PrivateHTTP mode.
	EnableCreditWrites bool
	Location           *time.Location // Defaults to UTC.
	SessionTTL         time.Duration  // Defaults to 30 minutes; maximum 24 hours.
	StoreTimeout       time.Duration  // Defaults to 2 seconds; maximum 10 seconds.
}

// ErrConflict means an offer or sales setting changed since the preview.
// Store implementations should return or wrap it for stale writes.
var ErrConflict = errors.New("admin: concurrent change")

// Offer is the current version of a BRL package. An empty ID denotes a new
// offer; existing IDs must be stable across versions.
type Offer struct {
	ID         string
	Version    int64
	Name       string
	PriceCents int64
	Credits    int64
	SortOrder  int64
	Active     bool
}

// OfferChange.Before is nil on creation. On update, Before.Version is the
// expected current version; After retains that same ID and version. Store
// assigns the next version (and ID for creation).
type OfferChange struct {
	Before *Offer
	After  Offer
	Actor  string
	At     time.Time
}

type SalesChange struct {
	BeforePaused bool
	AfterPaused  bool
	Actor        string
	At           time.Time
}

// Store adapters must perform writes, version checks and before/after auditing
// atomically. Only new orders may see an updated offer. SalesPaused must be
// independent of bot connection and payment reconciliation. Implementations
// must respect context cancellation and keep list/query results bounded.
type Store interface {
	ListOffers(context.Context) ([]Offer, error)
	ApplyOfferChange(context.Context, OfferChange) error
	SalesPaused(context.Context) (bool, error)
	ApplySalesChange(context.Context, SalesChange) error
	Metrics(context.Context, Window) (Metrics, error)
}

// Window is a half-open interval [Start, End), in the configured timezone.
type Window struct {
	Start, End time.Time
}

// Metrics contains only aggregated, privacy-safe values. Nil means unavailable;
// a non-nil pointer to zero represents a measured zero. BRL amounts are cents.
// Diagnostic snapshots (open reservations, queue/resources/connection) are
// current observations, not totals accumulated over Window.
type Metrics struct {
	People, NewPeople, ReturningPeople               *int64
	Buyers, Purchases, PaidWithoutGrant, Refunds     *int64
	GrossCents, RefundedCents, NetCents              *int64
	FreeDelivered, PaidDelivered, Failures           *int64
	PendingReservations, Cuts, Rejections, Uncertain *int64
	Queue, ActiveWorkers, WorkerLimit                *int64
	ContainerRAMBytes, TempDiskFreeBytes             *int64
	ContainerCPUPercent                              *float64
	OldestQueued                                     *time.Duration
	Wait, Convert, Deliver                           Latency
	WhatsAppConnected                                *bool
	WhatsAppChanged, LastReconciliation              *time.Time
	Errors                                           []CategoryCount
	Cohort                                           *Cohort
}

type Latency struct {
	Samples  int64
	P50, P95 time.Duration
}

// Category must be a bounded, non-sensitive classification, never a raw error.
type CategoryCount struct {
	Category string
	Count    int64
}

// Cohort describes one consistent acquisition population observed in the same
// window. FreeBeforeFirstPurchase counts free deliveries among first buyers.
type Cohort struct {
	Definition              string
	Window                  Window
	People                  int64
	ReceivedFree            int64
	FirstBuyersAfterFree    int64
	FirstBuyers             int64
	FreeBeforeFirstPurchase int64
}

// ActivityDay contains period aggregates, never individual records. Start is
// the beginning of the local calendar bucket.
type ActivityDay struct {
	Start                                     time.Time
	Purchases, FreeDeliveries, PaidDeliveries int64
}

// ActivityStore returns all calendar buckets intersecting a window, including
// measured zeros. Implementations must cap the window at 30 calendar days.
type ActivityStore interface {
	DailyActivity(context.Context, Window) ([]ActivityDay, error)
}

// TelemetryStore is an optional Store extension used by the diagnostics page.
// A nil measurement is unavailable. Observations must exclude identifiers and
// use stable profiles/controlled dimension values, not raw filenames/errors.
type TelemetryStore interface {
	AttemptTelemetry(context.Context, TelemetryQuery) (AttemptPage, error)
}

type TelemetryQuery struct {
	Window
	Profile, Outcome, Credit           string
	MinOutputSeconds, MaxOutputSeconds float64 // Zero means unbounded.
	Limit                              int
}

type AttemptPage struct {
	Attempts []Attempt
	// Truncated means resource totals are unsafe, for example because the
	// attempt limit or a preceding stage-row limit was reached.
	Truncated bool
	// Deliveries optionally supplies a deduplicated count for exactly the same
	// selection, including its filters. Do not use independent order totals.
	Deliveries *int
}

// Attempt records one try, including failures/retries. Stage values are wall
// time; memory metrics describe the converter, never the whole container.
// ChargedBytes is actual billable transfer, not implicitly input plus output.
type Attempt struct {
	At                                                     time.Time
	Profile, Outcome, Credit                               string
	Wait, Download, Inspect, Convert, Upload, WorkerActive *time.Duration
	CPUSeconds, RAMGBHours, OutputSeconds                  *float64
	PeakRAMBytes, InputBytes, OutputBytes, ChargedBytes    *int64
}
