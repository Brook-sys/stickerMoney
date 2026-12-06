package media

import (
	"context"
	"os/exec"
	"syscall"
	"time"
)

// FFmpeg is the default replaceable converter, not part of WhatsApp transport.
type FFmpeg struct {
	Branding   Branding
	Compatible bool // Opt-in wider input profile and stricter sound packaging.
}

func (f FFmpeg) Convert(ctx context.Context, video []byte) (Sticker, error) {
	return f.ConvertFramed(ctx, video, FramingPreserve)
}

// ConvertFramed converts a video with the selected framing and the receiver's branding.
func (f FFmpeg) ConvertFramed(ctx context.Context, video []byte, framing Framing) (Sticker, error) {
	return convertMP4(ctx, video, f.Branding, framing, f.Compatible)
}

type Usage struct {
	CPU          time.Duration
	PeakRSSBytes int64
	Wall         time.Duration
}

type usageKey struct{}

// WithUsage adds a per-invocation accumulator. Run one conversion at a time per accumulator.
func WithUsage(ctx context.Context) (context.Context, *Usage) {
	u := new(Usage)
	return context.WithValue(ctx, usageKey{}, u), u
}

func observe(ctx context.Context, cmd *exec.Cmd, started time.Time) {
	u, _ := ctx.Value(usageKey{}).(*Usage)
	if u == nil {
		return
	}
	u.Wall += time.Since(started)
	if cmd.ProcessState == nil {
		return
	}
	u.CPU += cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()
	if ru, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage); ok {
		// Linux reports max RSS in KiB. Stages run sequentially, not concurrently.
		u.PeakRSSBytes = max(u.PeakRSSBytes, ru.Maxrss*1024)
	}
}
