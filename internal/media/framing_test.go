package media

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRejectInvalidFraming(t *testing.T) {
	if _, err := (FFmpeg{}).ConvertFramed(t.Context(), nil, Framing(255)); err == nil || !strings.Contains(err.Error(), "framing") {
		t.Fatalf("expected invalid framing error, got %v", err)
	}
}

func TestFramingPixels(t *testing.T) {
	requireFFmpeg(t)
	// Use a moving test pattern so libwebp emits multiple ANMF chunks.
	for _, tc := range []struct {
		name, source string
		rotate       bool
		content      image.Rectangle
	}{
		{"portrait", "testsrc2=size=96x192:rate=10", false, image.Rect(128, 0, 384, 512)},
		{"landscape", "testsrc2=size=192x96:rate=10", false, image.Rect(0, 128, 512, 384)},
		{"square", "testsrc2=size=96x96:rate=10", false, image.Rect(0, 0, 512, 512)},
		{"rotation metadata", "testsrc2=size=192x96:rate=10", true, image.Rect(128, 0, 384, 512)},
		{"anamorphic", "testsrc2=size=96x96:rate=10,setsar=2", false, image.Rect(0, 128, 512, 384)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := (FFmpeg{Branding: Branding{Package: "Meu álbum", Author: "Equipe", Mark: "Sticker"}}).Convert(t.Context(), framingFixture(t, tc.source, tc.rotate))
			if err != nil {
				t.Fatal(err)
			}
			_, exif := splitSticker(t, got.WebP)
			checkStickerEXIF(t, exif)
			frames := decodeStickerFrames(t, got.WebP, true)
			for i, frame := range frames {
				for y := frame.Rect.Min.Y; y < frame.Rect.Max.Y; y++ {
					for x := frame.Rect.Min.X; x < frame.Rect.Max.X; x++ {
						var want uint8
						if image.Pt(x, y).In(tc.content) {
							want = 255
						}
						if a := frame.NRGBAAt(x, y).A; a != want {
							t.Fatalf("frame %d pixel (%d,%d): alpha=%d want %d", i, x, y, a, want)
						}
					}
				}
			}
		})
	}
}

func TestFramingFillAndLegacy(t *testing.T) {
	requireFFmpeg(t)
	// What looks like black padding at top and bottom is part of the original.
	// Red/blue edges are inside the clip but outside the centered square crop.
	const source = "color=green:size=192x96:rate=10,drawbox=x=0:y=0:w=32:h=ih:color=red:t=fill,drawbox=x=160:y=0:w=32:h=ih:color=blue:t=fill,drawbox=x=0:y=0:w=iw:h=8:color=black:t=fill,drawbox=x=0:y=88:w=iw:h=8:color=black:t=fill,drawbox=x=84:y=36:w=24:h=24:color=white:t=fill:enable='lt(t,0.3)'"
	input := framingFixture(t, source, false)
	convert := func(f FFmpeg, mode Framing) Sticker {
		t.Helper()
		got, err := f.ConvertFramed(t.Context(), input, mode)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	preserve := convert(FFmpeg{}, FramingPreserve)
	fill := convert(FFmpeg{}, FramingFill)
	if fill.Seconds != preserve.Seconds || fill.Cut != preserve.Cut || !bytes.Equal(normalizeOgg(t, fill.Opus), normalizeOgg(t, preserve.Opus)) {
		t.Fatal("fill changed duration or audio")
	}
	preserved := decodeStickerFrames(t, preserve.WebP, true)[0]
	fillFrames := decodeStickerFrames(t, fill.WebP, false)
	filled := fillFrames[0]
	for i, f := range fillFrames {
		for j := 3; j < len(f.Pix); j += 4 {
			if f.Pix[j] != 255 {
				t.Fatalf("fill frame %d: opacity=%d at pixel %d", i, f.Pix[j], j/4)
			}
		}
	}
	legacy := convert(FFmpeg{}, FramingLegacy)
	old := decodeStickerFrames(t, legacy.WebP, false)[0]
	marked := FFmpeg{Branding: Branding{Mark: "Sticker"}}
	preservedMark := decodeStickerFrames(t, convert(marked, FramingPreserve).WebP, true)[0]
	legacyMark := decodeStickerFrames(t, convert(marked, FramingLegacy).WebP, false)[0]
	green := func(c color.NRGBA) bool { return c.A == 255 && c.G > 80 && c.R < 40 && c.B < 40 }
	black := func(c color.NRGBA) bool { return c.A == 255 && c.R < 30 && c.G < 30 && c.B < 30 }
	white := func(c color.NRGBA) bool { return c.A == 255 && c.R > 200 && c.G > 200 && c.B > 200 }
	red := func(c color.NRGBA) bool { return c.A == 255 && c.R > 180 && c.G < 40 && c.B < 40 }
	blue := func(c color.NRGBA) bool { return c.A == 255 && c.B > 180 && c.G < 40 && c.R < 40 }
	transparent := func(c color.NRGBA) bool { return c.A == 0 }
	for _, probe := range []struct {
		name    string
		frame   *image.NRGBA
		x, y    int
		matches func(color.NRGBA) bool
	}{
		{"added padding", preserved, 256, 100, transparent},
		{"original black band retained", preserved, 256, 136, black},
		{"original left edge retained", preserved, 16, 256, red},
		{"original right edge retained", preserved, 496, 256, blue},
		{"left edge cropped", filled, 16, 256, green},
		{"right edge cropped", filled, 496, 256, green},
		{"fill center", filled, 256, 256, white},
		{"square marker extends horizontally", filled, 304, 256, white},
		{"square marker extends vertically", filled, 256, 304, white},
		{"square marker ends horizontally", filled, 336, 256, green},
		{"square marker ends vertically", filled, 256, 336, green},
		{"legacy black padding", old, 256, 100, black},
		{"preserve mark stays out of margin", preservedMark, 485, 485, transparent},
	} {
		if c := probe.frame.NRGBAAt(probe.x, probe.y); !probe.matches(c) {
			t.Errorf("%s at (%d,%d): %v", probe.name, probe.x, probe.y, c)
		}
	}
	// The white letters must be inside the content for preserve and in the old
	// bottom-right black pad for legacy. Neither region has white in the source.
	for _, mark := range []struct {
		frame *image.NRGBA
		area  image.Rectangle
	}{
		{preservedMark, image.Rect(400, 345, 505, 380)},
		{legacyMark, image.Rect(400, 470, 505, 510)},
	} {
		whitePixels := 0
		for y := mark.area.Min.Y; y < mark.area.Max.Y; y++ {
			for x := mark.area.Min.X; x < mark.area.Max.X; x++ {
				if white(mark.frame.NRGBAAt(x, y)) {
					whitePixels++
				}
			}
		}
		if whitePixels < 10 {
			t.Errorf("mark not visible in %v (%d white pixels)", mark.area, whitePixels)
		}
	}
}

func framingFixture(t *testing.T, source string, rotate bool) []byte {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "source.mp4")
	run := func(args ...string) ([]byte, error) {
		return exec.CommandContext(t.Context(), "ffmpeg", append([]string{"-v", "error", "-nostdin", "-y"}, args...)...).CombinedOutput()
	}
	if output, err := run("-f", "lavfi", "-i", source, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "0.6", "-c:v", "mpeg4", "-threads", "1", src); err != nil {
		t.Fatalf("fixture: %v: %s", err, output)
	}
	if rotate {
		rotated := filepath.Join(dir, "rotated.mp4")
		output, err := run("-display_rotation:v:0", "90", "-i", src, "-c", "copy", rotated)
		if err != nil && bytes.Contains(output, []byte("Unrecognized option")) {
			// Older FFmpeg versions used the rotate stream tag when remuxing.
			output, err = run("-i", src, "-c", "copy", "-metadata:s:v:0", "rotate=90", rotated)
		}
		if err != nil {
			t.Fatalf("rotation fixture: %v: %s", err, output)
		}
		src = rotated
	}
	input, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	return input
}

// Many FFmpeg builds decode still WebP but not animation. Decode each ANMF
// rectangle as a still, then compose it using WebP's blend/disposal flags so
// assertions inspect displayed RGBA pixels, not just the container alpha bit.
func decodeStickerFrames(t *testing.T, webp []byte, transparentBackground bool) []*image.NRGBA {
	t.Helper()
	u24 := func(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }
	type encodedFrame struct {
		rect  image.Rectangle
		data  []byte
		flags byte
	}
	var frames []encodedFrame
	var canvas image.Rectangle
	var anim bool
	var background color.NRGBA
	for rest := webp[12:]; len(rest) >= 8; {
		n := int(binary.LittleEndian.Uint32(rest[4:8]))
		if n < 0 || n > len(rest)-8 || n+n%2 > len(rest)-8 {
			t.Fatal("truncated WebP")
		}
		p := rest[8 : 8+n]
		switch string(rest[:4]) {
		case "VP8X":
			if n != 10 {
				t.Fatal("invalid VP8X")
			}
			canvas = image.Rect(0, 0, u24(p[4:])+1, u24(p[7:])+1)
		case "ANIM":
			if n != 6 || (transparentBackground && p[3] != 0) {
				t.Fatal("bad animation background")
			}
			anim = true
			background = color.NRGBA{R: p[2], G: p[1], B: p[0], A: p[3]}
		case "ANMF":
			if n < 24 {
				t.Fatal("invalid ANMF")
			}
			x, y, w, h := 2*u24(p), 2*u24(p[3:]), u24(p[6:])+1, u24(p[9:])+1
			rect := image.Rect(x, y, x+w, y+h)
			if !rect.In(canvas) {
				t.Fatalf("frame bounds %v outside canvas %v", rect, canvas)
			}
			frames = append(frames, encodedFrame{rect, p[16:], p[15]})
		}
		rest = rest[8+n+n%2:]
	}
	if !anim || canvas != image.Rect(0, 0, 512, 512) || len(frames) < 2 {
		t.Fatalf("expected ≥2 animated frames in 512x512; got %d in %v", len(frames), canvas)
	}
	decoded := make([]*image.NRGBA, 0, len(frames))
	current := image.NewNRGBA(canvas)
	bg := image.NewUniform(background)
	draw.Draw(current, canvas, bg, image.Point{}, draw.Src)
	for _, f := range frames {
		chunks := f.data
		if bytes.HasPrefix(chunks, []byte("ALPH")) {
			w, h := f.rect.Dx()-1, f.rect.Dy()-1
			vp8x := []byte{0x10, 0, 0, 0, byte(w), byte(w >> 8), 0, byte(h), byte(h >> 8), 0}
			chunks = append(appendWebPChunk(nil, "VP8X", vp8x), chunks...)
		}
		cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-f", "webp_pipe", "-i", "pipe:0", "-frames:v", "1", "-threads", "1", "-pix_fmt", "rgba", "-f", "rawvideo", "pipe:1")
		cmd.Stdin = bytes.NewReader(makeWebP(chunks))
		pix, err := cmd.Output()
		stride := f.rect.Dx() * 4
		if err != nil || len(pix) != stride*f.rect.Dy() {
			t.Fatalf("decode frame %v: %d bytes, %v", f.rect, len(pix), err)
		}
		op := draw.Over
		if f.flags&2 != 0 { // No blend: replace the frame rectangle.
			op = draw.Src
		}
		draw.Draw(current, f.rect, &image.NRGBA{Pix: pix, Stride: stride, Rect: f.rect}, f.rect.Min, op)
		decoded = append(decoded, &image.NRGBA{Pix: bytes.Clone(current.Pix), Stride: current.Stride, Rect: canvas})
		if f.flags&1 != 0 { // Dispose the rectangle to background before the next frame.
			draw.Draw(current, f.rect, bg, image.Point{}, draw.Src)
		}
	}
	return decoded
}
