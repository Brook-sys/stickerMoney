package bot

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestObserveCommittedAttempt(t *testing.T) {
	s, transport := &fakeStore{credits: 1}, &fakeTransport{}
	observed := make(chan Observation, 1)
	cfg := reasonableConfig()
	cfg.Observe = func(o Observation) bool { observed <- o; return false }
	cpu := 2 * time.Millisecond
	peak := int64(1024)
	convert := ConvertFunc(func(context.Context, []byte) (Sticker, error) {
		return Sticker{WebP: []byte{1}, Opus: []byte{2, 3}, Seconds: 4, Cut: true,
			Stats: &ConversionStats{CPUTime: &cpu, PeakBytes: &peak}}, nil
	})
	e, err := New(cfg, s, transport, convert, nil)
	if err != nil {
		t.Fatal(err)
	}
	event := video("chat", "v")
	handle(t, e, event)
	start(t, e)
	select {
	case o := <-observed:
		if o.Outcome != Delivered || o.Key != event.Key || o.ID == "" || o.InputBytes != 1 || o.OutputBytes != 3 || o.OutputSeconds != 4 || !o.Cut ||
			o.Stats == nil || *o.Stats.CPUTime != cpu || *o.Stats.PeakBytes != peak ||
			o.Download <= 0 || o.Conversion <= 0 || o.Upload <= 0 || o.Total < o.Download+o.Conversion+o.Upload {
			t.Fatalf("unexpected observation: %+v", o)
		}
		j, _, _ := s.Status(context.Background(), event.Key)
		if j.State != Delivered {
			t.Fatal("observation preceded commit")
		}
	case <-time.After(time.Second):
		t.Fatal("missing observation")
	}
}

func TestFailureNoticeOnlyClaimsConfirmedDiagnostic(t *testing.T) {
	for _, saved := range []bool{false, true} {
		s, transport := &fakeStore{credits: 1}, &fakeTransport{}
		cfg := reasonableConfig()
		var called bool
		cfg.Observe = func(o Observation) bool {
			called = true
			if len(o.Diagnostics) == 0 || o.Diagnostics[0].Code != "audio_missing" {
				t.Fatalf("missing diagnostic: %+v", o.Diagnostics)
			}
			return saved
		}
		e, err := New(cfg, s, transport, ConvertFunc(func(context.Context, []byte) (Sticker, error) {
			return Sticker{Diagnostics: []MediaDiagnostic{{Stage: "probe", Code: "audio_missing", Severity: "error"}}}, ErrInvalidMedia
		}), nil)
		if err != nil {
			t.Fatal(err)
		}
		handle(t, e, video("chat", "v"))
		job, ok, err := s.Claim(t.Context())
		if err != nil || !ok {
			t.Fatalf("claim: %v %v", ok, err)
		}
		e.process(t.Context(), job)
		if !called || len(transport.texts) != 2 {
			t.Fatalf("missing failure notification: %v", transport.texts)
		}
		msg := transport.texts[1]
		if strings.Contains(msg, "Registrei o problema") != saved || !strings.Contains(msg, "sem áudio") || !strings.Contains(msg, "não usei seu crédito") {
			t.Fatalf("saved=%v: %q", saved, msg)
		}
	}
}

type batchTransport struct {
	fakeTransport
	rejected []Key
}

func (f *batchTransport) SendBatchText(ctx context.Context, anchor Key, msg string, rejected []Key) error {
	f.rejected = append(f.rejected, rejected...)
	return f.SendText(ctx, anchor, msg)
}

func TestBatchReferencesOnlyRejectedVideosInOrder(t *testing.T) {
	s, f := &fakeStore{credits: 1}, &batchTransport{}
	e, err := New(reasonableConfig(), s, f, ConvertFunc(func(context.Context, []byte) (Sticker, error) {
		return Sticker{}, nil
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	invalid, accepted, noCredit := video("a", "bad"), video("a", "ok"), video("a", "no-credit")
	invalid.Video.MIME = "video/other"
	handle(t, e, invalid, accepted, noCredit, accepted)
	if len(f.texts) != 1 || len(f.rejected) != 2 || f.rejected[0] != invalid.Key || f.rejected[1] != noCredit.Key || f.replies[0] != invalid.Key {
		t.Fatalf("notifications %v, anchors %v, rejections %v", f.texts, f.replies, f.rejected)
	}
}
