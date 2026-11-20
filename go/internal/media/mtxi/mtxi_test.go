package mtxi

import (
	"bytes"
	"testing"

	amp4 "github.com/abema/go-mp4"
)

// TestBoxLayout pins the on-disk layout of the MediaMTX-compatible box: the
// field order and sizes are the compatibility contract, so a change here would
// silently make new segments unreadable to MediaMTX tooling (and vice versa).
func TestBoxLayout(t *testing.T) {
	streamID := [16]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	in := &Box{
		FullBox:       amp4.FullBox{Version: 0, Flags: [3]byte{0x11, 0x22, 0x33}},
		StreamID:      streamID,
		SegmentNumber: 0x0102030405060708,
		DTS:           -2,
		NTP:           0x1122334455667788,
	}

	var buf bytes.Buffer
	n, err := amp4.Marshal(&buf, in, amp4.Context{})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if n != 44 || buf.Len() != 44 {
		t.Fatalf("marshaled %d/%d bytes, want 44", n, buf.Len())
	}

	want := []byte{
		0x00, 0x11, 0x22, 0x33, // version, flags
		0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, // stream id
		0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, // segment number
		0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xfe, // DTS -2
		0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, // NTP
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("layout = %x, want %x", buf.Bytes(), want)
	}

	var out Box
	if _, err := amp4.Unmarshal(bytes.NewReader(buf.Bytes()), uint64(buf.Len()), &out, amp4.Context{}); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if out != *in {
		t.Fatalf("round trip = %+v, want %+v", out, *in)
	}
}

func TestGetTypeAndFind(t *testing.T) {
	box := &Box{SegmentNumber: 7}
	if got := box.GetType().String(); got != "mtxi" {
		t.Fatalf("GetType = %q, want mtxi", got)
	}

	if got := Find([]amp4.IBox{nil}); got != nil {
		t.Fatalf("Find(nil) = %+v, want nil", got)
	}
	if got := Find([]amp4.IBox{nil, box}); got != box {
		t.Fatalf("Find did not return the mtxi box: %+v", got)
	}
}
