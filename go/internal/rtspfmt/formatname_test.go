package rtspfmt

import (
	"testing"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
)

func TestName(t *testing.T) {
	cases := []struct {
		f    format.Format
		want string
	}{
		{&format.H264{}, "H264"},
		{&format.H265{}, "H265"},
		{&format.MPEG4Audio{}, "MPEG-4 Audio"},
		{&format.G711{}, "G711"},
		{&format.Opus{}, "Opus"},
		{&format.AC3{}, "AC-3"},
		{&format.AV1{}, "AV1"},
		{&format.G722{}, "G722"},
		{&format.G726{}, "G726"},
		{&format.KLV{}, "KLV"},
		{&format.LPCM{}, "LPCM"},
		{&format.MJPEG{}, "M-JPEG"},
		{&format.MPEG1Audio{}, "MPEG-1/2 Audio"},
		{&format.MPEG1Video{}, "MPEG-1/2 Video"},
		{&format.MPEG4AudioLATM{}, "MPEG-4 Audio LATM"},
		{&format.MPEG4Video{}, "MPEG-4 Video"},
		{&format.MPEGTS{}, "MPEG-TS"},
		{&format.Speex{}, "Speex"},
		{&format.Vorbis{}, "Vorbis"},
		{&format.VP8{}, "VP8"},
		{&format.VP9{}, "VP9"},
		{&format.Generic{}, "Generic"},
		{nil, "unknown"},
	}
	for _, c := range cases {
		if got := Name(c.f); got != c.want {
			t.Errorf("Name(%T) = %q, want %q", c.f, got, c.want)
		}
	}
}
