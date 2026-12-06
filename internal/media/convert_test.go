package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestRejectsOversizedInput(t *testing.T) {
	if _, err := ConvertMP4(t.Context(), make([]byte, MaxInput+1)); !errors.Is(err, ErrInput) {
		t.Fatalf("got %v", err)
	}
}

func requireFFmpeg(t *testing.T) {
	t.Helper()
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(name); err != nil {
			if os.Getenv("REQUIRE_FFMPEG") == "1" {
				t.Fatal(err)
			}
			t.Skip(err)
		}
	}
}

func TestConversion(t *testing.T) {
	requireFFmpeg(t)
	withAudio := []string{"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000"}
	for _, tc := range []struct {
		name, duration string
		audio, cut     bool
		wantMS         int
	}{
		{"short", "1", true, false, 1000}, {"limit", "5", true, false, 5000},
		{"long", "6", true, true, 5000}, {"silent", "1", false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := filepath.Join(t.TempDir(), "fixture.mp4")
			args := []string{"-v", "error", "-f", "lavfi", "-i", "testsrc2=size=120x180:rate=10"}
			if tc.audio {
				args = append(args, withAudio...)
			}
			args = append(args, "-t", tc.duration, "-c:v", "mpeg4", "-threads", "1", src)
			if b, err := exec.CommandContext(t.Context(), "ffmpeg", args...).CombinedOutput(); err != nil {
				t.Fatalf("fixture: %v: %s", err, b)
			}
			data, err := os.ReadFile(src)
			if err != nil {
				t.Fatal(err)
			}
			got, err := ConvertMP4(t.Context(), data)
			if !tc.audio {
				if !errors.Is(err, ErrInput) {
					t.Fatalf("expected ErrInput, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Cut != tc.cut || got.Seconds != float64(tc.wantMS)/1000 {
				t.Fatalf("bad result: seconds=%v cut=%v", got.Seconds, got.Cut)
			}
			if len(got.WebP) < 12 || string(got.WebP[:4]) != "RIFF" || string(got.WebP[8:12]) != "WEBP" {
				t.Fatal("invalid WebP header")
			}
			frames, videoMS := 0, 0
			for rest := got.WebP[12:]; len(rest) >= 8; {
				size := int(binary.LittleEndian.Uint32(rest[4:8]))
				if size < 0 || size+size%2 > len(rest)-8 {
					t.Fatal("truncated WebP chunk")
				}
				if string(rest[:4]) == "ANMF" {
					if size < 16 {
						t.Fatal("truncated frame header")
					}
					frames++
					videoMS += int(rest[20]) | int(rest[21])<<8 | int(rest[22])<<16
				}
				rest = rest[8+size+size%2:]
			}
			if frames < 2 || !bytes.HasPrefix(got.Opus, []byte("OggS")) || !bytes.Contains(got.Opus, []byte("OpusHead")) {
				t.Fatal("expected animation and Opus")
			}
			// Decode Opus to check the playable duration, including encoder pre-skip
			// and end trimming, rather than relying on the Ogg header alone.
			cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-f", "ogg", "-i", "pipe:0", "-f", "s16le", "pipe:1")
			cmd.Stdin = bytes.NewReader(got.Opus)
			pcm, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			// WebP has 100 ms frame granularity at 10 fps; Opus should match the cut.
			if audioMS := len(pcm) / 96; audioMS != tc.wantMS || videoMS < tc.wantMS-100 || videoMS > tc.wantMS+100 {
				t.Fatalf("audio=%d ms video=%d ms want %d ms", audioMS, videoMS, tc.wantMS)
			}
			if tc.name == "short" {
				t.Run("branding", func(t *testing.T) { checkStickerBranding(t, data, got) })
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := ConvertMP4(ctx, data); err == nil {
				t.Fatal("canceled conversion succeeded")
			}
		})
	}
}
