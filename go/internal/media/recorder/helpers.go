package recorder

import "time"

func multiplyAndDivide(v, m, d int64) int64 {
	secs := v / d
	dec := v % d
	return secs*m + dec*m/d
}

func timestampToDuration(t int64, clockRate int) time.Duration {
	return time.Duration(multiplyAndDivide(t, int64(time.Second), int64(clockRate)))
}

// frameTimestamp returns the timestamp of a frame whose RTP timestamp is
// frameRTP, given the timestamp (pts) of the packet that completed it, whose
// RTP timestamp is pktRTP. They differ when the camera doesn't set the RTP
// marker (or it was lost): the frame is then completed by the first packet of
// the next one. The subtraction is modular, so it survives RTP wraparound.
func frameTimestamp(pts int64, frameRTP, pktRTP uint32) int64 {
	return pts + int64(int32(frameRTP-pktRTP))
}
