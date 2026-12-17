package recorder

import (
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/pion/rtcp"
)

func TestRequestKeyframeSendsPLIAndFIR(t *testing.T) {
	cam := newTestStreamCamera(t, testH264Format(), nil)
	u, err := base.ParseURL(cam.url())
	if err != nil {
		t.Fatal(err)
	}
	protocol := gortsplib.ProtocolTCP
	c := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host, Protocol: &protocol}
	if err := c.Start(); err != nil {
		t.Fatalf("client Start: %v", err)
	}
	defer c.Close()
	desc, _, err := c.Describe(u)
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	media := desc.Medias[0]
	if _, err := c.Setup(desc.BaseURL, media, 0, 0); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if _, err := c.Play(nil); err != nil {
		t.Fatalf("Play: %v", err)
	}

	rec := &Recorder{Logf: func(string, ...any) {}}
	rec.kfClient = c
	rec.kfMedia = media

	// No video SSRC seen yet -> no RTCP.
	rec.RequestKeyframe()
	time.Sleep(50 * time.Millisecond)
	if got := len(cam.receivedRTCP()); got != 0 {
		t.Fatalf("sent %d RTCP packets before seeing a video SSRC", got)
	}

	const ssrc = uint32(0x12345678)
	rec.videoSSRC.Store(ssrc)
	rec.RequestKeyframe()

	waitRTCP := func(n int) []rtcp.Packet {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if got := cam.receivedRTCP(); len(got) >= n {
				return got
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %d RTCP packets; got %d", n, len(cam.receivedRTCP()))
		return nil
	}
	pkts := waitRTCP(2)
	var sawPLI, sawFIR bool
	for _, pkt := range pkts[:2] {
		switch p := pkt.(type) {
		case *rtcp.PictureLossIndication:
			sawPLI = true
			if p.MediaSSRC != ssrc {
				t.Errorf("PLI MediaSSRC = %#x, want %#x", p.MediaSSRC, ssrc)
			}
		case *rtcp.FullIntraRequest:
			sawFIR = true
			if len(p.FIR) != 1 || p.FIR[0].SSRC != ssrc || p.FIR[0].SequenceNumber != 1 {
				t.Errorf("FIR = %+v, want one entry for %#x with seq 1", p.FIR, ssrc)
			}
		}
	}
	if !sawPLI || !sawFIR {
		t.Fatalf("RTCP packets = %#v, want PLI and FIR", pkts[:2])
	}

	// Immediate second request is debounced.
	rec.RequestKeyframe()
	time.Sleep(100 * time.Millisecond)
	if got := len(cam.receivedRTCP()); got != 2 {
		t.Fatalf("burst sent %d RTCP packets, want 2 (debounced)", got)
	}

	// After the interval, FIR sequence advances.
	rec.kfMu.Lock()
	rec.kfLast = time.Now().Add(-2 * keyframeRequestInterval)
	rec.kfMu.Unlock()
	rec.RequestKeyframe()
	pkts = waitRTCP(4)
	firSeqSeen := false
	for _, pkt := range pkts[2:4] {
		if p, ok := pkt.(*rtcp.FullIntraRequest); ok && len(p.FIR) == 1 && p.FIR[0].SequenceNumber == 2 {
			firSeqSeen = true
		}
	}
	if !firSeqSeen {
		t.Fatalf("second request FIR absent or sequence did not advance: %#v", pkts[2:4])
	}
}
