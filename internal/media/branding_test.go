package media

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestValidateBranding(t *testing.T) {
	for _, b := range []Branding{{}, {Package: "Álbum", Author: "Equipe"}, {Mark: `%{metadata:test},'[]`}, {Mark: strings.Repeat("é", MaxBrandingMark)}} {
		if err := b.Validate(); err != nil {
			t.Fatalf("unexpected error for %+v: %v", b, err)
		}
	}
	for _, b := range []Branding{{Package: "Only pack"}, {Author: "Only author"}, {Mark: "two\nlines"}, {Mark: "test\u2028mark"}, {Mark: "test\u202emark"}, {Mark: "\xff"}, {Mark: " spaces "}, {Mark: strings.Repeat("x", MaxBrandingMark+1)}, {Package: strings.Repeat("é", MaxBrandingName+1), Author: "A"}} {
		if err := b.Validate(); !errors.Is(err, ErrBranding) {
			t.Fatalf("expected validation error for %+v, got %v", b, err)
		}
	}
}

func makeWebP(body []byte) []byte {
	out := append([]byte("RIFF\x00\x00\x00\x00WEBP"), body...)
	binary.LittleEndian.PutUint32(out[4:], uint32(len(out)-8))
	return out
}

func TestStickerEXIFSimpleWebP(t *testing.T) {
	vp8l := []byte{0x2f, 0, 0, 0, 0}
	binary.LittleEndian.PutUint32(vp8l[1:], 511|255<<14|1<<28)
	for _, tc := range []struct {
		chunk string
		data  []byte
		flags byte
	}{
		{"VP8L", vp8l, 0x18},
		{"VP8 ", []byte{0, 0, 0, 0x9d, 1, 0x2a, 0, 2, 0, 1}, 0x08},
	} {
		t.Run(tc.chunk, func(t *testing.T) {
			original := makeWebP(appendWebPChunk(nil, tc.chunk, tc.data))
			got, err := addStickerEXIF(original, []byte("odd"))
			if err != nil {
				t.Fatal(err)
			}
			wantCanvas := []byte{tc.flags, 0, 0, 0, 255, 1, 0, 255, 0, 0}
			if !bytes.Equal(got[20:30], wantCanvas) || !bytes.HasSuffix(got, []byte("EXIF\x03\x00\x00\x00odd\x00")) || !bytes.Equal(got[30:30+len(original)-12], original[12:]) {
				t.Fatalf("bad extended WebP: %x", got)
			}
			replaced, err := addStickerEXIF(got, []byte("new"))
			if err != nil || !bytes.Equal(replaced[:len(replaced)-4], got[:len(got)-4]) || !bytes.HasSuffix(replaced, []byte("new\x00")) {
				t.Fatalf("could not replace EXIF: %x, %v", replaced, err)
			}
		})
	}
	broken := makeWebP([]byte("VP8X\xff\xff\xff\xff"))
	if _, err := addStickerEXIF(broken, nil); !errors.Is(err, errWebP) {
		t.Fatalf("oversized chunk accepted: %v", err)
	}
	big := appendWebPChunk(nil, "VP8X", make([]byte, 10))
	big = makeWebP(appendWebPChunk(big, "VP8 ", make([]byte, maxOutput-50)))
	if _, err := addStickerEXIF(big, make([]byte, 32)); !errors.Is(err, errOutputSize) {
		t.Fatalf("expected final size check, got %v", err)
	}
}

func splitSticker(t *testing.T, w []byte) (frames, exif []byte) {
	t.Helper()
	if len(w) < 12 || binary.LittleEndian.Uint32(w[4:]) != uint32(len(w)-8) {
		t.Fatal("bad RIFF size")
	}
	for rest := w[12:]; len(rest) != 0; {
		if len(rest) < 8 {
			t.Fatal("incomplete chunk header")
		}
		n := int(binary.LittleEndian.Uint32(rest[4:]))
		end := 8 + n + n%2
		if end > len(rest) {
			t.Fatal("incomplete chunk")
		}
		switch string(rest[:4]) {
		case "ANMF":
			frames = append(frames, rest[:end]...)
		case "EXIF":
			if exif != nil {
				t.Fatal("duplicate EXIF")
			}
			exif = rest[8 : 8+n]
		}
		rest = rest[end:]
	}
	return
}

func checkStickerBranding(t *testing.T, data []byte, plain Sticker) {
	t.Helper()
	b := Branding{Package: "Meu álbum", Author: "Equipe"}
	metadataOnly, err := (FFmpeg{Branding: b}).Convert(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	plainFrames, plainExif := splitSticker(t, plain.WebP)
	frames, exif := splitSticker(t, metadataOnly.WebP)
	if plainExif != nil || len(plainFrames) == 0 || !bytes.Equal(frames, plainFrames) || metadataOnly.WebP[20]&0x0a != 0x0a {
		t.Fatal("metadata-only output altered animation or did not set flags")
	}
	checkStickerEXIF(t, exif)
	b.Mark = `%{pts},'[]`
	marked, err := (FFmpeg{Branding: b}).Convert(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	markedFrames, markedExif := splitSticker(t, marked.WebP)
	if len(markedFrames) == 0 || bytes.Equal(markedFrames, plainFrames) || !bytes.Equal(markedExif, exif) {
		t.Fatal("expected a change to the animated frames and no change to metadata")
	}
	markOnly, err := (FFmpeg{Branding: Branding{Mark: b.Mark}}).Convert(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	markOnlyFrames, markOnlyEXIF := splitSticker(t, markOnly.WebP)
	if markOnlyEXIF != nil || !bytes.Equal(markOnlyFrames, markedFrames) {
		t.Fatal("visible mark must work independently of metadata")
	}
	for _, sticker := range []Sticker{metadataOnly, marked, markOnly} {
		if sticker.Seconds != plain.Seconds || sticker.Cut != plain.Cut || !bytes.Equal(normalizeOgg(t, sticker.Opus), normalizeOgg(t, plain.Opus)) {
			t.Fatal("branding changed audio or duration")
		}
	}
}

func TestStickerEXIFLayout(t *testing.T) {
	exif, err := stickerEXIF(Branding{Package: "Meu álbum", Author: "Equipe"})
	if err != nil {
		t.Fatal(err)
	}
	checkStickerEXIF(t, exif)
}

func checkStickerEXIF(t *testing.T, exif []byte) {
	t.Helper()
	if len(exif) <= 22 || binary.LittleEndian.Uint16(exif[10:]) != 0x5741 || binary.LittleEndian.Uint32(exif[14:]) != uint32(len(exif)-22) || binary.LittleEndian.Uint32(exif[18:]) != 22 {
		t.Fatalf("incorrect sticker EXIF layout (%d bytes): %x", len(exif), exif)
	}
	var tags map[string]json.RawMessage
	if err := json.Unmarshal(exif[22:], &tags); err != nil || string(tags["sticker-pack-name"]) != `"Meu álbum"` || string(tags["sticker-pack-publisher"]) != `"Equipe"` || len(tags["sticker-pack-id"]) != 34 {
		t.Fatalf("incorrect sticker metadata: %s, %v", exif[22:], err)
	}
}

// FFmpeg chooses a fresh Ogg serial per encode, changing the CRC but not
// Opus or its timing. Ignore these two page header fields in the comparison.
func normalizeOgg(t *testing.T, audio []byte) []byte {
	t.Helper()
	out := bytes.Clone(audio)
	for page := out; len(page) != 0; {
		if len(page) < 27 || string(page[:4]) != "OggS" {
			t.Fatal("bad Ogg page")
		}
		header := 27 + int(page[26])
		if len(page) < header {
			t.Fatal("truncated Ogg header")
		}
		end := header
		for _, n := range page[27:header] {
			end += int(n)
		}
		if end > len(page) {
			t.Fatal("truncated Ogg page")
		}
		clear(page[14:18]) // stream serial
		clear(page[22:26]) // CRC
		page = page[end:]
	}
	return out
}
