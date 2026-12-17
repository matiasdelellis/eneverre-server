#!/bin/sh
# bench-gapfill.sh - measure ffmpeg gap-fill generation on the target device.
#
# Runs the same one-frame libx264 command Eneverre uses for gap-fill captions
# at several resolutions, plus optional 1 fps black-caption clips (the shape a
# future {clock} running-clock gap fill would need). Reports wall time, exit
# status, output size and sampled peak RSS. No files are persisted.
#
# Usage:
#   sh scripts/bench-gapfill.sh
#   RESOLUTIONS="640x360 1280x720" CLIP_DURATIONS="10 60" sh scripts/bench-gapfill.sh
#   BENCH_TUNED=1 sh scripts/bench-gapfill.sh
#   CLIP_DURATIONS="" sh scripts/bench-gapfill.sh     # one-frame cases only
#
# Environment:
#   FFMPEG         ffmpeg binary (default: ffmpeg)
#   RESOLUTIONS    one-frame test resolutions (default: 320x180 640x360 1280x720)
#   CLIP_RES       clip test resolution (default: 640x360)
#   CLIP_DURATIONS clip lengths in seconds (default: 10; empty disables)
#   CLIP_FPS       clip framerate (default: 1)
#   BENCH_TUNED    1 also runs -threads:v 1 + no B-frame/lookahead/keyframe-per-frame variants
#   BENCH_DIR      work directory (default: ${TMPDIR:-/tmp}/eneverre-gapfill-bench.$$)
#   POLL_SLEEP     /proc sampling interval in seconds (default: 0.05, falls back to 1)
#
# Notes:
# - Peak RSS is sampled from /proc/<pid>/status (VmHWM/VmRSS); a very short
#   process may under-report its true peak. ffmpeg itself is started directly,
#   not through a wrapper, so the sampled PID is the encoder. Sampling every
#   50 ms adds slight shell overhead; set POLL_SLEEP=0.2 to reduce it if needed.
# - Exit 137 (128+SIGKILL) on a low-RAM device usually means the OOM killer
#   killed ffmpeg; a missing/zero RSS for a fast case means polling missed it.
# - Start small on a constrained device (e.g. RESOLUTIONS="640x360"
#   CLIP_DURATIONS="10"), then test the camera's real resolution. On x86 one
#   1080p frame already took ~135 MB RSS and a 60 s 720p clip ~420 MB, so a
#   large case can OOM-kill the encoder (or worse, another process).
# - To measure actual camera resolution, pass it explicitly, e.g.
#   RESOLUTIONS="1280x720" CLIP_RES="1280x720" CLIP_DURATIONS="10"
#   sh scripts/bench-gapfill.sh

set -u
LC_ALL=C

FFMPEG=${FFMPEG:-ffmpeg}
RESOLUTIONS=${RESOLUTIONS:-"320x180 640x360 1280x720"}
CLIP_RES=${CLIP_RES:-640x360}
CLIP_DURATIONS=${CLIP_DURATIONS:-10}
CLIP_FPS=${CLIP_FPS:-1}
BENCH_TUNED=${BENCH_TUNED:-0}
POLL_SLEEP=${POLL_SLEEP:-0.05}

if ! command -v "$FFMPEG" >/dev/null 2>&1; then
  echo "error: '$FFMPEG' not found in PATH (set FFMPEG=/path/to/ffmpeg)" >&2
  exit 1
fi

if [ -n "${BENCH_DIR:-}" ]; then
  WORK=$BENCH_DIR
  CLEANUP=0
  mkdir -p "$WORK" || { echo "error: cannot create $WORK" >&2; exit 1; }
else
  WORK=${TMPDIR:-/tmp}/eneverre-gapfill-bench.$$
  CLEANUP=1
  mkdir -p "$WORK" || { echo "error: cannot create $WORK" >&2; exit 1; }
fi
cleanup() {
  if [ "$CLEANUP" = "1" ]; then
    rm -rf "$WORK"
  fi
}
trap cleanup EXIT HUP INT TERM

# Timestamp in milliseconds from /proc/uptime (does not depend on date %N).
now_ms() {
  if [ -r /proc/uptime ] && command -v awk >/dev/null 2>&1; then
    awk '{ printf "%.0f", $1 * 1000 }' /proc/uptime
  else
    echo "$(($(date +%s) * 1000))"
  fi
}

# sleep accepts fractions on most BusyBox builds; detect once.
if sleep "$POLL_SLEEP" 2>/dev/null; then
  SLEEP_OK=1
else
  SLEEP_OK=0
fi
poll_sleep() {
  if [ "$SLEEP_OK" = "1" ]; then
    sleep "$POLL_SLEEP"
  else
    sleep 1
  fi
}

mem_info() {
  if [ -r /proc/meminfo ]; then
    grep -E '^(MemTotal|MemFree|MemAvailable):' /proc/meminfo
  fi
}

echo "=== Eneverre gap-fill ffmpeg benchmark ==="
echo "date:    $(date 2>/dev/null || true)"
echo "host:    $(uname -a 2>/dev/null || true)"
if [ -r /proc/cpuinfo ]; then
  cpu=$(grep -m1 -E 'model name|Processor|Hardware|cpu model' /proc/cpuinfo 2>/dev/null || true)
  [ -n "$cpu" ] && echo "cpu:     $cpu"
fi
echo "memory:"
mem_info | sed 's/^/  /'
echo "ffmpeg:  $("$FFMPEG" -version 2>/dev/null | head -n 1 || true)"
echo "workdir: $WORK"
echo "keep:    BENCH_TUNED=$BENCH_TUNED poll=${POLL_SLEEP}s"
echo

printf 'NO RECORDING\n2026-05-04 10:00:00 -> 2026-05-04 10:05:30' > "$WORK/msg.txt"

# run_bench LABEL RES DURATION CMD...
run_bench() {
  label=$1
  res=$2
  dur=$3
  shift 3
  out="$WORK/out-${label}-${res}-${dur}.h264"
  err="$WORK/err-${label}-${res}-${dur}.txt"
  rm -f "$out" "$err"

  start=$(now_ms)
  "$@" > "$out" 2> "$err" &
  pid=$!
  peak=0
  while [ -r "/proc/$pid/status" ]; do
    hwm=""
    rss=""
    state=""
    while read -r key val _; do
      case "$key" in
        VmHWM:) hwm=$val ;;
        VmRSS:) rss=$val ;;
        State:) state=$val ;;
      esac
    done < "/proc/$pid/status"
    val=${hwm:-$rss}
    case "$val" in
      ''|*[!0-9]*) ;;
      *) [ "$val" -gt "$peak" ] 2>/dev/null && peak=$val ;;
    esac
    [ "$state" = "Z" ] && break
    poll_sleep
  done
  wait "$pid"
  rc=$?
  end=$(now_ms)
  elapsed=$((end - start))
  bytes=0
  [ -f "$out" ] && bytes=$(wc -c < "$out" | tr -d ' ')
  printf '%-16s %-9s %6s %4s %8s %10s %10s\n' \
    "$label" "$res" "${dur}s" "$rc" "$elapsed" "$peak" "$bytes"
  if [ "$rc" -ne 0 ]; then
    msg=$(tail -n 2 "$err" 2>/dev/null | tr '\n' ' ')
    [ -n "$msg" ] && echo "    stderr: $msg"
  fi
}

# Run a shell-constructed command line with word splitting (paths must not
# contain spaces; $WORK is a temp path without spaces).
run_cmdline() {
  label=$1
  res=$2
  dur=$3
  tuned=$4
  # shellcheck disable=SC2046
  run_bench "$label" "$res" "$dur" $(frame_or_clip "$res" "$dur" "$tuned")
}

# Build command arguments for either a one-frame case (dur=0) or clip.
frame_or_clip() {
  res=$1
  dur=$2
  tuned=$3
  h=${res#*x}
  fs=$((h / 12))
  [ "$fs" -lt 12 ] && fs=12
  if [ "$dur" = "0" ]; then
    src="color=black:s=$res:r=1:d=1"
    frames="-frames:v 1"
  else
    src="color=black:s=$res:r=$CLIP_FPS:d=$dur"
    frames=""
  fi
  if [ "$tuned" = "1" ]; then
    echo "$FFMPEG" -v error -filter_threads 1 \
      -f lavfi -i "$src" \
      -vf "drawtext=textfile=$WORK/msg.txt:fontcolor=white:fontsize=$fs:x=(w-text_w)/2:y=(h-text_h)/2" \
      -c:v libx264 -threads:v 1 -x264-params "keyint=1:min-keyint=1:scenecut=0:bframes=0:rc-lookahead=0:ref=1" \
      -profile:v high -pix_fmt yuv420p $frames -bsf:v h264_mp4toannexb -f h264 -
  else
    echo "$FFMPEG" -v error \
      -f lavfi -i "$src" \
      -vf "drawtext=textfile=$WORK/msg.txt:fontcolor=white:fontsize=$fs:x=(w-text_w)/2:y=(h-text_h)/2" \
      -c:v libx264 -profile:v high -pix_fmt yuv420p $frames -bsf:v h264_mp4toannexb -f h264 -
  fi
}

printf '%-16s %-9s %6s %4s %8s %10s %10s\n' \
  "CASE" "RES" "DUR" "RC" "WALL_MS" "PEAK_RSS_KB" "OUT_B"

for res in $RESOLUTIONS; do
  run_cmdline "frame" "$res" 0 0
  [ "$BENCH_TUNED" = "1" ] && run_cmdline "frame-tuned" "$res" 0 1
done

for dur in $CLIP_DURATIONS; do
  [ -n "$dur" ] || continue
  run_cmdline "clip-${CLIP_FPS}fps" "$CLIP_RES" "$dur" 0
  [ "$BENCH_TUNED" = "1" ] && run_cmdline "clip-tuned" "$CLIP_RES" "$dur" 1
done

echo
echo "memory after:"
mem_info | sed 's/^/  /'
echo "legend: frame = 1 captured IDR (Phase 1 gap caption); clip = black+text at ${CLIP_FPS} fps over N seconds (Phase 2 {clock}-style proxy)."
