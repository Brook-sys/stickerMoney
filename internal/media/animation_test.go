package media

import (
	"encoding/binary"
	"testing"
)

func TestWrapStillAsAnimation(t *testing.T) {
	// VP8L header with a 512x512 alpha canvas. No pixel data is needed to test muxing.
	w := []byte("RIFF\x00\x00\x00\x00WEBP")
	still := make([]byte, 5)
	still[0] = 0x2f
	binary.LittleEndian.PutUint32(still[1:], 511|511<<14|1<<28)
	w = appendWebPChunk(w, "VP8L", still)
	binary.LittleEndian.PutUint32(w[4:], uint32(len(w)-8))
	got, wrapped, err := ensureAnimation(w, 850)
	if err != nil || !wrapped {
		t.Fatalf("wrapped=%v, err=%v", wrapped, err)
	}
	if got[20] != 0x12 || string(got[44:48]) != "ANMF" || got[64] != 82 || got[65] != 3 || got[66] != 0 || string(got[68:72]) != "VP8L" {
		t.Fatalf("unexpected wrapper: %x", got)
	}
	if _, wrapped, err := ensureAnimation(got, 850); err != nil || wrapped {
		t.Fatalf("existing animation: %v %v", wrapped, err)
	}
}
