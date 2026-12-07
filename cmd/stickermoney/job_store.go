package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Brook-sys/stickerMoney/internal/bot"
	"github.com/Brook-sys/stickerMoney/internal/media"
	"github.com/Brook-sys/stickerMoney/internal/store"
)

type appStore struct{ db *store.Store }

func databaseName(provider string) string {
	if provider == "fake" {
		return "simulated.db"
	}
	if provider == "mercadopago_test" {
		return "mercadopago-test.db"
	}
	return "app.db"
}

func listUncertain(ctx context.Context, state string) error {
	unlock, err := lockState(state)
	if err != nil {
		return err
	}
	defer unlock()
	db, err := store.Open(ctx, filepath.Join(state, databaseName(os.Getenv("STICKER_PAYMENT"))))
	if err != nil {
		return errors.New("não foi possível abrir banco da aplicação")
	}
	defer db.Close()
	jobs, err := db.UncertainJobs(ctx, 100)
	if err != nil {
		return errors.New("não foi possível listar reservas incertas")
	}
	if len(jobs) == 0 {
		fmt.Println("Nenhuma entrega incerta.")
	}
	for _, j := range jobs {
		fmt.Printf("job=%d em=%s motivo=%s\n", j.ID, j.UncertainAt.Format(time.RFC3339), j.Reason)
	}
	return nil
}

func resolveJob(ctx context.Context, state string, id int64, result string) error {
	if id <= 0 || (result != "delivered" && result != "release") {
		return errors.New("use resolve -job ID -result delivered|release")
	}
	unlock, err := lockState(state)
	if err != nil {
		return err
	}
	defer unlock()
	db, err := store.Open(ctx, filepath.Join(state, databaseName(os.Getenv("STICKER_PAYMENT"))))
	if err != nil {
		return err
	}
	defer db.Close()
	return db.ResolveUncertain(ctx, id, result == "delivered", "operator_resolution")
}

func (a appStore) start(ctx context.Context) error {
	if _, err := a.db.Recover(ctx, 2); err != nil {
		return err
	}
	for _, o := range []store.Offer{
		{ID: "dez", Name: "10 créditos", Credits: 10, PriceCents: 300, Position: 1, Active: true},
		{ID: "trinta", Name: "30 créditos", Credits: 30, PriceCents: 599, Position: 2, Active: true},
		{ID: "sessenta", Name: "60 créditos", Credits: 60, PriceCents: 999, Position: 3, Active: true},
	} {
		if _, err := a.db.SaveOffer(ctx, o, 0, "default"); err != nil && !errors.Is(err, store.ErrConflict) {
			return err
		}
	}
	return nil
}
func asBotJob(j store.Job) bot.Job {
	return bot.Job{ID: fmt.Sprintf("%d:%d", j.ID, j.Attempt), Key: bot.Key{AccountID: j.Bot, ChatID: j.Chat, MessageID: j.MessageID}, Video: bot.Video{Ref: j.InputRef, SizeBytes: j.ReservedBytes, FillSquare: j.FillSquare}, State: bot.State(j.State), QueuedAt: j.CreatedAt}
}
func jobFence(id string) (int64, int, error) {
	a, b, ok := strings.Cut(id, ":")
	if !ok {
		return 0, 0, store.ErrInvalid
	}
	n, e1 := strconv.ParseInt(a, 10, 64)
	t, e2 := strconv.Atoi(b)
	if e1 != nil || e2 != nil || n <= 0 || t < 0 {
		return 0, 0, store.ErrInvalid
	}
	return n, t, nil
}
func (a appStore) Admit(ctx context.Context, k bot.Key, v bot.Video) (bot.Admission, error) {
	size := v.SizeBytes
	if size <= 0 {
		size = media.MaxInput
	}
	reason := ""
	if v.Ref == "" {
		reason = "invalid_input"
	}
	j, dup, err := a.db.Admit(ctx, store.Admission{Bot: k.AccountID, Chat: k.ChatID, MessageID: k.MessageID, InputRef: v.Ref, ReservedBytes: size, MaxJobs: 120, MaxBytes: 512 << 20, RejectReason: reason, FillSquare: v.FillSquare})
	if err != nil {
		return bot.Admission{}, err
	}
	why := bot.Accepted
	switch {
	case dup:
		why = bot.Duplicate
	case j.Reason == store.RejectNoCredit:
		why = bot.NoCredit
	case j.Reason == store.RejectCapacity:
		why = bot.QueueFull
	case j.State == store.JobRejected:
		return bot.Admission{}, bot.ErrInvalidMedia
	}
	return bot.Admission{Decision: why, Job: asBotJob(j)}, nil
}
func (a appStore) Balance(ctx context.Context, k bot.Key) (bot.Credit, error) {
	b, err := a.db.Balance(ctx, k.AccountID, k.ChatID)
	return bot.Credit{Free: b.Free, Paid: b.Paid - b.Manual, Manual: b.Manual}, err
}
func (a appStore) Status(ctx context.Context, k bot.Key) (bot.Job, bool, error) {
	j, err := a.db.ActiveJob(ctx, k.AccountID, k.ChatID)
	if errors.Is(err, store.ErrNotFound) {
		j, err = a.db.RecentJob(ctx, k.AccountID, k.ChatID)
	}
	return lookup(j, err)
}
func lookup(j store.Job, err error) (bot.Job, bool, error) {
	if errors.Is(err, store.ErrNotFound) {
		return bot.Job{}, false, nil
	}
	return asBotJob(j), err == nil, err
}
func (a appStore) Claim(ctx context.Context) (bot.Job, bool, error) { return lookup(a.db.Claim(ctx)) }
func (a appStore) BeginSend(ctx context.Context, fence string) error {
	id, attempt, err := jobFence(fence)
	if err != nil {
		return err
	}
	return a.db.BeginSend(ctx, id, attempt, "")
}
func (a appStore) Complete(ctx context.Context, fence string, c bot.Completion) error {
	id, attempt, err := jobFence(fence)
	if err != nil {
		return err
	}
	switch c.State {
	case bot.Delivered:
		return a.db.Deliver(ctx, id, attempt, c.Ref)
	case bot.Failed:
		return a.db.Fail(ctx, id, attempt, c.Reason)
	case bot.Uncertain:
		return a.db.MarkUncertain(ctx, id, attempt, c.Reason)
	default:
		return store.ErrInvalid
	}
}
func (a appStore) Maintain(ctx context.Context, now time.Time, ttl, delay time.Duration) ([]bot.Job, []bot.Job, error) {
	var expired, delayed []bot.Job
	if ttl > 0 {
		rows, err := a.db.ExpireQueued(ctx, now.Add(-ttl))
		if err != nil {
			return nil, nil, err
		}
		for _, j := range rows {
			expired = append(expired, asBotJob(j))
		}
	}
	if delay > 0 {
		before := now.Add(-delay)
		rows, err := a.db.DelayedJobs(ctx, before, 8)
		if err != nil {
			return expired, nil, nil
		}
		for _, j := range rows {
			claimed, err := a.db.ClaimDelayNotice(ctx, j.ID, before)
			if err == nil && claimed {
				delayed = append(delayed, asBotJob(j))
			}
		}
	}
	return expired, delayed, nil
}
func (a appStore) CancelQueued(ctx context.Context, k bot.Key) (bot.Job, bool, error) {
	return lookup(a.db.CancelQueuedForUser(ctx, k.AccountID, k.ChatID, "user_cancel"))
}
func (a appStore) observe(o bot.Observation) bool {
	id, attempt, err := jobFence(o.ID)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	m := store.StageMetric{JobID: id, Attempt: attempt, Profile: "ffmpeg-webp-opus-v1", Outcome: string(o.Outcome), At: time.Now()}
	recorded := false
	// Save diagnostics before best-effort stage metrics so they get first use of the deadline.
	for _, d := range o.Diagnostics {
		if err := a.db.RecordMediaDiagnostic(ctx, store.MediaDiagnostic{JobID: id, Attempt: attempt, Stage: d.Stage, Code: d.Code, Severity: d.Severity, Detail: d.Detail, At: m.At}); err != nil {
			report(errors.New("diagnóstico de mídia não gravado"))
		} else if d.Severity == "error" {
			recorded = true
		}
	}
	for _, part := range []struct {
		stage string
		wall  time.Duration
	}{{"wait", o.QueueWait}, {"download", o.Download}, {"convert", o.Conversion}, {"upload", o.Upload}, {"total", o.Total}} {
		if part.wall <= 0 {
			continue
		}
		row := m
		row.Stage, row.Wall = part.stage, part.wall
		if part.stage == "download" {
			row.InputBytes = o.InputBytes
		}
		if part.stage == "convert" {
			row.OutputBytes = o.OutputBytes
			row.OutputDuration = time.Duration(o.OutputSeconds * float64(time.Second))
			if o.Cut {
				row.Outcome = "cut"
			}
			if o.Stats != nil {
				row.CPU, row.PeakBytes = o.Stats.CPUTime, o.Stats.PeakBytes
			}
		}
		if err := a.db.RecordStage(ctx, row); err != nil {
			report(errors.New("telemetria do worker não gravada"))
			break
		}
	}
	return recorded
}
func (a appStore) JobState(ctx context.Context, fence string) (bot.State, error) {
	id, _, err := jobFence(fence)
	if err != nil {
		return "", err
	}
	j, err := a.db.GetJob(ctx, id)
	return bot.State(j.State), err
}
