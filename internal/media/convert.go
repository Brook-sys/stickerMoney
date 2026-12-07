// Package media implements the bounded proof-of-concept conversion profile.
package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const MaxInput = 16 << 20
const MaxSeconds = 5 // Experimental; not an advertised WhatsApp limit.
const maxOutput = 500_000

var ErrInput = errors.New("vídeo inválido, sem áudio ou acima do limite experimental")

type Sticker struct {
	WebP, Opus   []byte
	Seconds      float64
	Cut          bool
	AudioSeconds float64
	Diagnostics  []Diagnostic
	Metadata     Metadata
}

type stream struct {
	Index         int
	CodecType     string `json:"codec_type"`
	CodecName     string `json:"codec_name"`
	SampleRate    string `json:"sample_rate"`
	Duration      string `json:"duration"`
	Channels      int
	Width, Height int
	SideData      []struct{ Rotation int } `json:"side_data_list"`
	Disposition   struct {
		Attached int `json:"attached_pic"`
	}
}

// ConvertMP4 uses the baseline local MP4/MOV profile.
func ConvertMP4(ctx context.Context, input []byte) (Sticker, error) {
	return (FFmpeg{}).Convert(ctx, input)
}

func convertMP4(ctx context.Context, input []byte, branding Branding, framing Framing, compatible bool) (out Sticker, resultErr error) {
	stage := "setup"
	defer func() {
		if resultErr == nil {
			return
		}
		for _, d := range out.Diagnostics {
			if d.Severity == "error" {
				return
			}
		}
		code := "stage_failed"
		if errors.Is(resultErr, errOutputSize) {
			code = "output_size"
		}
		if errors.Is(resultErr, errWebP) {
			code = "invalid_webp"
		}
		out.note(stage, code, "error")
	}()
	switch framing {
	case FramingPreserve, FramingFill, FramingLegacy:
	default:
		return Sticker{}, fmt.Errorf("invalid sticker framing: %d", framing)
	}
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
		out.note("input", "input_size", "error")
		return out, ErrInput
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "stickermoney-")
	if err != nil {
		return Sticker{}, err
	}
	defer os.RemoveAll(dir)
	inputName := "input.mp4"
	if compatible {
		inputName = "input.bin"
	}
	src := filepath.Join(dir, inputName)
	if err := os.WriteFile(src, input, 0600); err != nil {
		return Sticker{}, err
	}
	stage = "probe"
	// Allow only self-contained video demuxers; keep external MOV references off.
	const formats = "mov,matroska,webm,avi,mpeg,mpegts,flv,ogg"
	local := []string{"-protocol_whitelist", "file", "-enable_drefs", "0", "-f", "mov"}
	if compatible {
		// enable_drefs is a MOV-specific input option; leave it at the disabled default for autodetection.
		local = []string{"-protocol_whitelist", "file", "-format_whitelist", formats, "-max_streams", "64", "-max_pixels", "8847360"}
	}
	args := append([]string{"-v", "warning", "-threads", "1"}, local...)
	args = append(args, "-show_entries", "format=duration,format_name:stream=index,codec_type,codec_name,width,height,channels,sample_rate,duration:stream_disposition=attached_pic:stream_side_data=rotation", "-of", "json", src)
	probe := exec.CommandContext(ctx, "ffprobe", args...)
	var log commandLog
	probe.Stderr = &log
	started := time.Now()
	raw, err := probe.Output()
	observe(ctx, probe, started)
	out.commandNote(ctx, stage, log, err)
	if err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if errors.Is(err, exec.ErrNotFound) {
			return out, err
		}
		return out, fmt.Errorf("%w: probe", ErrInput)
	}
	var meta struct {
		Streams []stream
		Format  struct {
			Duration string
			Name     string `json:"format_name"`
		}
	}
	if json.Unmarshal(raw, &meta) != nil {
		out.note(stage, "invalid_probe_result", "error")
		return out, ErrInput
	}
	format, _, _ := strings.Cut(meta.Format.Name, ",")
	out.Metadata.Format, out.Metadata.Streams = knownToken(format), min(65535, len(meta.Streams))
	var video, audio = -1, -1
	dimensionsRejected := false
	var videoDuration string
	for _, s := range meta.Streams {
		if s.CodecType == "video" && s.Disposition.Attached == 0 && video < 0 {
			out.Metadata.VideoCodec = knownToken(s.CodecName)
			out.Metadata.Width, out.Metadata.Height = min(65535, max(0, s.Width)), min(65535, max(0, s.Height))
			if len(s.SideData) > 0 && s.SideData[0].Rotation >= -360 && s.SideData[0].Rotation <= 360 {
				out.Metadata.Rotation = s.SideData[0].Rotation
			}
			if s.Width <= 0 || s.Height <= 0 || s.Width > 4096 || s.Height > 4096 || s.Width*s.Height > 4096*2160 {
				dimensionsRejected = true
				if !compatible {
					break
				}
				continue
			}
			video, videoDuration = s.Index, s.Duration
		}
		if s.CodecType == "audio" && audio < 0 {
			audio = s.Index
			out.Metadata.AudioCodec, out.Metadata.Channels = knownToken(s.CodecName), min(256, max(0, s.Channels))
			rate, _ := strconv.Atoi(s.SampleRate)
			out.Metadata.SampleRate = min(768000, max(0, rate))
		}
	}
	duration := mediaDuration(meta.Format.Duration)
	if compatible && duration == 0 {
		duration = mediaDuration(videoDuration)
		if duration > 0 {
			out.note(stage, "duration_from_stream", "warning")
		}
	}
	out.Metadata.DurationMS = int(duration * 1000)
	if dimensionsRejected {
		severity := "warning"
		if video < 0 {
			severity = "error"
		}
		out.note(stage, "video_dimensions", severity)
	}
	if video < 0 && !dimensionsRejected {
		out.note(stage, "video_missing", "error")
	}
	if audio < 0 && (!dimensionsRejected || compatible) {
		out.note(stage, "audio_missing", "error")
	}
	maxDuration := 180.0
	if compatible {
		maxDuration = 300
	}
	if duration < 0.2 || duration > maxDuration {
		out.note(stage, "duration_out_of_range", "error")
	}
	if duration < 0.2 || duration > maxDuration || video < 0 || audio < 0 {
		return out, ErrInput
	}
	seconds := min(duration, MaxSeconds)
	base := append([]string{"-v", "warning", "-nostdin", "-filter_threads", "1", "-threads", "1"}, local...)
	base = append(base, "-i", inputName, "-t", strconv.FormatFloat(seconds, 'f', 3, 64), "-map_metadata", "-1")
	const webp, opus = "video.webp", "audio.ogg"
	if branding.Mark != "" {
		if err := os.WriteFile(filepath.Join(dir, "mark.txt"), []byte(branding.Mark), 0600); err != nil {
			return Sticker{}, err
		}
	}
	filter := videoFilter(framing, branding.Mark != "")
	stage = "webp"
	type webpPass struct{ quality, filter string }
	passes := []webpPass{{"45", filter}}
	if compatible {
		passes = append(passes, webpPass{"25", filter}, webpPass{"12", strings.Replace(filter, "fps=10,", "fps=6,", 1)})
	}
	var w []byte
	for i, pass := range passes {
		args := append(append([]string(nil), base...), "-y", "-map", fmt.Sprintf("0:%d", video), "-an", "-vf", pass.filter, "-c:v", "libwebp_anim", "-threads", "1", "-quality", pass.quality, "-loop", "0", "-fs", strconv.Itoa(maxOutput), webp)
		log, err := runEncoder(ctx, dir, args)
		out.commandNote(ctx, stage, log, err)
		if err != nil {
			return out, fmt.Errorf("encoding WebP: %w", err)
		}
		limit := int64(maxOutput)
		if compatible {
			limit -= 2048
		} // Reserve room for branding and the sound link.
		w, err = readOutput(filepath.Join(dir, webp), limit)
		if err == nil {
			break
		}
		if i+1 >= len(passes) || !errors.Is(err, errOutputSize) {
			return out, err
		}
		if i == 0 {
			out.note(stage, "reduced_quality_for_size", "warning")
		} else {
			out.note(stage, "reduced_fps_for_size", "warning")
		}
	}
	if compatible {
		var wrapped bool
		w, wrapped, err = ensureAnimation(w, int(math.Round(seconds*1000)))
		if err != nil {
			return out, err
		}
		if wrapped {
			out.note(stage, "still_wrapped_as_animation", "warning")
		}
	}
	out.Metadata.WebPBytes = len(w)
	if framing == FramingPreserve {
		clearAnimationBackground(w)
	}
	if !compatible && exif != nil {
		stage = "metadata"
		w, err = addStickerEXIF(w, exif)
		if err != nil {
			return out, err
		}
	}
	stage = "opus"
	audioArgs := append(base, "-map", fmt.Sprintf("0:%d", audio), "-vn", "-c:a", "libopus", "-ac", "1", "-ar", "48000", "-b:a", "32k", "-fs", "100000", opus)
	log, err = runEncoder(ctx, dir, audioArgs)
	out.commandNote(ctx, stage, log, err)
	if err != nil {
		return out, fmt.Errorf("encoding Opus: %w", err)
	}
	a, err := readOutput(filepath.Join(dir, opus), 100000)
	if err != nil {
		return out, err
	}
	out.Metadata.WebPBytes, out.Metadata.OpusBytes = len(w), len(a)
	if compatible {
		stage = "audio_check"
		out.AudioSeconds, err = checkOpus(ctx, dir, opus, &out)
		if err != nil {
			return out, err
		}
		out.Metadata.AudioMS = int(math.Round(out.AudioSeconds * 1000))
		if math.Abs(out.AudioSeconds-seconds) > 0.15 {
			out.note(stage, "audio_duration_mismatch", "warning")
		}
		stage = "metadata"
		w, err = AddSoundMetadata(w, a, branding)
		if err != nil {
			return out, err
		}
	}
	out.Metadata.WebPBytes = len(w)
	out.WebP, out.Opus, out.Seconds, out.Cut = w, a, seconds, duration > MaxSeconds
	return out, nil
}

func mediaDuration(raw string) float64 {
	d, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(d) || math.IsInf(d, 0) || d < 0 || d > 86_400 {
		return 0
	}
	return d
}

func runEncoder(ctx context.Context, dir string, args []string) (commandLog, error) {
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	cmd.Dir = dir
	var log commandLog
	cmd.Stderr = &log
	started := time.Now()
	err := cmd.Run()
	observe(ctx, cmd, started)
	return log, err
}

func checkOpus(ctx context.Context, dir, name string, out *Sticker) (float64, error) {
	cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "warning", "-xerror", "-nostdin", "-threads", "1", "-protocol_whitelist", "file", "-f", "ogg", "-i", name, "-map", "0:a:0", "-t", "6", "-f", "s16le", "pipe:1")
	cmd.Dir = dir
	var log commandLog
	cmd.Stderr = &log
	started := time.Now()
	pcm, err := cmd.Output()
	observe(ctx, cmd, started)
	out.commandNote(ctx, "audio_check", log, err)
	if err != nil {
		return 0, fmt.Errorf("decoding Opus: %w", err)
	}
	if len(pcm) == 0 {
		out.note("audio_check", "no_audio_samples", "error")
		return 0, errors.New("Opus sem amostras")
	}
	if bytes.Count(pcm, []byte{0}) == len(pcm) {
		out.note("audio_check", "digital_silence", "warning")
	}
	return float64(len(pcm)) / 96000, nil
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
