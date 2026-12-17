// Package backchannel sends real-time audio to an RTSP camera's ONVIF Profile T
// two-way-audio backchannel. A Session is opened per camera by the caller.
//
// The pipeline is: caller feeds native-rate mono S16LE PCM via FeedPCM →
// stateful resample to the negotiated codec's rate → encode G.711 (8 kHz),
// native G.722 (16 kHz) or native AAC-LC (camera rate) → RTP frames paced at
// 20 ms (G.711/G.722) or 1024-sample AAC frames, padding with silence to keep
// the camera channel warm. Cameras that advertise AAC or Opus can instead take
// raw client-encoded access units via FeedAU or raw 20 ms Opus packets via
// FeedOpus, forwarded unclocked as they arrive.
//
// RTSP and RTP are gortsplib's: the client handles DESCRIBE/SETUP/PLAY with the
// ONVIF Require header, digest auth, interleaved framing, keepalives and the
// periodic RTCP sender reports, and its per-format encoders do the
// packetization. What stays here is the part cameras disagree on — which track
// and codec to talk on (sdp.go), the resampler and the native encoders.
//
// Trace logging goes through slog at debug level, so run with
// ENEVERRE_LOG_LEVEL=debug to see the RTSP exchange.
//
// The implementation is split across g711.go, aac.go, resample.go, sdp.go and
// session.go.
package backchannel
