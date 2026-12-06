package media

import (
	"context"
	"errors"
	"os/exec"
	"strings"
)

// Diagnostic carries only controlled classifications, never subprocess output.
type Diagnostic struct {
	Stage, Code, Severity string
	ExitCode              *int
}

type Metadata struct {
	Format     string `json:"container,omitempty"`
	VideoCodec string `json:"video_codec,omitempty"`
	AudioCodec string `json:"audio_codec,omitempty"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	Channels   int    `json:"channels,omitempty"`
	SampleRate int    `json:"sample_rate,omitempty"`
	Rotation   int    `json:"rotation_degrees,omitempty"`
	Streams    int    `json:"stream_count,omitempty"`
	DurationMS int    `json:"duration_ms,omitempty"`
	AudioMS    int    `json:"audio_ms,omitempty"`
	WebPBytes  int    `json:"webp_bytes,omitempty"`
	OpusBytes  int    `json:"opus_bytes,omitempty"`
}

func knownToken(s string) string {
	if len(s) == 0 || len(s) > 32 {
		return ""
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return ""
		}
	}
	return s
}

// Keep only the first 4 KiB in memory and only classify predefined signatures.
// FFmpeg diagnostics may contain strings controlled by the uploaded file.
type commandLog []byte

func (b *commandLog) Write(p []byte) (int, error) {
	*b = append(*b, p[:min(len(p), 4096-len(*b))]...)
	return len(p), nil
}

func (s *Sticker) note(stage, code, severity string) {
	s.Diagnostics = append(s.Diagnostics, Diagnostic{Stage: stage, Code: code, Severity: severity})
}

func (s *Sticker) commandNote(ctx context.Context, stage string, log commandLog, err error) {
	if err == nil && len(log) == 0 {
		return
	}
	severity, code := "warning", "tool_warning"
	if err != nil {
		severity, code = "error", "tool_failed"
	}
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		code = "canceled"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			code = "timeout"
		}
	case errors.Is(err, exec.ErrNotFound):
		code = "tool_missing"
	case errors.As(err, &exit) && exit.ExitCode() == -1:
		code = "tool_killed"
	default:
		text := strings.ToLower(string(log))
		switch {
		case strings.Contains(text, "not on whitelist"):
			code = "container_not_allowed"
		case strings.Contains(text, "decoder not found"), strings.Contains(text, "unsupported codec"):
			code = "decoder_unsupported"
		case strings.Contains(text, "unknown encoder"):
			code = "encoder_unavailable"
		case strings.Contains(text, "moov atom not found"):
			code = "missing_mov_index"
		case strings.Contains(text, "invalid data"), strings.Contains(text, "corrupt"):
			code = "invalid_or_corrupt_data"
		case strings.Contains(text, "error while filtering"), strings.Contains(text, "failed to configure output pad"):
			code = "filter_failed"
		case strings.Contains(text, "non-monoton"):
			code = "non_monotonic_timestamp"
		}
	}
	s.note(stage, code, severity)
	if errors.As(err, &exit) {
		n := exit.ExitCode()
		if n >= -1 && n <= 255 {
			s.Diagnostics[len(s.Diagnostics)-1].ExitCode = &n
		}
	}
}
