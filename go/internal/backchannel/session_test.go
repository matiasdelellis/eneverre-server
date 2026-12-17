package backchannel

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
	neturl "net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"

	nativeaac "eneverre/internal/aac"
	"eneverre/internal/g722"
)

func TestRedactURLError(t *testing.T) {
	err := &neturl.Error{
		Op:  "parse",
		URL: "rtsp://alice:s3cret@192.0.2.10:554/ch0?token=abc123",
		Err: errors.New("bad URL"),
	}
	got := redactURLError(err).Error()
	for _, leak := range []string{"alice", "s3cret", "abc123"} {
		if strings.Contains(got, leak) {
			t.Errorf("redacted error still contains %q: %s", leak, got)
		}
	}
	if !strings.Contains(got, "192.0.2.10:554/ch0") {
		t.Errorf("redacted error dropped the host/path: %s", got)
	}
}

func TestRedactBaseURL(t *testing.T) {
	u, err := base.ParseURL("rtsp://alice:s3cret@192.0.2.10:554/ch0?token=abc123")
	if err != nil {
		t.Fatal(err)
	}
	got := redactBaseURL(u)
	for _, leak := range []string{"alice", "s3cret", "abc123"} {
		if strings.Contains(got, leak) {
			t.Errorf("redacted URL still contains %q: %s", leak, got)
		}
	}
}

// testCamera is a minimal RTSP server advertising a listen-only audio track and
// a PCMA back channel, recording what a session sends it.
type testCamera struct {
	server *gortsplib.Server
	stream *gortsplib.ServerStream
	addr   string

	mu      sync.Mutex
	packets []*rtp.Packet
	played  chan struct{}
	once    sync.Once
}

func newTestCamera(t *testing.T) *testCamera {
	return newTestCameraWithBackchannel(t, &format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1})
}

func newTestCameraWithBackchannel(t *testing.T, backFormat format.Format) *testCamera {
	t.Helper()

	// Take a free port and hand it to the server. The gap between closing the
	// probe listener and the server binding is a test-only race we accept.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	cam := &testCamera{addr: addr, played: make(chan struct{})}
	cam.server = &gortsplib.Server{Handler: cam, RTSPAddress: addr}
	if err := cam.server.Start(); err != nil {
		t.Fatalf("start test camera: %v", err)
	}

	cam.stream = &gortsplib.ServerStream{
		Server: cam.server,
		Desc: &description.Session{Medias: []*description.Media{
			{
				Type:    description.MediaTypeAudio,
				Formats: []format.Format{&format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1}},
			},
			{
				Type:          description.MediaTypeAudio,
				IsBackChannel: true,
				Formats:       []format.Format{backFormat},
			},
		}},
	}
	if err := cam.stream.Initialize(); err != nil {
		t.Fatalf("init test stream: %v", err)
	}

	t.Cleanup(func() {
		cam.stream.Close()
		cam.server.Close()
	})
	return cam
}

func (c *testCamera) url() string { return fmt.Sprintf("rtsp://%s/talk", c.addr) }

func (c *testCamera) received() []*rtp.Packet {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*rtp.Packet(nil), c.packets...)
}

func (c *testCamera) OnConnOpen(*gortsplib.ServerHandlerOnConnOpenCtx)         {}
func (c *testCamera) OnConnClose(*gortsplib.ServerHandlerOnConnCloseCtx)       {}
func (c *testCamera) OnSessionOpen(*gortsplib.ServerHandlerOnSessionOpenCtx)   {}
func (c *testCamera) OnSessionClose(*gortsplib.ServerHandlerOnSessionCloseCtx) {}

func (c *testCamera) OnDescribe(
	*gortsplib.ServerHandlerOnDescribeCtx,
) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, c.stream, nil
}

func (c *testCamera) OnSetup(
	*gortsplib.ServerHandlerOnSetupCtx,
) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, c.stream, nil
}

func (c *testCamera) OnPlay(ctx *gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	ctx.Session.OnPacketRTPAny(func(_ *description.Media, _ format.Format, pkt *rtp.Packet) {
		c.mu.Lock()
		c.packets = append(c.packets, pkt)
		n := len(c.packets)
		c.mu.Unlock()
		if n >= 3 {
			c.once.Do(func() { close(c.played) })
		}
	})
	ctx.Session.OnPacketRTCPAny(func(*description.Media, rtcp.Packet) {})
	return &base.Response{StatusCode: base.StatusOK}, nil
}

// A session negotiates the back channel, streams silence to keep it warm, and
// carries fed audio — all through gortsplib's client.
func TestSessionTalksToCamera(t *testing.T) {
	cam := newTestCamera(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sess, err := Dial(ctx, cam.url(), "")
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer sess.Close()

	if sess.Codec() != codecPCMA {
		t.Errorf("Codec() = %q, want %q", sess.Codec(), codecPCMA)
	}

	// 8 kHz mono S16LE: 320 bytes is one 20 ms frame.
	sess.FeedPCM(make([]byte, 320), TargetRate)

	select {
	case <-cam.played:
	case <-time.After(5 * time.Second):
		t.Fatal("camera received no RTP within 5s")
	}

	pkts := cam.received()
	if pkts[0].PayloadType != 8 {
		t.Errorf("payload type = %d, want 8", pkts[0].PayloadType)
	}
	if !pkts[0].Marker {
		t.Error("first packet has no marker bit (RFC 3550: start of talkspurt)")
	}
	if len(pkts[0].Payload) != FrameSamples {
		t.Errorf("payload = %d bytes, want %d", len(pkts[0].Payload), FrameSamples)
	}
	for i := 1; i < len(pkts); i++ {
		if pkts[i].SequenceNumber != pkts[i-1].SequenceNumber+1 {
			t.Errorf("sequence jumped %d -> %d", pkts[i-1].SequenceNumber, pkts[i].SequenceNumber)
		}
		if pkts[i].Timestamp != pkts[i-1].Timestamp+FrameSamples {
			t.Errorf("timestamp stepped %d -> %d, want +%d",
				pkts[i-1].Timestamp, pkts[i].Timestamp, FrameSamples)
		}
		if pkts[i].SSRC != pkts[0].SSRC {
			t.Error("SSRC changed mid-stream")
		}
	}
}

func pcm16kBytes(n int) []byte {
	out := make([]byte, n*2)
	for i := range n {
		v := int16(12000 * math.Sin(2*math.Pi*440*float64(i)/16000))
		binary.LittleEndian.PutUint16(out[i*2:], uint16(v))
	}
	return out
}

// A PCM client talking to an AAC-LC backchannel gets server-encoded AUs (no
// client-side MediaCodec/WebCodecs): the camera track is 48 kHz mono, the
// client feeds 16 kHz PCM, and the server resamples, encodes and packetizes.
func TestSessionEncodesAACFromPCM(t *testing.T) {
	cfg := &mpeg4audio.AudioSpecificConfig{
		Type: mpeg4audio.ObjectTypeAACLC, SampleRate: 48000,
		ChannelConfig: 1, ChannelCount: 1,
	}
	back := &format.MPEG4Audio{
		PayloadTyp: 97, Config: cfg,
		SizeLength: 13, IndexLength: 3, IndexDeltaLength: 3,
	}
	cam := newTestCameraWithBackchannel(t, back)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sess, err := Dial(ctx, cam.url(), "")
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer sess.Close()
	if sess.Codec() != codecAAC {
		t.Fatalf("Codec() = %q, want %q", sess.Codec(), codecAAC)
	}

	sess.FeedPCM(pcm16kBytes(4096), 16000)
	select {
	case <-cam.played:
	case <-time.After(5 * time.Second):
		t.Fatal("camera received no AAC RTP within 5s")
	}

	pkts := cam.received()
	dec, err := nativeaac.NewDecoder([]byte{0x11, 0x88}) // AAC-LC 48 kHz mono
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	for i, pkt := range pkts[:3] {
		if pkt.PayloadType != 97 {
			t.Fatalf("packet %d payload type = %d, want 97", i, pkt.PayloadType)
		}
		if i > 0 {
			if pkt.SequenceNumber != pkts[i-1].SequenceNumber+1 {
				t.Fatalf("sequence jumped %d -> %d", pkts[i-1].SequenceNumber, pkt.SequenceNumber)
			}
			if pkt.Timestamp != pkts[i-1].Timestamp+1024 {
				t.Fatalf("timestamp stepped %d -> %d, want +1024", pkts[i-1].Timestamp, pkt.Timestamp)
			}
		}
		if !pkts[0].Marker {
			t.Fatal("first packet has no marker bit")
		}
		if len(pkt.Payload) < 4 {
			t.Fatalf("packet %d payload too short: %d", i, len(pkt.Payload))
		}
		// RFC 3640 AAC-hbr with 13-bit size + 3-bit index: two 16-bit bytes
		// of AU-header length, then a 16-bit AU header, then the AU.
		if got := binary.BigEndian.Uint16(pkt.Payload[:2]); got != 16 {
			t.Fatalf("packet %d AU-headers-length = %d, want 16", i, got)
		}
		pcm, err := dec.Decode(nil, pkt.Payload[4:])
		if err != nil {
			t.Fatalf("packet %d decode: %v", i, err)
		}
		if len(pcm) != 1024 {
			t.Fatalf("packet %d decoded %d samples, want 1024", i, len(pcm))
		}
	}
}

// A PCM client talking to a G.722 backchannel gets server-encoded 20 ms frames
// with the RFC 3551 8 kHz RTP clock (timestamp +160 per 320 PCM samples).
func TestSessionEncodesG722FromPCM(t *testing.T) {
	cam := newTestCameraWithBackchannel(t, &format.G722{})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sess, err := Dial(ctx, cam.url(), "")
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer sess.Close()
	if sess.Codec() != codecG722 {
		t.Fatalf("Codec() = %q, want %q", sess.Codec(), codecG722)
	}

	sess.FeedPCM(pcm16kBytes(640), 16000)
	select {
	case <-cam.played:
	case <-time.After(5 * time.Second):
		t.Fatal("camera received no G.722 RTP within 5s")
	}

	pkts := cam.received()
	var dec g722.Decoder
	pcm := make([]int16, G722FrameSamples)
	for i, pkt := range pkts[:3] {
		if pkt.PayloadType != 9 {
			t.Fatalf("packet %d payload type = %d, want 9", i, pkt.PayloadType)
		}
		if len(pkt.Payload) != G722FrameSamples/2 {
			t.Fatalf("packet %d payload = %d bytes, want %d", i, len(pkt.Payload), G722FrameSamples/2)
		}
		if i > 0 {
			if pkt.SequenceNumber != pkts[i-1].SequenceNumber+1 {
				t.Fatalf("sequence jumped %d -> %d", pkts[i-1].SequenceNumber, pkt.SequenceNumber)
			}
			if pkt.Timestamp != pkts[i-1].Timestamp+G722RTPTicks {
				t.Fatalf("timestamp stepped %d -> %d, want +%d",
					pkts[i-1].Timestamp, pkt.Timestamp, G722RTPTicks)
			}
		}
		if n := dec.Decode(pcm, pkt.Payload); n != G722FrameSamples {
			t.Fatalf("packet %d decoded %d samples, want %d", i, n, G722FrameSamples)
		}
	}
}

// Two owners can race to close the same session — the talk handler's deferred
// Close and the shutdown path's CloseAllTalk.
func TestSessionCloseIdempotent(t *testing.T) {
	cam := newTestCamera(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sess, err := Dial(ctx, cam.url(), "")
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}

	done := make(chan struct{}, 2)
	for range 2 {
		go func() {
			sess.Close()
			done <- struct{}{}
		}()
	}
	for range 2 {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("Close did not return")
		}
	}

	// Feeding a closed session must not panic or block.
	sess.FeedPCM(make([]byte, 320), TargetRate)
}

// Dial must not outlive a cancelled context even when the camera stalls.
func TestDialRespectsContext(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		<-make(chan struct{}) // never answer
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	start := time.Now()
	if _, err := Dial(ctx, "rtsp://"+l.Addr().String()+"/talk", ""); err == nil {
		t.Fatal("want an error from a camera that never answers")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("Dial took %s, want it bounded by the context", elapsed)
	}
}
