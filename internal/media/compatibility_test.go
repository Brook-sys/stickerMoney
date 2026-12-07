package media

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCompatibilityProfile(t *testing.T) {
	requireFFmpeg(t)
	for _, tc := range []struct {
		ext                  string
		args                 []string
		format, video, audio string
	}{
		{"mp4", []string{"-c:v", "mpeg4", "-c:a", "aac"}, "mov", "mpeg4", "aac"},
		{"webm", []string{"-c:v", "libvpx", "-c:a", "libopus"}, "matroska", "vp8", "opus"},
		{"avi", []string{"-c:v", "mpeg4", "-c:a", "pcm_s16le"}, "avi", "mpeg4", "pcm_s16le"},
	} {
		t.Run(tc.ext, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "source."+tc.ext)
			args := []string{"-v", "error", "-f", "lavfi", "-i", "testsrc2=s=144x96:r=15", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "1", "-threads", "1"}
			args = append(append(args, tc.args...), path)
			if log, err := exec.CommandContext(t.Context(), "ffmpeg", args...).CombinedOutput(); err != nil {
				t.Fatalf("fixture: %v: %s", err, log)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if tc.ext == "webm" {
				if _, err := ConvertMP4(t.Context(), data); !errors.Is(err, ErrInput) {
					t.Fatalf("baseline unexpectedly accepts WebM: %v", err)
				}
			}
			out, err := (FFmpeg{Compatible: true, Branding: Branding{Package: "Álbum", Author: "Equipe"}}).Convert(t.Context(), data)
			if err != nil {
				t.Fatalf("convert: %v; diagnostics: %+v", err, out.Diagnostics)
			}
			m := out.Metadata
			if m.Format != tc.format || m.VideoCodec != tc.video || m.AudioCodec != tc.audio || m.Width != 144 || m.Height != 96 || m.Channels != 1 || m.SampleRate != 48000 || m.AudioMS < 950 || m.AudioMS > 1050 || len(out.Opus) != m.OpusBytes || len(out.WebP) != m.WebPBytes {
				t.Fatalf("unexpected metadata: %+v", m)
			}
		})
	}
}

func TestCompatibilityCutsLongInputWithinOutputBudget(t *testing.T) {
	requireFFmpeg(t)
	data := compatibilityFixture(t, "color=s=80x80:r=2", "193")
	if _, err := ConvertMP4(t.Context(), data); !errors.Is(err, ErrInput) {
		t.Fatalf("legacy duration limit changed: %v", err)
	}
	out, err := (FFmpeg{Compatible: true}).Convert(t.Context(), data)
	if err != nil || !out.Cut || out.Seconds != MaxSeconds || out.AudioSeconds < 4.9 || out.AudioSeconds > 5.1 || len(out.WebP) >= maxOutput {
		t.Fatalf("expected bounded first five seconds: %v; %f / %f s, %d bytes; %+v", err, out.Seconds, out.AudioSeconds, len(out.WebP), out.Diagnostics)
	}
}

func TestCompatibilityRetriesOversizedWebPWithFewerFrames(t *testing.T) {
	requireFFmpeg(t)
	data := compatibilityFixture(t, "testsrc2=s=480x480:r=10,noise=alls=28:allf=t", "5")
	out, err := (FFmpeg{Compatible: true}).Convert(t.Context(), data)
	if err != nil || len(out.WebP) >= maxOutput {
		t.Fatalf("expected WebP within budget: %v, %d bytes; %+v", err, len(out.WebP), out.Diagnostics)
	}
	for _, d := range out.Diagnostics {
		if d.Code == "reduced_fps_for_size" {
			return
		}
	}
	t.Fatalf("fixture did not exercise third pass: %d bytes; %+v", len(out.WebP), out.Diagnostics)
}

func compatibilityFixture(t *testing.T, video, duration string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.mp4")
	args := []string{"-v", "error", "-f", "lavfi", "-i", video, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", duration, "-c:v", "mpeg4", "-q:v", "3", "-c:a", "aac", "-threads", "1", path}
	if log, err := exec.CommandContext(t.Context(), "ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v: %s", err, log)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestDiagnosticNeverPersistsToolOutput(t *testing.T) {
	var log commandLog
	raw := make([]byte, 10_000)
	if n, err := log.Write(raw); n != len(raw) || err != nil || len(log) != 4096 {
		t.Fatalf("capture: %d %v %d", n, err, len(log))
	}
	out := Sticker{}
	out.commandNote(t.Context(), "probe", commandLog("invalid data /secret/video@host"), errors.New("private error"))
	if len(out.Diagnostics) != 1 || out.Diagnostics[0] != (Diagnostic{Stage: "probe", Code: "invalid_or_corrupt_data", Severity: "error"}) {
		t.Fatalf("diagnostics: %+v", out.Diagnostics)
	}
}
