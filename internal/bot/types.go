// Package bot coordinates chat, durable jobs and bounded media workers without
// importing any provider or storage implementation.
package bot

import (
	"context"
	"errors"
	"time"
)

var ErrInvalidMedia = errors.New("invalid media")

// Key identifies an inbound message or attachment stable across redeliveries.
// Adapters that receive multiple attachments in one message must give each a
// distinct MessageID (or a stable composite ID).
type Key struct{ AccountID, ChatID, MessageID string }

type Attachment uint8

const (
	NoAttachment Attachment = iota
	Photo
	Audio
	StickerAttachment
	File
)

type Event struct {
	Key
	Private, FromSelf bool
	Text              string
	TextTooLong       bool
	Video             *Video
	Attachment        Attachment
}

type Video struct {
	// Ref is an opaque, durable download locator, not raw video bytes. The
	// transport must not fetch or persist video content during normalization.
	Ref        string
	MIME       string
	SizeBytes  int64 // zero if unknown
	FillSquare bool
}

type Sticker struct {
	WebP, Opus   []byte
	Seconds      float64
	Cut          bool
	Stats        *ConversionStats
	AudioSeconds float64
	Diagnostics  []MediaDiagnostic
}

// MediaDiagnostic is adapter-generated; Detail must not contain identifiers,
// raw errors, or user-controlled text.
type MediaDiagnostic struct {
	Stage, Code, Severity, Detail string
}

// MediaFault supplies a controlled diagnostic for a transport failure.
type MediaFault struct{ Stage, Code string }

func (f MediaFault) Error() string { return f.Stage + ": " + f.Code }

// ConversionStats is optional, including each measurement independently.
// CPUTime is total CPU time, not wall time; PeakBytes is peak RSS where known.
// Implementations can supply stats even when conversion returns an error.
type ConversionStats struct {
	CPUTime   *time.Duration
	PeakBytes *int64
}

// Observation describes a worker attempt whose completion was persisted. Time
// fields measure wall time; zero means no measurement for an unused stage.
// Job contains private identifiers and must not be included in logs or metrics labels.
type Observation struct {
	Job
	Outcome                                        State
	Reason                                         string
	QueueWait, Download, Conversion, Upload, Total time.Duration
	InputBytes, OutputBytes                        int64
	OutputSeconds                                  float64
	Cut                                            bool
	Stats                                          *ConversionStats
	Diagnostics                                    []MediaDiagnostic
}

type Converter interface {
	Convert(context.Context, []byte) (Sticker, error)
}

// FramedConverter handles job-specific framing without changing the plain converter API.
type FramedConverter interface {
	ConvertFramed(context.Context, []byte, bool) (Sticker, error)
}

type FramedConvertFunc func(context.Context, []byte, bool) (Sticker, error)

func (f FramedConvertFunc) Convert(ctx context.Context, src []byte) (Sticker, error) {
	return f(ctx, src, false)
}

func (f FramedConvertFunc) ConvertFramed(ctx context.Context, src []byte, fillSquare bool) (Sticker, error) {
	return f(ctx, src, fillSquare)
}

type ConvertFunc func(context.Context, []byte) (Sticker, error)

func (f ConvertFunc) Convert(ctx context.Context, src []byte) (Sticker, error) {
	return f(ctx, src)
}

type Delivery uint8

const (
	// Unknown is the default; timeouts and unclassified errors must not cause
	// another send. Sent requires positive technical acceptance, not playback.
	Unknown Delivery = iota
	Sent
	NotSent // transport can prove it did not send the sticker
)

type SendResult struct {
	Delivery Delivery
	Ref      string
}

type Transport interface {
	// Download must enforce maxBytes before and during transfer, and return
	// ErrInvalidMedia on size violations; the engine also checks the result.
	Download(ctx context.Context, key Key, video Video, maxBytes int64) ([]byte, error)
	SendSticker(context.Context, Key, Sticker) (SendResult, error)
	SendText(context.Context, Key, string) error
}

// BatchNotifier is an optional transport extension. Send one summary anchored
// to replyTo, with additional stable rejection keys when the platform supports
// them. Do not implement by sending one text per key. Without it, SendText is
// called once and its Key is the first rejected video when possible.
type BatchNotifier interface {
	SendBatchText(ctx context.Context, replyTo Key, msg string, rejected []Key) error
}

type State string

const (
	Queued     State = "queued"
	Processing State = "processing"
	Sending    State = "sending"
	Delivered  State = "delivered"
	Failed     State = "failed"
	Uncertain  State = "uncertain"
	Expired    State = "expired"
	Canceled   State = "canceled"
)

type Job struct {
	ID string
	Key
	Video
	State    State
	QueuedAt time.Time // optional; for queue-wait telemetry only
}

type Decision uint8

const (
	Accepted Decision = iota + 1
	Duplicate
	NoCredit
	QueueFull
)

type Admission struct {
	Decision Decision
	Job      Job
}

type Credit struct{ Free, Paid, Manual int }

type Completion struct {
	State  State
	Ref    string
	Reason string // fixed diagnostic code; never provider error text
}

// Store owns atomic credit accounting, durable state, deduplication, ordering
// and fair claiming (at most one Processing/Sending job per chat/account).
// Replayed refusals must not turn into new jobs after recharge or capacity
// changes; only a new inbound message can be admitted. A worker Job.ID may
// include an attempt fence that BeginSend and Complete verify.
// A transition is only valid from its expected prior state. Startup recovery
// runs before Run: requeue interrupted conversions and mark interrupted sends
// Uncertain, never retry an Uncertain send automatically.
type Store interface {
	Admit(context.Context, Key, Video) (Admission, error)
	Balance(context.Context, Key) (Credit, error)
	// Status returns a relevant recent/active job (false if none).
	Status(context.Context, Key) (Job, bool, error)
	// Claim returns false if no eligible job is available.
	Claim(context.Context) (Job, bool, error)
	BeginSend(context.Context, string) error
	// Complete consumes only Delivered, releases Failed, and keeps Uncertain
	// reserved pending reconciliation. Ref can be empty for uncertainty.
	Complete(context.Context, string, Completion) error
}

// Maintenance is an optional Store extension. Atomically expire queued jobs
// (releasing reservations), and return each expiration and delay notice at most
// once. An expiration can only apply to a job not yet claimed. Delayed returns
// queued/processing jobs only; Bot rechecks the current state before sending.
type Maintenance interface {
	Maintain(context.Context, time.Time, time.Duration, time.Duration) (expired, delayed []Job, err error)
	JobState(context.Context, string) (State, error)
}

// Canceller is an optional Store extension. CancelQueued atomically cancels and
// releases a queued job belonging to the chat, never a job already sending.
type Canceller interface {
	CancelQueued(context.Context, Key) (Job, bool, error)
}

// Shop is optional and must default to no real charging. The inbound key lets
// implementations make purchase attempts idempotent. Selection is the text
// following comprar; an empty selection requests the current offers.
type Shop interface {
	Buy(ctx context.Context, key Key, selection string) (string, error)
}

// NumberedShop handles a number only while a package menu is open for this chat.
// When no menu is open, the engine can handle it as a main-menu shortcut.
type NumberedShop interface {
	PickPackage(ctx context.Context, key Key, number int) (message string, handled bool, err error)
	ClosePackageMenu(key Key)
}

type BuyFunc func(ctx context.Context, key Key, selection string) (string, error)

func (f BuyFunc) Buy(ctx context.Context, key Key, selection string) (string, error) {
	return f(ctx, key, selection)
}
