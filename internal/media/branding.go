package media

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxBrandingName = 80 // Unicode code points
	MaxBrandingMark = 24
)

// Branding is a snapshot for one conversion. Empty fields disable their effects.
// Package and Author are either both set or both empty. Mark is independent.
type Branding struct {
	Package, Author, Mark string
}

var ErrBranding = errors.New("informe pacote e autor juntos (até 80 caracteres cada) e uma marca de até 24 caracteres, sem quebras de linha ou caracteres de controle")

func (b Branding) Validate() error {
	if (b.Package == "") != (b.Author == "") || !validBrandingText(b.Package, MaxBrandingName) || !validBrandingText(b.Author, MaxBrandingName) || !validBrandingText(b.Mark, MaxBrandingMark) {
		return ErrBranding
	}
	return nil
}

func validBrandingText(s string, limit int) bool {
	return len(s) <= limit*utf8.UTFMax && utf8.ValidString(s) && utf8.RuneCountInString(s) <= limit && strings.TrimSpace(s) == s && !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
	})
}

var errWebP = errors.New("WebP produzido pelo conversor com contêiner inesperado")
var errOutputSize = errors.New("saída vazia ou acima do limite experimental")

// AddSoundMetadata replaces the sticker EXIF on bounded converter output.
// Pass the same Branding used during conversion and the exact unencrypted
// Ogg/Opus bytes that will be uploaded. This does not decode or validate audio
// or alter the WebP bitstream (including any already-rendered mark).
func AddSoundMetadata(webp, opus []byte, b Branding) ([]byte, error) {
	if err := b.Validate(); err != nil {
		return nil, err
	}
	if len(opus) == 0 {
		return nil, errOutputSize
	}
	hash := sha256.Sum256(opus)
	exif, err := stickerEXIFWithSound(b, base64.StdEncoding.EncodeToString(hash[:]))
	if err != nil {
		return nil, err
	}
	return addStickerEXIF(webp, exif)
}

func stickerEXIF(b Branding) ([]byte, error) {
	return stickerEXIFWithSound(b, "")
}

// The private 0x5741 (WA) EXIF tag contains UTF-8 JSON. The names determine
// the pack ID independently of the visible mark and of the audio bytes.
func stickerEXIFWithSound(b Branding, soundSHA256 string) ([]byte, error) {
	packID := sha256.Sum256([]byte(b.Package + "\x00" + b.Author))
	payload, err := json.Marshal(struct {
		ID          string   `json:"sticker-pack-id"`
		Name        string   `json:"sticker-pack-name"`
		Author      string   `json:"sticker-pack-publisher"`
		Emojis      []string `json:"emojis"`
		SoundSHA256 string   `json:"sound-sha256,omitempty"`
	}{hex.EncodeToString(packID[:16]), b.Package, b.Author, []string{}, soundSHA256})
	if err != nil {
		return nil, err
	}
	// Preserve the original branding-only format. The sound sticker format
	// follows WA-audio-stickers and wa-sound-sticker: MM with a zero next IFD.
	var order binary.ByteOrder = binary.LittleEndian
	endian, tiffHeaderSize := "II", 22
	if soundSHA256 != "" {
		order, endian, tiffHeaderSize = binary.BigEndian, "MM", 26
	}
	exif := make([]byte, tiffHeaderSize, tiffHeaderSize+len(payload))
	copy(exif, endian)
	order.PutUint16(exif[2:], 42)      // TIFF magic
	order.PutUint32(exif[4:], 8)       // Offset to first IFD
	order.PutUint16(exif[8:], 1)       // Number of IFD entries
	order.PutUint16(exif[10:], 0x5741) // WA tag
	order.PutUint16(exif[12:], 7)      // UNDEFINED byte type
	order.PutUint32(exif[14:], uint32(len(payload)))
	order.PutUint32(exif[18:], uint32(tiffHeaderSize)) // Offset to JSON
	return append(exif, payload...), nil
}

// addStickerEXIF works on bounded encoder output, not arbitrary input. It
// copies animation/bitstream chunks verbatim, sets the EXIF flag, and replaces
// any previous EXIF chunk. A one-frame encode may use the simple WebP layout.
func addStickerEXIF(webp, exif []byte) ([]byte, error) {
	le := binary.LittleEndian
	if len(webp) < 20 || len(webp) >= maxOutput || string(webp[:4]) != "RIFF" || string(webp[8:12]) != "WEBP" || le.Uint32(webp[4:]) != uint32(len(webp)-8) {
		return nil, errWebP
	}
	const exifFlag = 1 << 3
	out := append([]byte(nil), webp[:12]...)
	if string(webp[12:16]) != "VP8X" {
		vp8x, err := simpleCanvas(webp[12:])
		if err != nil {
			return nil, err
		}
		vp8x[0] |= exifFlag
		out = appendWebPChunk(out, "VP8X", vp8x[:])
	}
	seenEXIF := false
	for i := 12; i < len(webp); {
		if len(webp)-i < 8 {
			return nil, errWebP
		}
		kind := string(webp[i : i+4])
		size := le.Uint32(webp[i+4:])
		n := uint64(size) + uint64(size%2)
		if n > uint64(len(webp)-i-8) {
			return nil, errWebP
		}
		end := i + 8 + int(n)
		switch kind {
		case "VP8X":
			if i != 12 || size != 10 {
				return nil, errWebP
			}
			out = append(out, webp[i:end]...)
			out[len(out)-10] |= exifFlag
		case "EXIF": // Replaced below.
		case "XMP ":
			if !seenEXIF {
				out = appendWebPChunk(out, "EXIF", exif)
				seenEXIF = true
			}
			out = append(out, webp[i:end]...)
		default:
			out = append(out, webp[i:end]...)
		}
		i = end
	}
	if !seenEXIF {
		out = appendWebPChunk(out, "EXIF", exif)
	}
	if len(out) >= maxOutput {
		return nil, errOutputSize
	}
	le.PutUint32(out[4:], uint32(len(out)-8))
	return out, nil
}

func simpleCanvas(chunk []byte) (vp8x [10]byte, err error) {
	le := binary.LittleEndian
	size := le.Uint32(chunk[4:])
	if uint64(size)+uint64(size%2) != uint64(len(chunk)-8) {
		return vp8x, errWebP
	}
	data := chunk[8 : 8+int(size)]
	var w, h uint32
	switch string(chunk[:4]) {
	case "VP8 ":
		if len(data) < 10 || string(data[3:6]) != "\x9d\x01\x2a" {
			return vp8x, errWebP
		}
		w, h = uint32(le.Uint16(data[6:])&0x3fff), uint32(le.Uint16(data[8:])&0x3fff)
	case "VP8L":
		if len(data) < 5 || data[0] != 0x2f {
			return vp8x, errWebP
		}
		bits := le.Uint32(data[1:])
		w, h = (bits&0x3fff)+1, (bits>>14&0x3fff)+1
		if bits&(1<<28) != 0 {
			vp8x[0] = 1 << 4 // alpha
		}
	default:
		return vp8x, errWebP
	}
	if w == 0 || h == 0 {
		return vp8x, errWebP
	}
	// Both simple formats encode dimensions with only 14 bits.
	le.PutUint16(vp8x[4:], uint16(w-1))
	le.PutUint16(vp8x[7:], uint16(h-1))
	return vp8x, nil
}

func appendWebPChunk(out []byte, kind string, data []byte) []byte {
	out = append(out, kind...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(data)))
	out = append(out, data...)
	if len(data)%2 != 0 {
		out = append(out, 0)
	}
	return out
}
