package bot

import (
	"strings"
	"testing"
)

func TestUnknownReplyShowsMenuImmediately(t *testing.T) {
	cfg := reasonableConfig()
	cfg.Advanced = true
	f := &fakeTransport{}
	e := makeEngine(t, cfg, &fakeStore{}, f, nil)
	for _, id := range []string{"first", "second"} {
		handle(t, e, Event{Key: Key{"bot", "chat", id}, Private: true, Text: "xyz??"})
	}
	if len(f.texts) != 2 {
		t.Fatalf("expected a menu for each unrecognized reply: %v", f.texts)
	}
	for _, reply := range f.texts {
		for _, text := range []string{"Não reconheci sua resposta.", "1 · Criar figurinha", "2 · Ver meu saldo", "3 · Ver pacotes", "4 · Acompanhar meu vídeo", "5 · Falar com suporte", "6 · Criação avançada"} {
			if !strings.Contains(reply, text) {
				t.Fatalf("missing %q in %q", text, reply)
			}
		}
	}
}
