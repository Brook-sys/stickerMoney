package main

import (
	"bytes"
	"io"
	"testing"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestExperimentalMessageRoundTrip(t *testing.T) {
	image := whatsmeow.UploadResponse{DirectPath: "/animation", FileLength: 100}
	audio := whatsmeow.UploadResponse{DirectPath: "/sound", FileLength: 25}
	b, err := proto.Marshal(soundMessage(image, audio, 1.2))
	if err != nil {
		t.Fatal(err)
	}
	var msg waE2E.Message
	if err := proto.Unmarshal(b, &msg); err != nil {
		t.Fatal(err)
	}
	s := msg.GetAudioStickerMessage().GetMessage().GetStickerMessage()
	if !s.GetIsAnimated() || s.GetMimetype() != "image/webp" || s.GetDirectPath() != image.DirectPath || s.GetAudioMessage().GetDirectPath() != audio.DirectPath || s.GetAudioMessage().GetSeconds() != 2 {
		t.Fatal("expected one animated sticker with linked audio")
	}
}

func TestMediaBodyIsBounded(t *testing.T) {
	r := &boundedBody{ReadCloser: io.NopCloser(bytes.NewReader([]byte("abcd"))), remaining: 3}
	b, err := io.ReadAll(r)
	if err == nil || string(b) != "abc" {
		t.Fatalf("expected capped media body, got %q, %v", b, err)
	}
}

func TestServeRequiresPrivateTester(t *testing.T) {
	for _, chat := range []string{"", "test@g.us", "status@broadcast", "test@newsletter"} {
		if run(t.Context(), []string{"serve", "-allow", chat}) == nil {
			t.Fatalf("accepted %q", chat)
		}
	}
}
