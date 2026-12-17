package playback

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	mcodecs "github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"

	"eneverre/internal/media/index"
)

func hlsTestHandler(t *testing.T) *Handler {
	t.Helper()
	idx, err := index.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatalf("index.Open: %v", err)
	}
	t.Cleanup(func() { idx.Close() })
	return &Handler{Index: idx}
}

func hlsInsert(t *testing.T, h *Handler, start time.Time) {
	t.Helper()
	err := h.Index.Insert(index.Segment{
		Fpath:    start.Format("20060102T150405.000000") + ".mp4",
		Path:     "cam",
		Start:    start,
		Duration: 60,
	})
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
}

func hlsPlaylistReq(from, to string) *http.Request {
	target := "/hls/playlist.m3u8?path=cam"
	if from != "" {
		target += "&from=" + url.QueryEscape(from)
	}
	if to != "" {
		target += "&to=" + url.QueryEscape(to)
	}
	return httptest.NewRequest(http.MethodGet, target, nil)
}

// The HLS init must keep the transcoded AAC-LC audio track alongside video so
// recordings from G.711/G.722 cameras play with sound in the browser.
func TestHandleHLSInitKeepsAACAudioTrack(t *testing.T) {
	h := hlsTestHandler(t)
	dir := t.TempDir()
	seg := filepath.Join(dir, "seg.mp4")
	writeInitTracks(t, seg, []*fmp4.InitTrack{
		{
			ID:        1,
			TimeScale: 90000,
			Codec: &mcodecs.H264{
				SPS: []byte{
					0x67, 0x42, 0xc0, 0x28, 0xd9, 0x00, 0x78, 0x02,
					0x27, 0xe5, 0x84, 0x00, 0x00, 0x03, 0x00, 0x04,
					0x00, 0x00, 0x03, 0x00, 0xf0, 0x3c, 0x60, 0xc9, 0x20,
				},
				PPS: []byte{0x08, 0x06, 0x07, 0x08},
			},
		},
		{
			ID:        2,
			TimeScale: 16000,
			Codec: &mcodecs.MPEG4Audio{Config: mpeg4audio.AudioSpecificConfig{
				Type:          mpeg4audio.ObjectTypeAACLC,
				SampleRate:    16000,
				ChannelConfig: 1,
				ChannelCount:  1,
			}},
		},
	})
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	if err := h.Index.Insert(index.Segment{
		Fpath: seg, Path: "cam", Start: base, Duration: 60,
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet,
		"/hls/init.mp4?path=cam&start="+base.Format(time.RFC3339Nano), nil)
	rec := httptest.NewRecorder()
	h.HandleHLSInit(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("init status = %d, body: %s", rec.Code, rec.Body.String())
	}
	init, _, err := readHeader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("readHeader(init): %v", err)
	}
	if len(init.Tracks) != 2 {
		t.Fatalf("HLS init has %d tracks, want video + AAC audio", len(init.Tracks))
	}
	var sawVideo, sawAudio bool
	for _, tr := range init.Tracks {
		switch tr.Codec.(type) {
		case *mcodecs.H264:
			sawVideo = true
		case *mcodecs.MPEG4Audio:
			sawAudio = true
		}
	}
	if !sawVideo || !sawAudio {
		t.Fatalf("HLS init codecs = video:%v audio:%v, want both", sawVideo, sawAudio)
	}
}

// TestHandleHLSPlaylistBounds pins the direct handler's defense in depth: even
// when called without the server's boundRange gate, an unbounded playlist is
// refused instead of building one line per segment ever recorded.
func TestHandleHLSPlaylistBounds(t *testing.T) {
	h := hlsTestHandler(t)
	base := time.Date(2026, 5, 4, 10, 0, 0, 0, time.UTC)
	hlsInsert(t, h, base)

	cases := []struct {
		name string
		from string
		to   string
		want int
	}{
		{"missing from/to", "", "", http.StatusBadRequest},
		{"missing to", "2026-05-04T09:00:00Z", "", http.StatusBadRequest},
		{"malformed from", "notatime", "2026-05-04T10:00:00Z", http.StatusBadRequest},
		{"to before from", "2026-05-04T11:00:00Z", "2026-05-04T10:00:00Z", http.StatusBadRequest},
		{"span over cap", "2026-05-01T00:00:00Z", "2026-05-10T00:00:00Z", http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.HandleHLSPlaylist(w, hlsPlaylistReq(c.from, c.to))
			if w.Code != c.want {
				t.Fatalf("playlist = %d, want %d (body: %s)", w.Code, c.want, w.Body.String())
			}
		})
	}

	t.Run("valid window builds the playlist", func(t *testing.T) {
		w := httptest.NewRecorder()
		h.HandleHLSPlaylist(w, hlsPlaylistReq("2026-05-04T09:59:00Z", "2026-05-04T10:02:00Z"))
		if w.Code != http.StatusOK {
			t.Fatalf("playlist = %d, want 200 (body: %s)", w.Code, w.Body.String())
		}
		body := w.Body.String()
		if !strings.Contains(body, "#EXTINF") || !strings.Contains(body, "segment.m4s?path=cam") {
			t.Errorf("playlist missing segment lines:\n%s", body)
		}
	})

	t.Run("signed grants are forwarded to the parts", func(t *testing.T) {
		req := hlsPlaylistReq("2026-05-04T09:59:00Z", "2026-05-04T10:02:00Z")
		q := req.URL.Query()
		q.Set("exp", "1893456000")
		q.Set("sig", "deadbeef")
		req.URL.RawQuery = q.Encode()
		w := httptest.NewRecorder()
		h.HandleHLSPlaylist(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("playlist = %d, want 200 (body: %s)", w.Code, w.Body.String())
		}
		for _, marker := range []string{"init.mp4?", "segment.m4s?"} {
			found := false
			for _, line := range strings.Split(w.Body.String(), "\n") {
				if strings.Contains(line, marker) {
					found = true
					if !strings.Contains(line, "exp=1893456000") || !strings.Contains(line, "sig=deadbeef") {
						t.Errorf("%s line does not carry the signed grant: %s", marker, line)
					}
				}
			}
			if !found {
				t.Errorf("no %s line in playlist", marker)
			}
		}
	})
}
