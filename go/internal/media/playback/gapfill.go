package playback

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
)

// maxBlackFrameCacheEntries bounds the in-memory payload map. Per-gap dynamic
// captions can create one entry per gap, so evict an arbitrary live entry when
// full rather than letting a long-running server grow without limit; the
// on-disk cache still serves evicted entries on the next request.
const maxBlackFrameCacheEntries = 128

// gapFillCacheSubdir is the subfolder, under the configured cache dir, where the
// generated black-frame assets are persisted (one Annex-B .h264 per resolution).
const gapFillCacheSubdir = "gapfill"

// Defaults for the gap-message time placeholders. UTC matches the RFC3339
// timestamps exposed by the recording API and index.
const defaultGapTimeFormat = "2006-01-02 15:04:05"

// gapTimeLocation resolves the configured gap_timezone. Anything other than
// "local" (case-insensitive) uses UTC, the safe default for an API whose
// timestamps are UTC.
func gapTimeLocation(name string) *time.Location {
	if strings.EqualFold(strings.TrimSpace(name), "local") {
		return time.Local
	}
	return time.UTC
}

// expandGapMessage substitutes the wall-clock gap boundaries into a
// gap_message template once per gap:
//
//	{start} -> gap start formatted with gap_time_format
//	{end}   -> gap end formatted with gap_time_format
//	{date}  -> calendar date of the gap start (2006-01-02)
//
// Messages without placeholders pass through unchanged, preserving the static
// cached-frame behavior. Unknown braces are left untouched.
func expandGapMessage(message string, gapStart, gapEnd time.Time, layout, timezone string) string {
	if !strings.Contains(message, "{") {
		return message
	}
	loc := gapTimeLocation(timezone)
	if strings.TrimSpace(layout) == "" {
		layout = defaultGapTimeFormat
	}
	startLocal := gapStart.In(loc)
	endLocal := gapEnd.In(loc)
	return strings.NewReplacer(
		"{start}", startLocal.Format(layout),
		"{end}", endLocal.Format(layout),
		"{date}", startLocal.Format("2006-01-02"),
	).Replace(message)
}

// Gap filling: when a download (/get) spans a coverage gap, instead of stopping
// at the gap (which makes the clip look trimmed), we splice in a black
// "SIN GRABACIÓN" H264 frame that occupies the real gap time. The download is
// emitted as avc3 (in-band parameter sets) so the decoder accepts the black
// frame's SPS/PPS alongside the recording's — recordings already carry SPS/PPS
// in every keyframe (the recorder injects them), so both sides are in-band.

// blackFrameCache caches the finished black IDR sample payload per cache key
// (resolution + message hash); blackFrameInflight tracks a generation already in
// progress so concurrent callers for the same key wait on it instead of each
// running ffmpeg. The mutex is only ever held for map bookkeeping — never across
// the ffmpeg run — so a cold 4K generation doesn't block /get for other keys.
var (
	blackFrameMu       sync.Mutex
	blackFrameCache    = map[string][]byte{}
	blackFrameInflight = map[string]*blackFrameCall{}

	// blackFrameSem serializes ffmpeg generation globally: one frame encoder at
	// a time. libx264 can peak at tens to hundreds of MB RSS depending on
	// resolution/clip length, so concurrent /get gap-fills on a small host could
	// otherwise stack ffmpeg processes and exhaust RAM.
	blackFrameSem = make(chan struct{}, 1)

	// ffmpegBlackFrameFunc is a test seam; production uses ffmpegBlackFrame.
	ffmpegBlackFrameFunc = ffmpegBlackFrame
)

// blackFrameCall is an in-progress generation others can wait on.
type blackFrameCall struct {
	done    chan struct{}
	payload []byte
	err     error
}

// blackFramePayload returns an H264 IDR access unit (SPS+PPS+SEI+IDR) as an
// avcc (length-prefixed) sample payload: a black frame captioned with `message`
// at the given resolution. Lookup order: in-memory cache → on-disk cache
// (<cacheDir>/gapfill/<WxH>-<msghash>.h264, Annex-B) → generate with ffmpeg and
// persist. The message is part of the cache key, so changing it regenerates. A
// tiny asset (a few KB). cacheDir "" skips the disk cache (memory only).
// ffmpegTimeout bounds the one-off gap-fill frame generation.
const ffmpegTimeout = 30 * time.Second

func blackFramePayload(ctx context.Context, cacheDir, message string, width, height int) ([]byte, error) {
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("invalid resolution %dx%d", width, height)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := fmt.Sprintf("%dx%d-%08x", width, height, crc32.ChecksumIEEE([]byte(message)))

	blackFrameMu.Lock()
	if p, ok := blackFrameCache[key]; ok {
		blackFrameMu.Unlock()
		return p, nil
	}
	if call, ok := blackFrameInflight[key]; ok {
		// Another request is already generating this key: wait for it (without
		// holding the lock) instead of running ffmpeg a second time.
		blackFrameMu.Unlock()
		select {
		case <-call.done:
			return call.payload, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &blackFrameCall{done: make(chan struct{})}
	blackFrameInflight[key] = call
	blackFrameMu.Unlock()

	select {
	case blackFrameSem <- struct{}{}:
	case <-ctx.Done():
		blackFrameMu.Lock()
		delete(blackFrameInflight, key)
		blackFrameMu.Unlock()
		call.err = ctx.Err()
		close(call.done)
		return nil, call.err
	}

	// Generate outside the cache lock and under the global ffmpeg slot so
	// different gap requests cannot stack libx264 processes.
	payload, err := buildBlackFrame(cacheDir, key, message, width, height)
	<-blackFrameSem

	blackFrameMu.Lock()
	if err == nil {
		if _, exists := blackFrameCache[key]; !exists && len(blackFrameCache) >= maxBlackFrameCacheEntries {
			for oldKey := range blackFrameCache {
				delete(blackFrameCache, oldKey)
				break
			}
		}
		blackFrameCache[key] = payload
	}
	delete(blackFrameInflight, key) // on error, drop it so a later request retries
	blackFrameMu.Unlock()

	call.payload, call.err = payload, err
	close(call.done)
	return payload, err
}

// buildBlackFrame resolves the black-frame AVCC payload for one cache key: it
// reads the on-disk cache, else generates it with ffmpeg and persists it. It
// holds no locks (ffmpeg may take seconds on large resolutions).
func buildBlackFrame(cacheDir, key, message string, width, height int) ([]byte, error) {
	var diskPath string
	if cacheDir != "" {
		diskPath = filepath.Join(cacheDir, gapFillCacheSubdir, key+".h264")
	}

	var annexb []byte
	if diskPath != "" {
		if b, err := os.ReadFile(diskPath); err == nil && len(b) > 0 {
			annexb = b
		}
	}
	if annexb == nil {
		b, err := ffmpegBlackFrameFunc(message, width, height)
		if err != nil {
			return nil, err
		}
		annexb = b
		if diskPath != "" {
			if err := os.MkdirAll(filepath.Dir(diskPath), 0o700); err == nil {
				if err := os.WriteFile(diskPath, annexb, 0o600); err != nil {
					slog.Warn("gapfill: could not cache black frame", "path", diskPath, "err", err)
				}
			}
		}
	}

	payload := annexBToAVCC(annexb)
	if len(payload) == 0 {
		return nil, fmt.Errorf("black frame produced no NAL units")
	}
	return payload, nil
}

// ffmpegBlackFrame generates a single black IDR frame (Annex-B) at the given
// resolution via ffmpeg, captioned with `message` (centered). High profile
// keeps it broadly decodable. The caption is passed via a temp file
// (drawtext textfile=) so any characters — accents, quotes, colons, newlines
// from expanded gap time placeholders — work without filtergraph escaping. An
// empty message yields a plain black frame.
func ffmpegBlackFrame(message string, width, height int) ([]byte, error) {
	fontSize := height / 12
	if fontSize < 12 {
		fontSize = 12
	}
	args := []string{
		"-v", "error",
		"-f", "lavfi", "-i", fmt.Sprintf("color=black:s=%dx%d:r=1:d=1", width, height),
	}
	if message != "" {
		tf, err := os.CreateTemp("", "gapmsg-*.txt")
		if err != nil {
			return nil, fmt.Errorf("gapfill temp file: %w", err)
		}
		defer os.Remove(tf.Name())
		if _, err := tf.WriteString(message); err != nil {
			tf.Close()
			return nil, err
		}
		tf.Close()
		args = append(args, "-vf",
			fmt.Sprintf("drawtext=textfile=%s:fontcolor=white:fontsize=%d:x=(w-text_w)/2:y=(h-text_h)/2", tf.Name(), fontSize))
	}
	args = append(args,
		"-c:v", "libx264", "-profile:v", "high", "-pix_fmt", "yuv420p", "-frames:v", "1",
		"-bsf:v", "h264_mp4toannexb", "-f", "h264", "-")

	// Bounded: one 1-frame encode takes well under a second, and every
	// playback request needing this filler waits on it (see inflight), so a
	// wedged ffmpeg must not hang them all forever.
	ctx, cancel := context.WithTimeout(context.Background(), ffmpegTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("generate black frame: ffmpeg timed out after %s", ffmpegTimeout)
		}
		return nil, fmt.Errorf("generate black frame: %w", err)
	}
	return out.Bytes(), nil
}

// annexBToAVCC converts an Annex-B NAL stream to length-prefixed (4-byte) AVCC,
// dropping access-unit delimiters (type 9), which carry no picture data.
func annexBToAVCC(b []byte) []byte {
	var out []byte
	for _, nal := range splitAnnexB(b) {
		if len(nal) == 0 {
			continue
		}
		if nal[0]&0x1f == 9 { // AUD
			continue
		}
		var lp [4]byte
		binary.BigEndian.PutUint32(lp[:], uint32(len(nal)))
		out = append(out, lp[:]...)
		out = append(out, nal...)
	}
	return out
}

// splitAnnexB splits an Annex-B byte stream on 3- and 4-byte start codes.
func splitAnnexB(b []byte) [][]byte {
	var nals [][]byte
	i := 0
	// find first start code
	start := -1
	for i+3 <= len(b) {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			start = i + 3
			i += 3
			break
		}
		i++
	}
	if start < 0 {
		return nil
	}
	for i+3 <= len(b) {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			end := i
			if end > start && b[end-1] == 0 { // 4-byte start code: trim trailing zero
				end--
			}
			nals = append(nals, b[start:end])
			start = i + 3
			i += 3
			continue
		}
		i++
	}
	nals = append(nals, b[start:])
	return nals
}

// spsDimensions parses an SPS and returns its coded width/height.
func spsDimensions(spsBytes []byte) (int, int, bool) {
	var sps h264.SPS
	if err := sps.Unmarshal(spsBytes); err != nil {
		return 0, 0, false
	}
	return sps.Width(), sps.Height(), true
}
