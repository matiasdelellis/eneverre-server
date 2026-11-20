package recorder

import (
	"testing"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
)

// TestH264RandomAccess pins the recovery-point fix: cameras that never emit
// IDR but signal a recovery point in a prefix SEI must still be treated as a
// random access point, or the recorder waits for a keyframe that never comes.
func TestH264RandomAccess(t *testing.T) {
	idr := [][]byte{{0x65, 0x88, 0x84}}    // NALU type 5
	nonIDR := [][]byte{{0x01, 0x88, 0x84}} // NALU type 1
	// SEI NALU (type 6), payload type 6 (recovery point), one-byte payload
	// 0x84 = recovery_frame_cnt=0, exact_match=0, broken_link=0,
	// changing_slice_group_idc=0, rbsp alignment, then the trailing 0x80.
	recoveryPoint := []byte{0x06, 0x06, 0x01, 0x84, 0x80}

	if !h264.IsRandomAccess(idr) {
		t.Fatal("sanity: IDR is not random access")
	}
	if h264.IsRandomAccess(nonIDR) {
		t.Fatal("sanity: a plain non-IDR slice is random access")
	}
	if !h264.IsRandomAccess([][]byte{recoveryPoint, nonIDR[0]}) {
		t.Fatal("sanity: recovery-point SEI + I-slice is not random access")
	}

	if !h264RandomAccess(idr) {
		t.Error("IDR was rejected")
	}
	if !h264RandomAccess([][]byte{recoveryPoint, nonIDR[0]}) {
		t.Error("recovery-point SEI + I-slice was rejected")
	}
	if h264RandomAccess(nonIDR) {
		t.Error("plain non-IDR slice was accepted")
	}
	if h264RandomAccess([][]byte{{}}) {
		t.Error("empty NALU was accepted (IsRandomAccess would index past it)")
	}
}
