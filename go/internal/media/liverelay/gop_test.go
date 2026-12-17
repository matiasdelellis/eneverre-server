package liverelay

import (
	"testing"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
)

func TestKeyframeStartDetection(t *testing.T) {
	h264Cases := []struct {
		name string
		in   []byte
		want bool
	}{
		{"idr single nal", []byte{0x65, 0x88, 0x84}, true},
		{"p frame", []byte{0x41, 0x9a, 0x01}, false},
		{"fu-a start idr", []byte{0x7c, 0x85, 0x88}, true},
		{"fu-a continuation", []byte{0x7c, 0x05, 0x88}, false},
		{"fu-a start non-idr", []byte{0x7c, 0x81, 0x9a}, false},
		{"fu-b start idr", []byte{0x7d, 0x85, 0x88}, true},
		{"stap-a with idr", []byte{0x78, 0x00, 0x03, 0x67, 0x42, 0xc0, 0x00, 0x02, 0x65, 0x88}, true},
		{"stap-a without idr", []byte{0x78, 0x00, 0x03, 0x67, 0x42, 0xc0, 0x00, 0x02, 0x41, 0x9a}, false},
		{"stap-a truncated", []byte{0x78, 0x00, 0x09, 0x67}, false},
		{"empty", nil, false},
	}
	for _, tc := range h264Cases {
		t.Run("h264/"+tc.name, func(t *testing.T) {
			if got := h264KeyframeStart(tc.in); got != tc.want {
				t.Fatalf("h264KeyframeStart(%x) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}

	h265Cases := []struct {
		name string
		in   []byte
		want bool
	}{
		{"idr w radl", []byte{19 << 1, 0x01}, true},
		{"idr n lp", []byte{20 << 1, 0x01}, true},
		{"cra", []byte{21 << 1, 0x01}, true},
		{"p frame", []byte{1 << 1, 0x01}, false},
		{"fu start idr", []byte{49 << 1, 0x01, 0x80 | 19}, true},
		{"fu continuation", []byte{49 << 1, 0x01, 19}, false},
		{"fu start non-idr", []byte{49 << 1, 0x01, 0x80 | 1}, false},
		{"ap with idr", []byte{48 << 1, 0x01, 0x00, 0x02, 19 << 1, 0x01}, true},
		{"ap without idr", []byte{48 << 1, 0x01, 0x00, 0x02, 1 << 1, 0x01}, false},
		{"empty", nil, false},
	}
	for _, tc := range h265Cases {
		t.Run("h265/"+tc.name, func(t *testing.T) {
			if got := h265KeyframeStart(tc.in); got != tc.want {
				t.Fatalf("h265KeyframeStart(%x) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestGOPCacheResetsOnKeyframeAndBounds(t *testing.T) {
	h264 := &format.H264{PayloadTyp: 96, SPS: []byte{0x67}, PPS: []byte{0x68}, PacketizationMode: 1}
	video := &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{h264}}
	audio := &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{&format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 8}}}
	desc := &description.Session{Medias: []*description.Media{video, audio}}

	c := newGOPCache(desc, 1<<20)
	if c == nil || c.codec != videoCodecH264 || c.videoMedia != video {
		t.Fatalf("unexpected cache: %+v", c)
	}
	logf := func(string, ...any) {}
	pkt := func(ts uint32, payload []byte) *rtp.Packet {
		return &rtp.Packet{
			Header:  rtp.Header{Version: 2, PayloadType: 96, Timestamp: ts},
			Payload: payload,
		}
	}

	// Audio before the first keyframe is not cached.
	c.observe(audio, &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 8}, Payload: []byte{1, 2}}, logf)
	if c.valid || len(c.entries) != 0 {
		t.Fatalf("audio before keyframe was cached: valid=%v entries=%d", c.valid, len(c.entries))
	}

	// First keyframe starts the GOP.
	idr := []byte{0x65, 0x88, 0x84}
	c.observe(video, pkt(100, idr), logf)
	if !c.valid || len(c.entries) != 1 {
		t.Fatalf("keyframe not cached: valid=%v entries=%d", c.valid, len(c.entries))
	}
	idr[0] = 0 // mutate caller buffer: cache must own a copy
	if c.entries[0].pkt.Payload[0] != 0x65 {
		t.Fatal("cached payload aliases caller buffer")
	}
	// Audio and more video of the same GOP are appended.
	c.observe(audio, &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 8}, Payload: []byte{1, 2}}, logf)
	c.observe(video, pkt(100, []byte{0x65, 0x11}), logf) // same access unit
	c.observe(video, pkt(4600, []byte{0x41, 0x9a, 0x01}), logf)
	if !c.valid || len(c.entries) != 4 || c.entries[1].media != audio {
		t.Fatalf("GOP entries = %d valid=%v, want 4 with audio", len(c.entries), c.valid)
	}

	// Next keyframe starts a fresh GOP.
	c.observe(video, pkt(8200, []byte{0x65, 0x22}), logf)
	if !c.valid || len(c.entries) != 1 || c.entries[0].pkt.Timestamp != 8200 {
		t.Fatalf("cache did not reset on keyframe: valid=%v entries=%d", c.valid, len(c.entries))
	}

	// Exceeding the byte bound invalidates the cache until the next keyframe.
	small := newGOPCache(desc, 200)
	small.observe(video, pkt(0, make([]byte, 300)), logf)
	if small.valid || len(small.entries) != 0 {
		t.Fatalf("oversized GOP was cached: valid=%v entries=%d", small.valid, len(small.entries))
	}
	small.observe(video, pkt(4600, []byte{0x41, 0x9a}), logf)
	if small.valid || len(small.entries) != 0 {
		t.Fatal("mid-GOP packet re-enabled invalidated cache")
	}
	// A new keyframe that fits re-enables it.
	small.observe(video, pkt(8200, []byte{0x65, 0x22}), logf)
	if !small.valid || len(small.entries) != 1 {
		t.Fatal("next keyframe did not re-enable cache")
	}

	// A stream with no video track has no GOP cache.
	noVideo := &description.Session{Medias: []*description.Media{{
		Type:    description.MediaTypeAudio,
		Formats: []format.Format{&format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 8}},
	}}}
	if newGOPCache(noVideo, 1<<20) != nil {
		t.Fatal("cache created without a supported video track")
	}
}
