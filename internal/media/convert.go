// Package media implements the bounded proof-of-concept conversion profile.
package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

const MaxInput = 16 << 20
const MaxSeconds = 5 // Experimental; not an advertised WhatsApp limit.
const maxOutput = 500_000

var ErrInput = errors.New("vídeo inválido, sem áudio ou acima do limite experimental")

type Sticker struct {
	WebP, Opus []byte
	Seconds    float64
	Cut        bool
}

type stream struct {
	Index         int
	CodecType     string `json:"codec_type"`
	Width, Height int
	Disposition   struct {
		Attached int `json:"attached_pic"`
	}
}

// ConvertMP4 only handles the experimental MP4/MOV profile, not arbitrary URLs or files.
func ConvertMP4(ctx context.Context, input []byte) (Sticker, error) {
	return convertMP4(ctx, input, Branding{})
}

func convertMP4(ctx context.Context, input []byte, branding Branding) (Sticker, error) {
	if err := branding.Validate(); err != nil {
		return Sticker{}, err
	}
	var exif []byte
	if branding.Package != "" {
		var err error
		if exif, err = stickerEXIF(branding); err != nil {
			return Sticker{}, err
		}
	}
	if len(input) == 0 || len(input) > MaxInput {
		return Sticker{}, ErrInput
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "stickermoney-")
	if err != nil {
		return Sticker{}, err
	}
	defer os.RemoveAll(dir)
	src := filepath.Join(dir, "input.mp4")
	if err := os.WriteFile(src, input, 0600); err != nil {
		return Sticker{}, err
	}
	const demuxer = "mov"
	// Force a local-file-only demuxer and disallow external MOV references.
	local := []string{"-protocol_whitelist", "file", "-enable_drefs", "0", "-f", demuxer}
	args := append([]string{"-v", "error"}, local...)
	args = append(args, "-show_entries", "format=duration:stream=index,codec_type,width,height:stream_disposition=attached_pic", "-of", "json", src)
	probe := exec.CommandContext(ctx, "ffprobe", args...)
	started := time.Now()
	raw, err := probe.Output()
	observe(ctx, probe, started)
	if err != nil {
		return Sticker{}, fmt.Errorf("%w: probe", ErrInput)
	}
	var meta struct {
		Streams []stream
		Format  struct{ Duration string }
	}
	if json.Unmarshal(raw, &meta) != nil {
		return Sticker{}, ErrInput
	}
	var video, audio = -1, -1
	for _, s := range meta.Streams {
		if s.CodecType == "video" && s.Disposition.Attached == 0 && video < 0 {
			if s.Width <= 0 || s.Height <= 0 || s.Width > 4096 || s.Height > 4096 || s.Width*s.Height > 4096*2160 {
				return Sticker{}, ErrInput
			}
			video = s.Index
		}
		if s.CodecType == "audio" && audio < 0 {
			audio = s.Index
		}
	}
	duration, err := strconv.ParseFloat(meta.Format.Duration, 64)
	if err != nil || math.IsNaN(duration) || duration < 0.2 || duration > 180 || video < 0 || audio < 0 {
		return Sticker{}, ErrInput
	}
	seconds := min(duration, MaxSeconds)
	base := append([]string{"-v", "error", "-nostdin", "-filter_threads", "1", "-threads", "1"}, local...)
	base = append(base, "-i", "input.mp4", "-t", strconv.FormatFloat(seconds, 'f', 3, 64), "-map_metadata", "-1")
	const webp, opus = "video.webp", "audio.ogg"
	filter := "fps=10,scale=512:512:force_original_aspect_ratio=decrease:force_divisible_by=2,pad=512:512:(ow-iw)/2:(oh-ih)/2"
	if branding.Mark != "" {
		if err := os.WriteFile(filepath.Join(dir, "mark.txt"), []byte(branding.Mark), 0600); err != nil {
			return Sticker{}, err
		}
		// Literal text via a fixed relative path; the form never builds filters,
		// paths or FFmpeg expressions, including percent expansions.
		filter += ",drawtext=textfile=mark.txt:expansion=none:fontsize=16:fontcolor=white:box=1:boxcolor=black@0.7:boxborderw=4:x=w-tw-12:y=h-th-12"
	}
	videoArgs := append(append([]string(nil), base...), "-map", fmt.Sprintf("0:%d", video), "-an", "-vf", filter, "-c:v", "libwebp_anim", "-threads", "1", "-quality", "45", "-loop", "0", "-fs", strconv.Itoa(maxOutput), webp)
	if err := runEncoder(ctx, dir, videoArgs); err != nil {
		return Sticker{}, fmt.Errorf("encoding WebP: %w", err)
	}
	audioArgs := append(base, "-map", fmt.Sprintf("0:%d", audio), "-vn", "-c:a", "libopus", "-ac", "1", "-ar", "48000", "-b:a", "32k", "-fs", "100000", opus)
	w, err := readOutput(filepath.Join(dir, webp), maxOutput)
	if err != nil {
		return Sticker{}, err
	}
	if exif != nil {
		if w, err = addStickerEXIF(w, exif); err != nil {
			return Sticker{}, err
		}
	}
	if err := runEncoder(ctx, dir, audioArgs); err != nil {
		return Sticker{}, fmt.Errorf("encoding Opus: %w", err)
	}
	a, err := readOutput(filepath.Join(dir, opus), 100000)
	if err != nil {
		return Sticker{}, err
	}
	return Sticker{WebP: w, Opus: a, Seconds: seconds, Cut: duration > MaxSeconds}, nil
}

func runEncoder(ctx context.Context, dir string, args []string) error {
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	cmd.Dir = dir
	started := time.Now()
	err := cmd.Run()
	observe(ctx, cmd, started)
	return err
}

func readOutput(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() == 0 || info.Size() >= limit {
		return nil, errOutputSize
	}
	return os.ReadFile(path)
}
