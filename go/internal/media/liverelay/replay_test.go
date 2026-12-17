package liverelay

import (
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
)

// A new reader must receive the cached GOP (starting at the IDR) followed by
// the live packets in sequence order, including packets that arrive during
// OnPlay before gortsplib marks the reader active (the pending bridge).
func TestRelayReplaysCachedGOPAndBridgesLive(t *testing.T) {
	addr := freeAddr(t)
	r := &Relay{
		Address:          addr,
		GOPCache:         true,
		GOPCacheMaxBytes: 1 << 20,
		Logf:             t.Logf,
	}
	if err := r.Initialize(); err != nil {
		t.Fatalf("Relay.Initialize: %v", err)
	}
	defer r.Close()

	h264 := &format.H264{
		PayloadTyp:        96,
		SPS:               []byte{0x67, 0x42, 0xc0, 0x1f},
		PPS:               []byte{0x68, 0xce, 0x3c, 0x80},
		PacketizationMode: 1,
	}
	video := &description.Media{
		Type:    description.MediaTypeVideo,
		Formats: []format.Format{h264},
	}
	desc := &description.Session{Medias: []*description.Media{video}}
	if err := r.SetSource("cam", desc); err != nil {
		t.Fatalf("SetSource: %v", err)
	}

	feed := func(seq uint16, ts uint32, payload []byte) {
		r.WritePacketRTP("cam", video, &rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				PayloadType:    96,
				SequenceNumber: seq,
				Timestamp:      ts,
				Marker:         true,
				SSRC:           0x11223344,
			},
			Payload: payload,
		})
	}
	// GOP cached before the reader connects: IDR + P-frame.
	feed(1, 0, []byte{0x65, 0x88, 0x84})
	feed(2, 3600, []byte{0x41, 0x9a, 0x01})

	// Packets 3 and 4 arrive inside OnPlay (before gortsplib marks the new
	// session active); packet 5 arrives after PLAY, on the normal broadcast.
	var injected bool
	r.OnReaderPlay = func(path string) {
		if injected || path != "cam" {
			return
		}
		injected = true
		feed(3, 7200, []byte{0x41, 0x9a, 0x02})
		feed(4, 10800, []byte{0x41, 0x9a, 0x03})
	}

	u, err := base.ParseURL("rtsp://" + addr + "/cam")
	if err != nil {
		t.Fatal(err)
	}
	c := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host}
	proto := gortsplib.ProtocolTCP
	c.Protocol = &proto
	if err := c.Start(); err != nil {
		t.Fatalf("client Start: %v", err)
	}
	defer c.Close()
	d, _, err := c.Describe(u)
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if len(d.Medias) != 1 {
		t.Fatalf("got %d medias, want 1", len(d.Medias))
	}
	media := d.Medias[0]
	if _, err := c.Setup(d.BaseURL, media, 0, 0); err != nil {
		t.Fatalf("Setup: %v", err)
	}

	type seen struct {
		seq     uint16
		payload []byte
	}
	got := make(chan seen, 16)
	c.OnPacketRTP(media, media.Formats[0], func(pkt *rtp.Packet) {
		got <- seen{seq: pkt.SequenceNumber, payload: append([]byte(nil), pkt.Payload...)}
	})
	if _, err := c.Play(nil); err != nil {
		t.Fatalf("Play: %v", err)
	}
	feed(5, 14400, []byte{0x41, 0x9a, 0x04})

	want := []uint16{1, 2, 3, 4, 5}
	for i, wantSeq := range want {
		select {
		case s := <-got:
			if s.seq != wantSeq {
				t.Fatalf("packet %d seq = %d, want %d", i, s.seq, wantSeq)
			}
			if i == 0 && (len(s.payload) == 0 || s.payload[0]&0x1F != 5) {
				t.Fatalf("first packet payload = %x, want H264 IDR", s.payload)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for packet seq %d (got %d)", wantSeq, i)
		}
	}

	deadline := time.Now().Add(time.Second)
	for {
		r.mu.RLock()
		src := r.sources["cam"]
		r.mu.RUnlock()
		pending := 0
		if src != nil {
			src.mu.Lock()
			pending = len(src.pending)
			src.mu.Unlock()
		}
		if pending == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("pending reader still registered after live packet: %d", pending)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
