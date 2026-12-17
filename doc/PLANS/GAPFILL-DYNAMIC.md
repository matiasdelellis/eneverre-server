# Dynamic gap-fill plan (date/time in the "no recording" frame)

Status: **phase 1 implemented; running clock deferred.** The gap-fill in
downloads (`/get`) now supports `{start}`, `{end}` and `{date}` placeholders in
`[media] gap_message`, expanded once per gap with `gap_time_format` (Go layout)
and `gap_timezone` (`utc`/`local`). A static message keeps the single cached
frame; a dynamic message gets one frame/cache entry per gap. The `{clock}`
running-clock mode and `gap_clock_max` remain planned.

See [`doc/MEDIA.md`](MEDIA.md) for how gap-fill works today.

## Why it's not trivial

The current frame is generated **once per resolution+message** and cached
(`<cache_dir>/gapfill/<WxH>-<msghash>.h264`), then repeated 1/s across the gap.
Baking in the gap's timestamp makes the content **unique per gap**, so it can no
longer be cached across gaps — the design has to balance "useful info" against
"generation cost".

`seekAndMux` already has what's needed: at each gap, `gapStart = segmentEnd` and
`gapEnd = seg.Start` (both wall-clock).

## Design: placeholders in `gap_message`

Backwards-compatible; the message content auto-selects the mode:

| `gap_message` | Mode | Cost | Cache |
|---|---|---|---|
| `NO RECORDING` (no placeholder) | **static** (current) | 1 frame, once | by res+msg (exists) |
| `NO RECORDING\n{start} → {end}` | **per-gap frame** | 1 frame per gap | optional per-gap |
| `NO RECORDING\n{clock}` | **running clock** | clip per gap (N frames) | not cacheable |

Placeholders:
- `{start}`, `{end}` — substituted **once** with the gap's times formatted by
  `gap_time_format` / `gap_timezone`; `{date}` is the gap start's calendar date
  (`2006-01-02`) → a static per-gap frame (repeated to fill, like today).
- `{clock}` — a clock that **advances** through the gap → requires a generated
  clip (one frame per tick), not a repeated single frame (not implemented).

## Changes by component

1. **Config (`[media]`)**: extend the meaning of `gap_message` (placeholders).
   New optional keys:
   - `gap_time_format` — Go/strftime-style layout (default `2006-01-02 15:04:05`).
   - `gap_timezone` — `utc` (default, matches the RFC3339 API/index) or `local`.
   - `gap_clock_max` — cap (duration) above which `{clock}` degrades to a
     per-gap `{start} → {end}` frame (see edge cases).
2. **`seekAndMux`** (`internal/media/playback/server.go`): pass the gap's
   wall-clock `gapStart`/`gapEnd` to the filler resolver (already computed).
3. **`gapfill.go`**:
   - **Per-gap frame** (`{start}/{end}/{date}`): substitute the times into the
     message and reuse `ffmpegBlackFrame` (1 frame) + `writeBlackGap` (repeat).
     Only the text varies per gap → **reuses the whole existing machinery**.
   - **Running clock** (`{clock}`): a new function generates a **clip of
     duration = gap** with
     `ffmpeg -f lavfi -i color=black -vf "drawtext=text='%{pts\:gmtime\:<epoch>\:<fmt>}'"`
     (the clock advances with the PTS, starting at the gap's wall-clock), at a
     **low fps (1–2)**; convert to AVCC samples and splice them (with correct
     DTS) instead of repeating one frame.
4. **avc3 / muxing**: unchanged — generated samples carry in-band SPS and avc3
   is already enabled for gap-filled downloads.

## Caching

- **No placeholder** → still cached (cheap, current behavior).
- **Per-gap frame** (implemented) → 1 frame per gap, cached through the same
  resolution+message-hash path (`<WxH>-<crc32(expanded message)>.h264`) so a
  re-download of the same gap/message reuses it across restarts. The in-memory
  map also keys by resolution+message hash.
- **Running clock** → not cacheable (unique timestamps); ffmpeg runs per gap per
  download.

## Edge cases

- **Long gaps** (e.g. the 117-min outage seen in testing): running-clock mode
  would encode thousands of frames. Mitigation: `gap_clock_max` — above the
  threshold, degrade `{clock}` to a per-gap `{start} → {end}` static frame; or
  force fps=1. (Black + digits H264-compress to a few KB/frame, but a cap is
  still wise.)
- **Timezone**: default UTC (matches the index / RFC3339 timestamps elsewhere in
  the API); `local` optional (ffmpeg `localtime` uses the server TZ). Document
  which is shown.
- **ffmpeg unavailable**: fall back to the cached static frame, or to truncating
  at the gap (as today).
- **Performance on small hardware**: `scripts/bench-gapfill.sh` runs the
  gap-fill ffmpeg one-frame command and optional 1 fps clips on the target
  device and reports wall time and sampled peak RSS. Start with small
  resolutions/durations; libx264 can use over 100 MB RSS for a single frame and
  a 60 s clip can exceed 400 MB on x86.
- **Escaping**: the per-gap frame keeps using `drawtext textfile=` (any chars).
  The running clock uses the `%{pts:gmtime:...}` expression inline in the
  filtergraph → escape the date format (`:` → `\:`).

## Work phases

1. **Placeholder parser + `{start}/{end}/{date}` substitution** (per-gap frame).
   **Done** (`expandGapMessage` in `gapfill.go`, lazy per-gap resolution in
   `seekAndMux`, tests in `gapfill_test.go`). `{date}` is the calendar date of
   the gap start (`2006-01-02`); `{start}`/`{end}` use `gap_time_format`.
2. **`{clock}` running-clock mode** + `gap_clock_max` degradation for long gaps.
   Medium effort (new clip-generation function). **Deferred.**
3. **Config** `gap_time_format` / `gap_timezone` / `gap_clock_max` + docs
   (openapi.yaml, MEDIA.md). **Phase-1 keys done**; `gap_clock_max` pending
   with phase 2.

## Recommendation

Start with **Phase 1** (per-gap frame, `gap_message = "NO RECORDING\n{start} → {end}"`):
it satisfies "include the date/time of the missing recording" at **minimum cost
(1 frame per gap)**, reuses almost everything, and is cacheable per gap. The
**running clock (Phase 2)** stays an option for short gaps, auto-degrading on
long ones.
