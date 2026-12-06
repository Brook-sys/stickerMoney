package main

import (
	"bytes"
	"io"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestExperimentalMessageRoundTrip(t *testing.T) {
	image := whatsmeow.UploadResponse{DirectPath: "/animation", FileLength: 100, FileSHA256: bytes.Repeat([]byte{1}, 32), FileEncSHA256: bytes.Repeat([]byte{2}, 32)}
	audio := whatsmeow.UploadResponse{DirectPath: "/sound", FileLength: 25, FileSHA256: bytes.Repeat([]byte{3}, 32), FileEncSHA256: bytes.Repeat([]byte{4}, 32)}
	now := time.Unix(1_800_000_000, 456_000_000)
	b, err := proto.Marshal(soundMessageAt(image, audio, 1.2, now))
	if err != nil {
		t.Fatal(err)
	}
	var msg waE2E.Message
	if err := proto.Unmarshal(b, &msg); err != nil {
		t.Fatal(err)
	}
	s := msg.GetAudioStickerMessage().GetMessage().GetStickerMessage()
	a := s.GetAudioMessage()
	if msg.GetStickerMessage() != nil || !s.GetIsAnimated() || s.GetMimetype() != "image/webp" || s.GetDirectPath() != image.DirectPath || s.GetWidth() != 512 || s.GetHeight() != 512 || s.GetFileLength() != image.FileLength || a.GetDirectPath() != audio.DirectPath || a.GetMimetype() != "audio/ogg; codecs=opus" || a.GetFileLength() != audio.FileLength || a.GetSeconds() != 2 {
		t.Fatal("expected one animated sticker with linked audio")
	}
	if !bytes.Equal(s.GetFileSHA256(), image.FileSHA256) || !bytes.Equal(s.GetFileEncSHA256(), image.FileEncSHA256) || !bytes.Equal(a.GetFileSHA256(), audio.FileSHA256) || !bytes.Equal(a.GetFileEncSHA256(), audio.FileEncSHA256) {
		t.Fatal("image and audio hashes must come from their respective uploads")
	}
	if s.GetMediaKeyTimestamp() != 1_800_000_000 || a.GetMediaKeyTimestamp() != 1_800_000_000 || s.GetStickerSentTS() != 1_800_000_000_456 {
		t.Fatalf("wrong timestamps: image=%d, audio=%d, sent=%d", s.GetMediaKeyTimestamp(), a.GetMediaKeyTimestamp(), s.GetStickerSentTS())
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
	for _, chat := range []string{"test@g.us", "status@broadcast", "test@newsletter"} {
		if run(t.Context(), []string{"serve", "-allow", chat}) == nil {
			t.Fatalf("accepted %q", chat)
		}
	}
}
