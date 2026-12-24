package recorder

import (
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
)

// bitrateWindow is the span the video bitrate is averaged over: long enough to
// hold a few keyframe intervals, so a single large keyframe doesn't skew it.
const bitrateWindow = 10 * time.Second

// StreamInfo is what the camera actually sends, as opposed to what it is
// configured or listed as.
type StreamInfo struct {
	Codec   string // "H264" | "H265"
	Width   int    // 0 when the SPS could not be parsed
	Height  int
	Bitrate int64 // video bits per second over the last bitrateWindow; 0 = not measured yet
}

// streamMeter accumulates video payload bytes. It belongs to a single session's
// video RTP callback, so it needs no locking.
type streamMeter struct {
	start time.Time
	bytes int64
}

// add counts a packet and returns the average bitrate once per bitrateWindow
// (0 otherwise).
func (m *streamMeter) add(n int, now time.Time) int64 {
	if m.start.IsZero() {
		m.start = now
	}
	m.bytes += int64(n)
	elapsed := now.Sub(m.start)
	if elapsed < bitrateWindow {
		return 0
	}
	bps := int64(float64(m.bytes*8) / elapsed.Seconds())
	m.start, m.bytes = now, 0
	return bps
}

// Stream returns the last known properties of the camera's video, or nil
// before the first frame ever received. They survive a disconnection.
func (r *Recorder) Stream() *StreamInfo { return r.stream.Load() }

// publishStream stores the current video properties. bitrate 0 keeps the last
// measured one. It is called from the video RTP callback, the only goroutine
// that updates the codec parameters while a session runs.
func (r *Recorder) publishStream(bitrate int64) {
	info := &StreamInfo{Bitrate: bitrate}
	if prev := r.stream.Load(); prev != nil && bitrate == 0 {
		info.Bitrate = prev.Bitrate
	}
	switch {
	case r.videoCodec != nil:
		info.Codec = "H264"
		var sps h264.SPS
		if sps.Unmarshal(r.videoCodec.SPS) == nil {
			info.Width, info.Height = sps.Width(), sps.Height()
		}
	case r.videoCodecH265 != nil:
		info.Codec = "H265"
		var sps h265.SPS
		if sps.Unmarshal(r.videoCodecH265.SPS) == nil {
			info.Width, info.Height = sps.Width(), sps.Height()
		}
	}
	r.stream.Store(info)
}
