package bot

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestInteractiveSupportAndEditor(t *testing.T) {
	cfg := reasonableConfig()
	cfg.Advanced = true
	var reports int
	cfg.SaveSupport = func(_ context.Context, k Key, text string) (int64, error) {
		if k.ChatID != "a" || text != "3" {
			t.Fatalf("wrong report: %v %s", k, text)
		}
		reports++
		return 42, nil
	}
	s := &fakeStore{credits: 2}
	transport := &fakeTransport{}
	e := makeEngine(t, cfg, s, transport, nil)
	text := func(id, value string) Event { return Event{Key: Key{"account", "a", id}, Private: true, Text: value} }
	batch := []Event{text("support", "5"), video("a", "attachment"), text("cancel", "0"), text("support2", "suporte"), text("report", "3"), text("editor", "editar"), video("a", "original"), video("a", "not-replaced"), text("fill", "1"), video("a", "simple")}
	if err := e.HandleBatch(t.Context(), batch); err != nil {
		t.Fatal(err)
	}
	if reports != 1 || len(s.jobs) != 2 || s.jobs[0].MessageID != "original" || !s.jobs[0].Video.FillSquare || s.jobs[1].MessageID != "simple" || s.jobs[1].Video.FillSquare || len(transport.downloads) != 0 {
		t.Fatalf("bad routing: %d reports, %+v, %+v", reports, s.jobs, transport.downloads)
	}
	if !strings.Contains(strings.Join(transport.texts, "\n"), "#42") {
		t.Fatal("missing protocol")
	}
}

func TestSupportFailureNeverAcknowledges(t *testing.T) {
	cfg := reasonableConfig()
	cfg.SaveSupport = func(context.Context, Key, string) (int64, error) { return 0, errors.New("unavailable") }
	transport := &fakeTransport{}
	e := makeEngine(t, cfg, &fakeStore{}, transport, nil)
	if err := e.Handle(t.Context(), Event{Key: Key{"account", "a", "open"}, Private: true, Text: "suporte"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Handle(t.Context(), Event{Key: Key{"account", "a", "body"}, Private: true, Text: "Problema"}); err == nil {
		t.Fatal("missing error")
	}
	if len(transport.texts) != 2 || strings.Contains(transport.texts[1], "Protocolo") || !e.hasInteractive(Key{AccountID: "account", ChatID: "a"}) {
		t.Fatal("false acknowledgement or lost support session")
	}
}
