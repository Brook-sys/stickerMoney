package main

import (
	"testing"

	"github.com/Brook-sys/stickerMoney/internal/bot"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func TestIncomingRecognizesAttachmentsWithoutOpeningChats(t *testing.T) {
	chat, err := privateJID("12345@lid")
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[types.JID]bool{chat: true}
	for _, tc := range []struct {
		msg  *waE2E.Message
		kind bot.Attachment
	}{
		{&waE2E.Message{AudioMessage: &waE2E.AudioMessage{}}, bot.Audio},
		{&waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}, bot.Photo},
		{&waE2E.Message{StickerMessage: &waE2E.StickerMessage{}}, bot.StickerAttachment},
		{&waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{}}, bot.File},
	} {
		evt := &events.Message{Message: tc.msg}
		evt.Info.Chat, evt.Info.ID = chat, "fixture"
		m, ok := incomingMessage(evt, allowed)
		if !ok || m.attachment != tc.kind || m.ref != nil {
			t.Fatalf("unexpected attachment classification: %v", tc.kind)
		}
		evt.IsViewOnce = true
		if _, ok := incomingMessage(evt, allowed); ok {
			t.Fatal("view-once message passed the filter")
		}
		evt.IsViewOnce = false
		evt.Info.Chat, _ = privateJID("54321@lid")
		if _, ok := incomingMessage(evt, allowed); ok {
			t.Fatal("unauthorized chat passed the filter")
		}
	}
}
