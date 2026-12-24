package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
	"github.com/pion/rtp"

	"eneverre/internal/camera"
	"eneverre/internal/media/recorder"
)

func TestHealthLog(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	h := newHealthLog(t0)

	h.up(at(time.Minute)) // first connection: nothing to end
	if s := h.snapshot(at(time.Hour)); s.Drops != 0 || s.Down || !s.Since.Equal(t0) || !s.LastDrop.IsZero() {
		t.Fatalf("healthy camera: %+v", s)
	}

	// The retries that fail while the camera is off are one outage.
	h.down(at(time.Hour), CauseClosed)
	h.down(at(time.Hour+time.Minute), CauseUnreachable)
	h.down(at(time.Hour+2*time.Minute), CauseUnreachable)
	s := h.snapshot(at(time.Hour + 10*time.Minute))
	if s.Drops != 1 || !s.Down || s.Downtime != 10*time.Minute || s.LastCause != CauseUnreachable || !s.LastDrop.Equal(at(time.Hour)) {
		t.Fatalf("outage in progress: %+v", s)
	}
	h.up(at(time.Hour + 20*time.Minute))
	h.down(at(3*time.Hour), CauseStalled)
	h.up(at(3*time.Hour + 5*time.Minute))
	s = h.snapshot(at(4 * time.Hour))
	if s.Drops != 2 || s.Down || s.Downtime != 25*time.Minute || s.LastCause != CauseStalled {
		t.Fatalf("two finished outages: %+v", s)
	}

	// 25h10m: the first outage (1h00-1h20) straddles the start of the window.
	s = h.snapshot(at(25*time.Hour + 10*time.Minute))
	if s.Drops != 2 || s.Downtime != 15*time.Minute || !s.Since.Equal(at(time.Hour+10*time.Minute)) {
		t.Fatalf("straddling the window: %+v", s)
	}
	if s = h.snapshot(at(40 * time.Hour)); s.Drops != 0 || s.Downtime != 0 || s.LastCause != "" {
		t.Fatalf("everything is older than the window: %+v", s)
	}
}

func TestHealthLogIsBounded(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	h := newHealthLog(t0)
	for i := range maxOutages + 5 {
		h.down(t0.Add(time.Duration(2*i)*time.Second), CauseClosed)
		h.up(t0.Add(time.Duration(2*i+1) * time.Second))
	}
	s := h.snapshot(t0.Add(time.Duration(2*maxOutages+20) * time.Second))
	if s.Drops != maxOutages || !s.Since.Equal(t0.Add(9*time.Second)) {
		t.Fatalf("drops = %d since %s", s.Drops, s.Since)
	}
}

func TestDropCause(t *testing.T) {
	dial := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.EHOSTUNREACH}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{io.ErrUnexpectedEOF, CauseClosed},
		{&net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}, CauseClosed},
		{dial, CauseUnreachable},
		{&net.OpError{Op: "dial", Net: "tcp", Err: context.DeadlineExceeded}, CauseTimeout},
		{fmt.Errorf("aac setup: %w", liberrors.ErrClientRequestTimedOut{}), CauseTimeout},
		{liberrors.ErrClientTCPTimeout{}, CauseTimeout},
		{liberrors.ErrClientTerminated{}, CauseStalled},
		{liberrors.ErrClientBadStatusCode{Code: base.StatusUnauthorized}, CauseAuth},
		{liberrors.ErrClientBadStatusCode{Code: base.StatusNotFound}, CauseNotFound},
		{fmt.Errorf("%w; stream offers: X", recorder.ErrNoSupportedVideo), CauseCodec},
		{errors.New("buffer length exceeds 64"), CauseProtocol},
	} {
		if got := dropCause(tc.err); got != tc.want {
			t.Errorf("dropCause(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

// fakeCamera is an RTSP server that sends H264 keyframes until stopped.
type fakeCamera struct{ stream *gortsplib.ServerStream }

func (c *fakeCamera) OnDescribe(*gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, c.stream, nil
}

func (c *fakeCamera) OnSetup(*gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, c.stream, nil
}

func (c *fakeCamera) OnPlay(*gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func startFakeCamera(t *testing.T, addr string) (stop func()) {
	t.Helper()
	sps := []byte{0x67, 0x42, 0xc0, 0x0a, 0xf8, 0x41, 0xa2}
	media := &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{&format.H264{
		PayloadTyp: 96, PacketizationMode: 1, SPS: sps, PPS: []byte{0x68, 0xce, 0x38, 0x80},
	}}}
	cam := &fakeCamera{}
	server := &gortsplib.Server{Handler: cam, RTSPAddress: addr}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	cam.stream = &gortsplib.ServerStream{Server: server, Desc: &description.Session{Medias: []*description.Media{media}}}
	if err := cam.stream.Initialize(); err != nil {
		t.Fatal(err)
	}
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := uint32(0); ; i++ {
			select {
			case <-quit:
				return
			case <-time.After(20 * time.Millisecond):
			}
			_ = cam.stream.WritePacketRTP(media, &rtp.Packet{
				Header: rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: uint16(i),
					Timestamp: i * 1800, SSRC: 7, Marker: true},
				Payload: []byte{0x65, 0x88, 0x84, 0x00, 0x10},
			})
		}
	}()
	return func() {
		close(quit)
		<-done
		cam.stream.Close()
		server.Close()
	}
}

// A camera that goes away and comes back shows up as one finished outage, and
// pausing it for privacy as none.
func TestCameraHealthAcrossReconnect(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	stop := startFakeCamera(t, addr)

	e, err := New(Options{Transport: "tcp", MSEEnabled: true, DTSFromPTS: true})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if _, ok := e.AddCamera(camera.Camera{ID: "cam", Enabled: true, MSE: true, Source: "rtsp://" + addr + "/s"}); !ok {
		t.Fatal("camera not started")
	}
	wait := func(what string, cond func(CameraStatus) bool) CameraStatus {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for {
			s := e.Status()[0]
			if cond(s) {
				return s
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s: %+v", what, s)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	s := wait("video", func(s CameraStatus) bool { return s.Stream != nil })
	if s.Stream.Codec != "H264" || s.Stream.Width == 0 || s.Stream.Height == 0 {
		t.Errorf("stream = %+v", *s.Stream)
	}
	if s.Health.Drops != 0 {
		t.Errorf("drops on first connection = %d", s.Health.Drops)
	}

	stop()
	wait("the outage", func(s CameraStatus) bool { return s.Health.Down && s.Health.Drops == 1 })
	stop = startFakeCamera(t, addr)
	defer func() { stop() }()
	s = wait("recovery", func(s CameraStatus) bool { return !s.Health.Down })
	if s.Health.Drops != 1 || s.Health.Downtime <= 0 {
		t.Errorf("after recovery: %+v", s.Health)
	}

	e.SetPrivacy("cam", true)
	time.Sleep(300 * time.Millisecond)
	if h := e.Status()[0].Health; h.Down || h.Drops != 1 {
		t.Errorf("privacy counted as an outage: %+v", h)
	}
}
