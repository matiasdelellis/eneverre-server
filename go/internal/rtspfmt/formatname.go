// Package rtspfmt names gortsplib formats without the deprecated
// format.Format.Codec method (scheduled for removal in the next gortsplib
// release). The strings match Codec()'s output exactly, so logs, probe
// results and error messages do not change.
package rtspfmt

import (
	"fmt"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
)

// Name returns the human-readable codec name for an RTSP format.
func Name(f format.Format) string {
	switch f.(type) {
	case *format.AC3:
		return "AC-3"
	case *format.AV1:
		return "AV1"
	case *format.G711:
		return "G711"
	case *format.G722:
		return "G722"
	case *format.G726:
		return "G726"
	case *format.Generic:
		return "Generic"
	case *format.H264:
		return "H264"
	case *format.H265:
		return "H265"
	case *format.KLV:
		return "KLV"
	case *format.LPCM:
		return "LPCM"
	case *format.MJPEG:
		return "M-JPEG"
	case *format.MPEG1Audio:
		return "MPEG-1/2 Audio"
	case *format.MPEG1Video:
		return "MPEG-1/2 Video"
	case *format.MPEG4Audio:
		return "MPEG-4 Audio"
	case *format.MPEG4AudioLATM:
		return "MPEG-4 Audio LATM"
	case *format.MPEG4Video:
		return "MPEG-4 Video"
	case *format.MPEGTS:
		return "MPEG-TS"
	case *format.Opus:
		return "Opus"
	case *format.Speex:
		return "Speex"
	case *format.Vorbis:
		return "Vorbis"
	case *format.VP8:
		return "VP8"
	case *format.VP9:
		return "VP9"
	}
	if f == nil {
		return "unknown"
	}
	return fmt.Sprintf("%T", f)
}
