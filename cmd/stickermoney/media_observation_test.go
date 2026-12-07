package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Brook-sys/stickerMoney/internal/bot"
	"github.com/Brook-sys/stickerMoney/internal/store"
)

func TestWorkerRecordsFailedProbeWithoutCharging(t *testing.T) {
	repo := appStore{db: testDB(t)}
	cfg := bot.DefaultConfig()
	observed := make(chan struct{}, 1)
	cfg.Observe = func(o bot.Observation) bool { recorded := repo.observe(o); observed <- struct{}{}; return recorded }
	e, err := bot.New(cfg, repo, new(testTransport), bot.ConvertFunc(convertSticker), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.HandleBatch(t.Context(), []bot.Event{{Key: bot.Key{AccountID: "fixture", ChatID: "private-chat", MessageID: "private-message"}, Private: true, Video: &bot.Video{Ref: "opaque", MIME: "video/mp4", SizeBytes: 5}}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = e.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-observed:
	case <-time.After(5 * time.Second):
		t.Fatal("no observation")
	}
	now := time.Now()
	rows, err := repo.db.ListMediaDiagnostics(t.Context(), store.MediaDiagnosticQuery{From: now.Add(-time.Minute), To: now.Add(time.Second), Stage: "probe", Severity: "error", Limit: 20})
	if err != nil || len(rows) != 1 || !strings.Contains(rows[0].Detail, `"input_bytes":5`) || strings.Contains(rows[0].Detail, "private") {
		t.Fatalf("diagnostics: %+v %v", rows, err)
	}
	stats, err := repo.db.Stats(t.Context(), now.Add(-time.Minute), now.Add(time.Second))
	if err != nil || stats.FreeDeliveries != 0 || stats.OpenReservations != 0 {
		t.Fatalf("stats: %+v %v", stats, err)
	}
}
