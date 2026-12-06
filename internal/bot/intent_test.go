package bot

import (
	"context"
	"strings"
	"testing"
)

func TestChatIntent(t *testing.T) {
	for _, tc := range []struct {
		text      string
		intent    intent
		selection string
	}{
		{"Olá, tudo bem? 😊", menuIntent, ""},
		{"Olá! Posso ter mais informações sobre isso?", adWelcomeIntent, ""},
		{" OLA, posso ter mais informacoes sobre isso ", adWelcomeIntent, ""},
		{"Como eu faço uma figurinha?", createIntent, ""},
		{"2️⃣", balanceIntent, ""},
		{"Quantos CRÉDITOS eu tenho?", balanceIntent, ""},
		{" /STATUS ", statusIntent, ""},
		{"Cadê minha figurinha?!", statusIntent, ""},
		{"quero comprar créditos", shopIntent, ""},
		{"qual é o preço do pacote maior?", shopIntent, ""},
		{"quero fazer um sticker animado", createIntent, ""},
		{"a figurinha já está pronta?", statusIntent, ""},
		{"não consigo falar com suporte", supportIntent, ""},
		{"3", shopIntent, ""},
		{"/COMPRAR dez:1", shopIntent, "dez:1"},
		{"comprar confirmar abc123", shopIntent, "confirmar abc123"},
		{"não quero comprar dez:1", unknownIntent, ""},
		{"comprar dez:1 e já pagar", unknownIntent, ""},
		{"dez:1", unknownIntent, ""},
		{"quero cancelar", unknownIntent, ""},
		{"/CANCELAR", cancelIntent, ""},
		{"Valeu!", thanksIntent, ""},
	} {
		got, selection := chatIntent(tc.text)
		if got != tc.intent || selection != tc.selection {
			t.Errorf("%q: got (%v, %q), want (%v, %q)", tc.text, got, selection, tc.intent, tc.selection)
		}
	}
}

type adWelcomeShop struct{ BuyFunc }

func (adWelcomeShop) AdOffers(context.Context) (string, error) {
	return "• 5 créditos — R$ 2,99", nil
}

func TestAdWelcomeShowsFreeTrialWithoutStartingPurchase(t *testing.T) {
	s, f := &fakeStore{credits: 2}, &fakeTransport{}
	shop := adWelcomeShop{BuyFunc(func(context.Context, Key, string) (string, error) {
		t.Fatal("welcome started a purchase")
		return "", nil
	})}
	e := makeEngine(t, reasonableConfig(), s, f, shop)
	handle(t, e, Event{Key: Key{"account", "chat", "ad"}, Private: true, Text: "Olá! Posso ter mais informações sobre isso?"})
	if len(f.texts) != 1 {
		t.Fatalf("got %v", f.texts)
	}
	for _, want := range []string{"figurinha com som", "2 criações grátis", "R$ 2,99", "*pacotes*"} {
		if !strings.Contains(f.texts[0], want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestAttachmentDoesNotTriggerCaptionCommand(t *testing.T) {
	s, f := &fakeStore{credits: 2}, &fakeTransport{}
	shop := BuyFunc(func(context.Context, Key, string) (string, error) {
		t.Fatal("attachment triggered a purchase")
		return "", nil
	})
	e := makeEngine(t, reasonableConfig(), s, f, shop)
	handle(t, e, Event{Key: Key{"account", "chat", "msg"}, Private: true, Text: "comprar dez:1", Attachment: Audio})
	if len(f.texts) != 1 || !strings.Contains(f.texts[0], "Recebi um áudio") || s.credits != 2 || len(f.downloads) != 0 {
		t.Fatal("attachment was not explained without touching credits or downloads")
	}
}
