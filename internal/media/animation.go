package media

import "encoding/binary"

// libwebp can collapse a visually constant clip to a still image. The native
// sound sticker envelope declares an animation; wrap that bitstream as one frame.
func ensureAnimation(w []byte, durationMS int) ([]byte, bool, error) {
	le := binary.LittleEndian
	if len(w) < 20 || len(w) >= maxOutput || string(w[:4]) != "RIFF" || string(w[8:12]) != "WEBP" || le.Uint32(w[4:]) != uint32(len(w)-8) {
		return nil, false, errWebP
	}
	var canvas [10]byte
	var image []byte
	for at := 12; at < len(w); {
		if len(w)-at < 8 {
			return nil, false, errWebP
		}
		size := uint64(le.Uint32(w[at+4:]))
		end := uint64(at) + 8 + size + size%2
		if end > uint64(len(w)) {
			return nil, false, errWebP
		}
		chunk := w[at:int(end)]
		switch string(chunk[:4]) {
		case "VP8X":
			if at != 12 || size != 10 {
				return nil, false, errWebP
			}
			copy(canvas[:], chunk[8:])
		case "ANMF":
			if canvas[0]&2 == 0 || size < 16 {
				return nil, false, errWebP
			}
			return w, false, nil
		case "ALPH", "VP8 ", "VP8L":
			if at == 12 {
				var err error
				canvas, err = simpleCanvas(chunk)
				if err != nil {
					return nil, false, err
				}
			}
			image = append(image, chunk...)
		}
		at = int(end)
	}
	if len(image) == 0 || canvas[0]&2 != 0 {
		return nil, false, errWebP
	}
	canvas[0] = canvas[0]&0x10 | 2
	frame := make([]byte, 16, 16+len(image))
	copy(frame[6:12], canvas[4:])
	frame[12], frame[13], frame[14] = byte(durationMS), byte(durationMS>>8), byte(durationMS>>16)
	frame[15] = 2 // no blend
	out := append([]byte(nil), w[:12]...)
	out = appendWebPChunk(out, "VP8X", canvas[:])
	out = appendWebPChunk(out, "ANIM", make([]byte, 6))
	out = appendWebPChunk(out, "ANMF", append(frame, image...))
	if len(out) >= maxOutput {
		return nil, false, errOutputSize
	}
	le.PutUint32(out[4:], uint32(len(out)-8))
	return out, true, nil
}
