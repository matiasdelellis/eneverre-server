package recorder

import (
	"testing"
	"time"

	nativeaac "eneverre/internal/aac"
)

// Feeding 8 kHz G.711-sized packets must emit one AAC-LC AU per 1024 samples
// with a continuous 8 kHz timeline and decode cleanly.
func TestPCMAACEncoder(t *testing.T) {
	enc, err := newPCMAACEncoder(8000)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := nativeaac.NewDecoder([]byte{0x15, 0x88}) // AAC-LC 8 kHz mono
	if err != nil {
		t.Fatal(err)
	}

	const packets = 26 // 26 * 160 = 4160 samples = 4 complete AAC frames
	basePTS := int64(1000)
	baseNTP := time.Unix(1_700_000_000, 0)
	var got []*sample
	pcm := make([]int16, 160)
	for i := range pcm {
		pcm[i] = int16(i*17 - 1000)
	}
	for i := 0; i < packets; i++ {
		out, err := enc.feed(pcm, basePTS+int64(i*160), baseNTP.Add(time.Duration(i)*20*time.Millisecond))
		if err != nil {
			t.Fatalf("feed %d: %v", i, err)
		}
		got = append(got, out...)
	}
	if len(got) != 4 {
		t.Fatalf("got %d AAC frames, want 4", len(got))
	}
	for i, s := range got {
		wantDTS := basePTS + int64(i)*1024
		if s.dts != wantDTS {
			t.Errorf("frame %d dts = %d, want %d", i, s.dts, wantDTS)
		}
		wantNTP := baseNTP.Add(time.Duration(i) * 128 * time.Millisecond)
		if d := s.ntp.Sub(wantNTP); d < -time.Millisecond || d > time.Millisecond {
			t.Errorf("frame %d ntp = %s, want %s (±1ms)", i, s.ntp, wantNTP)
		}
		p, err := dec.Decode(nil, s.Payload)
		if err != nil {
			t.Fatalf("frame %d decode: %v", i, err)
		}
		if len(p) != 1024 {
			t.Fatalf("frame %d decoded %d samples, want 1024", i, len(p))
		}
	}
}

func TestMpeg4AudioTrackCodec(t *testing.T) {
	for _, rate := range []int{8000, 16000} {
		c := mpeg4AudioTrackCodec(rate)
		if c == nil {
			t.Fatalf("nil codec for %d", rate)
		}
	}
}

func TestDecodeG711Samples(t *testing.T) {
	for _, tc := range []struct {
		name  string
		byte  byte
		mulaw bool
	}{
		{"A-law", 0xD5, false},
		{"mu-law", 0xFF, true},
	} {
		got := decodeG711Samples([]byte{tc.byte, tc.byte}, tc.mulaw)
		if len(got) != 2 {
			t.Fatalf("%s decoded %d samples, want 2", tc.name, len(got))
		}
		if got[0] != got[1] {
			t.Fatalf("%s repeating byte decoded unevenly: %v", tc.name, got)
		}
		// Silence must stay inaudibly small despite codec rounding.
		if got[0] < -64 || got[0] > 64 {
			t.Fatalf("%s silence decoded as %d", tc.name, got[0])
		}
	}
}
