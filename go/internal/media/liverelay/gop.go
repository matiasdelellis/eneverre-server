package liverelay

import (
	"encoding/binary"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
)

const (
	// DefaultGOPCacheMaxBytes bounds the cached raw-RTP GOP per camera. A 2 s
	// 1440p GOP is a few hundred KiB; 8 MiB leaves room for 4K/high-bitrate
	// cameras without letting a camera with a huge GOP pin unbounded RAM.
	DefaultGOPCacheMaxBytes = 8 << 20

	// maxGOPCachePackets is also bounded so a replayed GOP fits comfortably in
	// the per-session gortsplib write queue (4096 packets).
	maxGOPCachePackets = 2048
)

type videoCodec uint8

const (
	videoCodecNone videoCodec = iota
	videoCodecH264
	videoCodecH265
)

type cachedRTP struct {
	media *description.Media
	pkt   rtp.Packet
}

// gopCache keeps the raw RTP packets (video + audio, in arrival order) since
// the latest video keyframe. It is reset at every keyframe start; if a GOP
// exceeds either bound the cache becomes invalid until the next keyframe, so
// a reader never gets a truncated GOP.
type gopCache struct {
	codec       videoCodec
	videoMedia  *description.Media
	maxBytes    int
	entries     []cachedRTP
	bytes       int
	valid       bool
	haveVideoTS bool
	lastVideoTS uint32
	frameHasKey bool
}

func newGOPCache(desc *description.Session, maxBytes int) *gopCache {
	c := &gopCache{maxBytes: maxBytes}
	if c.maxBytes <= 0 {
		c.maxBytes = DefaultGOPCacheMaxBytes
	}
	for _, media := range desc.Medias {
		if media.Type != description.MediaTypeVideo {
			continue
		}
		for _, forma := range media.Formats {
			switch forma.(type) {
			case *format.H264:
				c.codec = videoCodecH264
				c.videoMedia = media
				return c
			case *format.H265:
				c.codec = videoCodecH265
				c.videoMedia = media
				return c
			}
		}
	}
	return nil
}

func cloneRTPPacket(p *rtp.Packet) rtp.Packet {
	c := *p
	c.Payload = append([]byte(nil), p.Payload...)
	return c
}

// h264KeyframeStart reports whether an RTP payload starts a keyframe (IDR NAL
// unit). It handles single NAL units, STAP-A aggregation and the first FU-A /
// FU-B fragment; continuation fragments return false.
func h264KeyframeStart(payload []byte) bool {
	if len(payload) == 0 {
		return false
	}
	switch payload[0] & 0x1F {
	case 5: // IDR slice
		return true
	case 24: // STAP-A
		i := 1
		for i+2 <= len(payload) {
			n := int(binary.BigEndian.Uint16(payload[i : i+2]))
			i += 2
			if n <= 0 || i+n > len(payload) {
				return false
			}
			if payload[i]&0x1F == 5 {
				return true
			}
			i += n
		}
	case 28, 29: // FU-A / FU-B
		if len(payload) < 2 || payload[1]&0x80 == 0 {
			return false
		}
		return payload[1]&0x1F == 5
	}
	return false
}

// h265KeyframeStart reports whether an RTP payload starts a random-access
// H265 access unit (IDR_W_RADL, IDR_N_LP or CRA_NUT).
func h265KeyframeStart(payload []byte) bool {
	if len(payload) == 0 {
		return false
	}
	keyType := func(t byte) bool {
		return t == 19 || t == 20 || t == 21
	}
	typ := (payload[0] >> 1) & 0x3F
	if keyType(typ) {
		return true
	}
	if len(payload) < 3 {
		return false
	}
	switch typ {
	case 49: // FU: payload header (2) + FU header (1)
		if payload[2]&0x80 == 0 { // S bit
			return false
		}
		return keyType(payload[2] & 0x3F)
	case 48: // AP: length-prefixed NAL units after the 2-byte payload header
		i := 2
		for i+2 <= len(payload) {
			n := int(binary.BigEndian.Uint16(payload[i : i+2]))
			i += 2
			if n <= 0 || i+n > len(payload) {
				return false
			}
			if keyType((payload[i] >> 1) & 0x3F) {
				return true
			}
			i += n
		}
	}
	return false
}

// observe adds one forwarded RTP packet to the cache. The caller must hold the
// relay mutex.
func (c *gopCache) observe(media *description.Media, pkt *rtp.Packet, logf func(string, ...any)) {
	if media == c.videoMedia {
		if !c.haveVideoTS || pkt.Timestamp != c.lastVideoTS {
			c.haveVideoTS = true
			c.lastVideoTS = pkt.Timestamp
			c.frameHasKey = false
		}
		var start bool
		switch c.codec {
		case videoCodecH264:
			start = h264KeyframeStart(pkt.Payload)
		case videoCodecH265:
			start = h265KeyframeStart(pkt.Payload)
		}
		if !c.frameHasKey && start {
			c.frameHasKey = true
			c.entries = c.entries[:0]
			c.bytes = 0
			c.valid = true
		}
	}

	if !c.valid {
		return
	}
	if len(c.entries) >= maxGOPCachePackets ||
		c.bytes+len(pkt.Payload)+64 > c.maxBytes {
		c.entries = nil
		c.bytes = 0
		c.valid = false
		if logf != nil {
			logf("GOP cache exceeded (%d packets / %d bytes): disabled until next keyframe",
				maxGOPCachePackets, c.maxBytes)
		}
		return
	}
	c.entries = append(c.entries, cachedRTP{
		media: media,
		pkt:   cloneRTPPacket(pkt),
	})
	c.bytes += len(pkt.Payload) + 64
}
