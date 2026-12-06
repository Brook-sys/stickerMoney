package media

import "encoding/binary"

// Framing determines how a video is fitted into the sticker's square canvas.
type Framing uint8

const (
	// FramingPreserve keeps the whole video and pads unused space with transparency.
	FramingPreserve Framing = iota
	// FramingFill crops the video centrally to fill the square without stretching.
	FramingFill
	// FramingLegacy keeps the pre-transparent black padding and mark placement
	// available for an explicit rollout rollback.
	FramingLegacy
)

const legacyMarkFilter = ",drawtext=textfile=mark.txt:expansion=none:fontsize=16:fontcolor=white:box=1:boxcolor=black@0.7:boxborderw=4:x=w-tw-12:y=h-th-12"

func videoFilter(framing Framing, marked bool) string {
	if framing == FramingLegacy {
		filter := "fps=10,scale=512:512:force_original_aspect_ratio=decrease:force_divisible_by=2,pad=512:512:(ow-iw)/2:(oh-ih)/2"
		if marked {
			filter += legacyMarkFilter
		}
		return filter
	}
	// FFmpeg applies display rotation before this filter. Use display aspect ratio
	// (dar), not raw dimensions, so anamorphic sources also get square pixels.
	filter := "fps=10,"
	if framing == FramingFill {
		// Crop before scaling so even an extreme source aspect ratio cannot make
		// us allocate a huge intermediate frame. Crop offsets default to center.
		filter += "crop=w='max(1,round(iw/max(dar,1)))':h='max(1,round(ih*min(dar,1)))':exact=1,scale=512:512"
	} else {
		// Multiples of four keep the centered pad offsets even for 4:2:0 chroma.
		filter += "scale=w='4*max(1,round(128*min(dar,1)))':h='4*max(1,round(128/max(dar,1)))'"
	}
	filter += ",setsar=1,format=yuva420p"
	if marked {
		// Draw after any crop but before padding so even clipped text cannot
		// leak into the margins. Use an opaque box: drawtext in some builds
		// can reduce the alpha of opaque video under a translucent box.
		// Keep text literal via a fixed relative path.
		filter += ",drawtext=textfile=mark.txt:expansion=none:fontsize='max(1,min(16,min(w/32,h/2)))':fontcolor=white:box=1:boxcolor=black:boxborderw=4:x='max(4,w-tw-12)':y='max(4,h-th-12)'"
	}
	if framing == FramingPreserve {
		// The input to pad must already have an alpha plane; black@0 on an
		// opaque pixel format would produce a black border instead.
		filter += ",pad=512:512:(ow-iw)/2:(oh-ih)/2:color=black@0"
	}
	return filter
}

// clearAnimationBackground makes the ANIM background transparent. The encoder
// can optimize transparent margins out of frame rectangles; decoders that use
// the background hint must not fill that unused space with an opaque color.
// Only bounded encoder output reaches this function. Still WebP has no ANIM.
func clearAnimationBackground(webp []byte) {
	if len(webp) < 12 || string(webp[:4]) != "RIFF" || string(webp[8:12]) != "WEBP" {
		return
	}
	for rest := webp[12:]; len(rest) >= 8; {
		n := uint64(binary.LittleEndian.Uint32(rest[4:]))
		padded := n + n%2
		if padded > uint64(len(rest)-8) {
			return
		}
		if string(rest[:4]) == "ANIM" && n == 6 {
			clear(rest[8:12])
			return
		}
		rest = rest[8+padded:]
	}
}
