package bot

import (
	"context"
	"testing"
	"time"
)

func TestObserveCommittedAttempt(t *testing.T) {
	s, transport := &fakeStore{credits: 1}, &fakeTransport{}
	observed := make(chan Observation, 1)
	cfg := reasonableConfig()
	cfg.Observe = func(o Observation) { observed <- o }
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
