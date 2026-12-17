package recorder

import (
	"net"
	"sync"
	"testing"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

// testStreamCamera is a minimal RTSP server that publishes a video track and
// optionally one audio track, captures RTCP sent by the recorder, and signals
// when PLAY has been requested. Tests can then push RTP packets via writeVideo
// and writeAudio, exercising the real gortsplib client/decoder path.
type testStreamCamera struct {
	server *gortsplib.Server
	stream *gortsplib.ServerStream
	addr   string

	videoMedia *description.Media
	audioMedia *description.Media

	played   chan struct{}
	playOnce sync.Once

	mu   sync.Mutex
	rtcp []rtcp.Packet
}

func newTestStreamCamera(t *testing.T, video, audio format.Format) *testStreamCamera {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	medias := []*description.Media{{
		Type:    description.MediaTypeVideo,
		Formats: []format.Format{video},
	}}
	if audio != nil {
		medias = append(medias, &description.Media{
			Type:    description.MediaTypeAudio,
			Formats: []format.Format{audio},
		})
	}

	cam := &testStreamCamera{
		addr:       addr,
		played:     make(chan struct{}),
		videoMedia: medias[0],
	}
	if audio != nil {
		cam.audioMedia = medias[1]
	}
	cam.server = &gortsplib.Server{Handler: cam, RTSPAddress: addr}
	if err := cam.server.Start(); err != nil {
		t.Fatalf("start test camera: %v", err)
	}
	cam.stream = &gortsplib.ServerStream{
		Server: cam.server,
		Desc:   &description.Session{Medias: medias},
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

func (c *testStreamCamera) url() string { return "rtsp://" + c.addr + "/stream" }

func (c *testStreamCamera) OnConnOpen(*gortsplib.ServerHandlerOnConnOpenCtx)   {}
func (c *testStreamCamera) OnConnClose(*gortsplib.ServerHandlerOnConnCloseCtx) {}
func (c *testStreamCamera) OnSessionOpen(*gortsplib.ServerHandlerOnSessionOpenCtx) {
}
func (c *testStreamCamera) OnSessionClose(*gortsplib.ServerHandlerOnSessionCloseCtx) {
}
func (c *testStreamCamera) OnDescribe(
	*gortsplib.ServerHandlerOnDescribeCtx,
) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, c.stream, nil
}
func (c *testStreamCamera) OnSetup(
	*gortsplib.ServerHandlerOnSetupCtx,
) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, c.stream, nil
}
func (c *testStreamCamera) OnPlay(ctx *gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	ctx.Session.OnPacketRTCPAny(func(_ *description.Media, pkt rtcp.Packet) {
		c.mu.Lock()
		c.rtcp = append(c.rtcp, pkt)
		c.mu.Unlock()
	})
	c.playOnce.Do(func() { close(c.played) })
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func (c *testStreamCamera) receivedRTCP() []rtcp.Packet {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]rtcp.Packet(nil), c.rtcp...)
}

func (c *testStreamCamera) writeVideo(pkt *rtp.Packet) error {
	return c.stream.WritePacketRTP(c.videoMedia, pkt)
}

func (c *testStreamCamera) writeAudio(pkt *rtp.Packet) error {
	return c.stream.WritePacketRTP(c.audioMedia, pkt)
}
