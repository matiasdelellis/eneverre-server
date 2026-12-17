# Two-way audio (push-to-talk) — client protocol

This document describes the `talk` endpoint that streams a client's microphone to
a camera's ONVIF Profile T backchannel, and how to implement it in the Android
client. The server side lives in `go/internal/server/handlers_talk.go` and
`go/internal/backchannel/`.

## Overview

```
[Client] ──WebSocket (PCM S16LE)──► [Eneverre] ──RTP (G.722/AAC-LC/G.711)──► [Camera backchannel]
```

The client captures mono PCM and streams it over a WebSocket. By default the
server auto-selects the best codec the camera advertises that it can encode
in-process — **G.722** (16 kHz, lowest latency), then **AAC-LC** (the camera's
rate, typically 16 or 48 kHz), then **G.711** (8 kHz, A-law/µ-law) — resamples
the PCM to that codec's rate and encodes it. The client only sends audio; it
does not receive camera audio on this socket (to *hear* the camera, use the
normal live stream — HLS/WebRTC via the embedded media engine).

**Optional client-side passthrough (AAC/Opus).** When the camera advertises an
AAC (`MPEG4-GENERIC`) backchannel and the client can encode AAC itself
(Android's `MediaCodec` does this in hardware), the client may instead send
**raw AAC-LC access units** and the server forwards them verbatim — no
transcoding — to the camera's AAC track. Select it with the handshake `codec`
field (`"aac"`, see below). Opus is passthrough-only (`"opus"`). PCM clients
need no `codec` field; the server does the wideband encoding itself.

## Endpoint

```
GET wss://<host>/api/camera/{camera_id}/talk        (ws:// for plain HTTP)
```

- One active session **per camera**. A second concurrent client is rejected.
- `{camera_id}` is the camera `id` from `GET /api/cameras`.

## Capability discovery

A camera supports talk when its INI defines a `backchannel` URL **or** the
server's startup/create-time probe found an ONVIF backchannel on the camera's
own `source` URL (the normal thingino case — the `backchannel` key is an
override). Discover it from the camera list:

```
GET /api/cameras   →   [ { "id": "galeria",
                           "capabilities": { "talk": true, "talk_codecs": ["aac","g711"], ... },
                           ... } ]
```

Show the push-to-talk button only when `capabilities.talk == true`.

`capabilities.talk_codecs` lists which codecs that camera actually accepts,
discovered by probing its backchannel SDP at startup. Use it to pick the codec
instead of guessing:

- If the list contains `"g722"`, omitting `codec` (sending PCM) makes the server
  encode G.722 at 16 kHz. It is preferred automatically for lowest latency.
- If the list contains `"aac"`, omitting `codec` makes the server encode AAC-LC
  from PCM in the camera's rate. A client that can encode AAC itself may instead
  send `{"codec": "aac"}` for passthrough.
- `"opus"` means the camera takes raw 20 ms Opus packets (`{"codec": "opus"}`,
  RFC 7587 passthrough — the client encodes Opus itself).
- `"g711"` is always available as the 8 kHz telephony fallback (also selectable
  with `{"codec": "g711"}`). If the list is **absent/empty** (the camera was
  unreachable when probed, or the probe hasn't finished), omit `codec`: the
  server picks whatever the SDP offers when the session dials.

## Authentication

The access token (the same Bearer token used for the REST API) authenticates the
WebSocket, validated **before** the upgrade. Two carriers are supported:

1. **`Sec-WebSocket-Protocol` subprotocol carrier** — the client offers
   `["eneverre-talk", "<token>"]`; the server echoes only `eneverre-talk`. This
   is what the **browser** uses, because browsers cannot set an `Authorization`
   header on a WebSocket upgrade. It keeps the token out of the URL and out of
   reverse-proxy access logs.
2. **`Authorization: Bearer <token>` header** — standard; not usable from a
   browser WebSocket, but **fully usable from Android** (OkHttp can set it).

There is deliberately no `?token=` query fallback: it would put a session
token in URLs and proxy logs.

> **Android should use option 2 (Bearer header).** It is the simplest and keeps
> the token out of the URL/logs, with no subprotocol handling needed.

An invalid/missing token → HTTP `401` and the WebSocket never opens.

## Message flow

```
Client                                  Server
  │                                        │
  │──── (WS upgrade, auth) ───────────────►│  101 Switching Protocols
  │                                        │  (server dials the camera, ~1 s)
  │──── JSON {"sampleRate": N} ───────────►│  (1) Handshake
  │                                        │
  │◄─── JSON {"status":"ready"} ───────────│  (2) Backchannel is live → speak now
  │                                        │
  │──── binary S16LE PCM ─────────────────►│  (3) Audio (repeated)
  │──── binary S16LE PCM ─────────────────►│
  │              ...                       │
  │◄─── ping ──────────────────────────────│  (4) Keepalive every 25 s
  │──── pong ─────────────────────────────►│      (auto-handled by OkHttp)
  │                                        │
  │──── Close ────────────────────────────►│  (5) Release (TEARDOWN to camera)
```

1. **Handshake** — immediately after the socket opens, send a **text** message
   with the capture sample rate: `{"sampleRate": 16000}`. Must be ≥ 8000; mono
   only. Prefer a low rate — see [Bandwidth](#bandwidth).
   - Omit `codec` (or send `"pcm"`) for the default **PCM auto path**: the
     server picks G.722, then encodable AAC-LC, then G.711 from the camera SDP
     and encodes it. To pin a PCM-encoded codec, send `"codec": "g722"` or
     `"codec": "g711"`; the binary messages are still PCM.
   - To send AAC yourself instead of PCM, add `"codec": "aac"`:
     `{"sampleRate": 16000, "codec": "aac"}`. Then the binary messages you send
     are **raw AAC-LC access units** (one AU per message), not PCM. The camera
     must expose an AAC backchannel or the socket is closed with an RTSP error.
   - To send Opus, add `"codec": "opus"`:
     `{"codec": "opus"}` (sampleRate is ignored). Then the binary messages are
     **raw Opus packets, one 20 ms frame per message** (RFC 7587 passthrough —
     the server does not transcode; it forwards each packet in one RTP frame).
     The camera must expose an Opus backchannel or the socket is closed with an
     RTSP error. Client-side Opus encoding is available on Android (`MediaCodec`)
     and Chrome/Edge (`WebCodecs AudioEncoder`).
2. **Ready** — the server sends exactly one **text** message `{"status":"ready"}`
   once the RTSP backchannel is live (the dial takes ~1 s). Use it to switch the
   UI from "connecting" to "talking" so the user does not clip the first second
   of speech. (Audio sent before `ready` is buffered, not lost, but the camera
   isn't playing it yet.)
3. **Audio** — send **binary** messages of raw mono **S16LE** PCM at the sample
   rate you announced. Any chunk size up to 1 MiB per message (larger frames close
   the socket with 1009); the server frames it into 20 ms packets.
4. **Keepalive** — the server pings every 25 s and drops the session if no pong
   or audio arrives within 60 s (reclaims the camera slot from dead clients).
   OkHttp answers pings with pongs automatically — nothing to do.
5. **Close** — closing the WebSocket ends the session; the server sends TEARDOWN
   to the camera and frees the per-camera slot.

## Audio format

Default PCM paths (auto, `"g711"`, `"g722"`, or server-encoded AAC):

| Stage | Format |
|---|---|
| Client → server | **PCM S16LE, mono**, any sample rate **≥ 8000 Hz** (16000 recommended — see below) |
| Server internal | stateful resample to the chosen codec's rate, then native encode: G.711 at **8 kHz**, G.722 at **16 kHz**, or AAC-LC at the **camera's rate** (e.g. 16 or 48 kHz) |
| Server → camera | **G.711** A-law/µ-law, **G.722** (RTP clock 8 kHz, 20 ms frames), or **AAC-LC** (RFC 3640 AAC-hbr, 1024-sample AUs), selected from the camera SDP |

Auto-selection order is G.722 → encodable AAC-LC → G.711. All PCM paths stream
encoded silence from the server's first frame, so the camera channel is warm
before the user speaks and the client does not need to send silence.

Android's `AudioRecord` with `ENCODING_PCM_16BIT` already produces little-endian
16-bit PCM, so its bytes can be sent verbatim — no conversion needed.

AAC passthrough path (`"codec": "aac"`):

| Stage | Format |
|---|---|
| Client → server | **raw AAC-LC access units**, mono, one AU per binary message (ADTS wrapping is tolerated — the server strips it) |
| Server internal | RFC 3640 `MPEG4-GENERIC` / AAC-hbr framing only — **no transcoding** |
| Server → camera | the same AAC-LC AUs, at the camera track's clock rate (e.g. 16 kHz) |

The client's encoder must match the camera's advertised AAC config: **AAC-LC,
mono, the track's sample rate** (typically 16000 Hz), 1024-sample frames. On
Android, configure `MediaCodec` for `audio/mp4a-latm` with
`AACObjectLC`, `KEY_SAMPLE_RATE = 16000`, `KEY_CHANNEL_COUNT = 1`, and send each
output buffer (one access unit) as a binary WebSocket message. The `announced`
`sampleRate` in the handshake is ignored on the AAC path (the AU rate is fixed by
the encoder), but send it anyway for forward compatibility.

Opus path (`"codec": "opus"`):

| Stage | Format |
|---|---|
| Client → server | **raw Opus packets**, mono, one **20 ms frame** per binary message |
| Server internal | RFC 7587 passthrough only — **no transcoding, no AU framing** |
| Server → camera | the same Opus packets, one per RTP frame, 48 kHz timestamp clock (+960 per frame) |

The client's encoder must emit 20 ms frames (the RTP timestamp increments assume
it). On Android, configure `MediaCodec` for `audio/opus` with
`KEY_CHANNEL_COUNT = 1` and a 20 ms frame duration; on Chrome/Edge, a
`WebCodecs AudioEncoder` with `codec: "opus"`, 48 kHz mono, 960-sample frames.

### AAC warm-up (required): stream silence until the user speaks

A camera does not become ready to *receive* backchannel audio the instant it
answers RTSP `PLAY` — it still has to wire up its decoder and speaker path, and
that warm-up takes a fraction of a second that the camera never announces on the
wire. Any real audio that arrives during it is dropped, clipping the start of the
first word.

The **PCM paths** (G.711, G.722 and server-encoded AAC) never notice this: the
server streams encoded silence from its first frame, so the channel is already
warm by the time the user speaks. The **AAC passthrough path**
(`"codec": "aac"`) is different — the server sends nothing until the client
sends the first AU — so the camera has no warm-up stream and the client must
provide it. Opus passthrough likewise starts only at the first client packet.
The server does **not** add a compensating delay on any path; it goes live as
soon as the RTSP handshake completes.

**What the client must do:** as soon as it receives `{"status":"ready"}`, start
feeding the encoder **silence** (zero-filled PCM buffers) and send those AUs
immediately, before the user actually talks. The encoder is already configured
with the camera's exact format, so encoding silence is free and always correct.
The camera warms up on that silence during the connect + user-reaction window, so
the user's first words arrive on an already-live channel — no clipping, no added
latency. Keep streaming silence during pauses too, or stop and let the next real
AU restart the flow; either works once the channel is warm.

## Bandwidth

The client→server leg is **uncompressed** PCM, so its bit rate is just
`sampleRate × 16 bits`:

| Capture rate | Uplink | Notes |
|---|---|---|
| 48000 Hz | ~768 kbps | wasteful — see below |
| 16000 Hz | ~256 kbps | **recommended** |
| 8000 Hz | ~128 kbps | minimum; matches the sink exactly |

The server resamples to the selected encoder rate: **8 kHz** for G.711, **16 kHz**
for G.722, or the **camera's AAC rate** (often 16 kHz, 48 kHz on thingino/
prudynt). On a G.711-only camera, capturing at 48 kHz sends ~12× more data than
the 8 kHz result needs with no quality gain; on a 16 kHz or 48 kHz AAC camera,
the extra capture bandwidth preserves the wideband signal. Capture at:

- **16000 Hz** is the sweet spot for constrained/unknown cameras: low uplink,
  broad device support, and enough bandwidth for G.722/16 kHz AAC (48 kHz AAC
  cameras upsample server-side).
- **48000 Hz** gives the best quality on a 48 kHz AAC camera (avoids the
  upsampling step) and is fine on a LAN.
- **8000 Hz** is the absolute minimum and matches G.711 one-to-one; use it on
  constrained cellular uplinks if `AudioRecord` supports it on the device.

Set `SAMPLE_RATE` accordingly in the examples below and announce the same value
in the handshake. (Push-to-talk is bursty — bandwidth is only spent while the
button is held — but on a weak mobile uplink the lower rate still matters.)

## Errors

Before the upgrade (HTTP status; surfaces in OkHttp's `onFailure` with the
`Response`):

| Status | Meaning |
|---|---|
| `401` | Missing/invalid token |
| `404` | Camera has no two-way audio (`capabilities.talk == false`) or unknown id |
| `409` | Another client already has an active talk session for this camera |

If the camera backchannel fails to come up, the server accepts the upgrade and
then closes the socket with a close reason `RTSP error: ...` (surfaces in
`onClosing`/`onClosed`; any credentials in the camera URL are stripped). If the
camera drops the RTSP session mid-talk, the socket is closed with code 1011 and
the reason `backchannel closed by camera` — reconnect to start a new session.

### Deployment gotcha: WebSocket over HTTP/3

If the handshake fails in a browser with nothing more useful than *"can't
establish a connection to the server at wss://..."* while the rest of the API
works fine, check the reverse proxy's HTTP version. Caddy advertises HTTP/3
(`alt-svc: h3=":443"`) by default and does **not** translate
WebSocket-over-HTTP/3 (RFC 9220 Extended CONNECT) into the HTTP/1.1 `Upgrade`
the server needs: over h1.1 the handshake returns `101` correctly (verify with
`curl --http1.1`), over h3 it never reaches the handler.

The fix is a global options block in the Caddyfile so the site stops offering
h3 — see [`example/Caddyfile`](example/Caddyfile):

```
{
    servers {
        protocols h1 h2
    }
}
```

Browsers cache `alt-svc: h3` for up to 30 days, so test in a private window
after reloading Caddy. (As a client-side check only,
`network.http.http3.enable = false` in Firefox's `about:config` confirms the
diagnosis without touching the server.)

## Android implementation (Kotlin + OkHttp)

### Dependencies

```kotlin
implementation("com.squareup.okhttp3:okhttp:4.12.0")
```

### Permissions (AndroidManifest.xml)

```xml
<uses-permission android:name="android.permission.RECORD_AUDIO" />
<uses-permission android:name="android.permission.INTERNET" />
```

Request `RECORD_AUDIO` at runtime (API 23+) before starting.

### Choosing the codec

Read `capabilities.talk_codecs` from `GET /api/cameras` (see
[Capability discovery](#capability-discovery)). The simplest choice is to send
PCM (omit `codec`) for every camera: the server auto-selects G.722, then AAC-LC,
then G.711 and does the encoding itself. Android may optionally pass
`{"codec": "aac"}` when it can encode AAC-LC in hardware (`MediaCodec`) to
offload the server and get wideband audio; `"opus"` (raw 20 ms Opus packets, RFC
7587 passthrough) is also available for clients that encode Opus themselves:

```kotlin
val useAac = camera.capabilities.talkCodecs?.contains("aac") == true
```

Pass that to the client (`aac = useAac`). When `aac` is false, keep the default
PCM handshake — the server still picks the best codec the camera supports.

### Push-to-talk client

```kotlin
import android.media.AudioFormat
import android.media.AudioRecord
import android.media.MediaCodec
import android.media.MediaCodecInfo
import android.media.MediaFormat
import android.media.MediaRecorder
import okhttp3.*
import okio.ByteString.Companion.toByteString
import kotlin.concurrent.thread

/**
 * Streams the mic to wss://<host>/api/camera/<camId>/talk while active.
 * @param baseWsUrl e.g. "wss://nvr.example.com"
 * @param token     the Bearer access token used for the REST API
 * @param aac       true to encode AAC-LC on-device (only if the camera lists
 *                  "aac" in capabilities.talk_codecs); false sends raw PCM
 *                  (the server picks G.722/AAC-LC/G.711 from the camera SDP)
 */
class TalkClient(
    private val baseWsUrl: String,
    private val camId: String,
    private val token: String,
    private val aac: Boolean = false,
    private val onReady: () -> Unit = {},
    private val onEnd: (reason: String?) -> Unit = {},
) {
    private companion object {
        const val SAMPLE_RATE = 16000   // low rate → less uplink; see "Bandwidth"
    }

    private val client = OkHttpClient.Builder()
        // Optional: also detect a dead server from the client side.
        .pingInterval(25, java.util.concurrent.TimeUnit.SECONDS)
        .build()

    private var ws: WebSocket? = null
    private var recorder: AudioRecord? = null
    private var encoder: MediaCodec? = null   // AAC path only
    @Volatile private var running = false

    fun start() {
        val request = Request.Builder()
            .url("$baseWsUrl/api/camera/$camId/talk")
            // Android can set the Authorization header directly — no token in URL.
            .header("Authorization", "Bearer $token")
            .build()

        ws = client.newWebSocket(request, object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) {
                // 1. Handshake: announce the rate, and the codec when sending AAC.
                if (aac) {
                    webSocket.send("""{"sampleRate": $SAMPLE_RATE, "codec": "aac"}""")
                    startRecordingAAC(webSocket)
                } else {
                    webSocket.send("""{"sampleRate": $SAMPLE_RATE}""")
                    startRecordingPCM(webSocket)
                }
            }

            override fun onMessage(webSocket: WebSocket, text: String) {
                // 2. Server signals the camera backchannel is live.
                if (text.contains("\"ready\"")) onReady()
            }

            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                stop(); onEnd(reason)
            }

            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                stop(); onEnd(reason)
            }

            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                // response?.code is 401 / 404 / 409 for auth / capability / busy.
                stop(); onEnd(response?.let { "HTTP ${it.code}" } ?: t.message)
            }
        })
    }

    /** Default path: stream raw mono S16LE PCM; the server picks and encodes the best camera codec. */
    @Suppress("MissingPermission")
    private fun startRecordingPCM(webSocket: WebSocket) {
        val minBuf = AudioRecord.getMinBufferSize(
            SAMPLE_RATE, AudioFormat.CHANNEL_IN_MONO, AudioFormat.ENCODING_PCM_16BIT
        )
        recorder = AudioRecord(
            MediaRecorder.AudioSource.MIC,
            SAMPLE_RATE, AudioFormat.CHANNEL_IN_MONO, AudioFormat.ENCODING_PCM_16BIT,
            minBuf
        ).also { it.startRecording() }
        running = true

        thread(name = "talk-mic") {
            val buf = ByteArray(minBuf)
            while (running) {
                val n = recorder?.read(buf, 0, buf.size) ?: -1
                if (n > 0) {
                    // AudioRecord gives little-endian S16 — send the bytes as-is.
                    webSocket.send(buf.toByteString(0, n))
                }
            }
        }
    }

    /**
     * AAC path: encode AAC-LC on-device with MediaCodec and send one raw access
     * unit per WebSocket message; the server forwards them untranscoded. The
     * format (AAC-LC, mono, SAMPLE_RATE) must match the camera's MPEG4-GENERIC
     * track — for these cameras that is 16 kHz (config=1408).
     */
    @Suppress("MissingPermission")
    private fun startRecordingAAC(webSocket: WebSocket) {
        val minBuf = AudioRecord.getMinBufferSize(
            SAMPLE_RATE, AudioFormat.CHANNEL_IN_MONO, AudioFormat.ENCODING_PCM_16BIT
        )
        recorder = AudioRecord(
            MediaRecorder.AudioSource.MIC,
            SAMPLE_RATE, AudioFormat.CHANNEL_IN_MONO, AudioFormat.ENCODING_PCM_16BIT,
            minBuf
        ).also { it.startRecording() }

        val format = MediaFormat.createAudioFormat(
            MediaFormat.MIMETYPE_AUDIO_AAC, SAMPLE_RATE, 1
        ).apply {
            setInteger(MediaFormat.KEY_AAC_PROFILE, MediaCodecInfo.CodecProfileLevel.AACObjectLC)
            setInteger(MediaFormat.KEY_BIT_RATE, 32000)   // plenty for 16 kHz voice
            setInteger(MediaFormat.KEY_MAX_INPUT_SIZE, minBuf)
        }
        val codec = MediaCodec.createEncoderByType(MediaFormat.MIMETYPE_AUDIO_AAC).apply {
            configure(format, null, null, MediaCodec.CONFIGURE_FLAG_ENCODE)
            start()
        }
        encoder = codec
        running = true

        thread(name = "talk-aac") {
            val info = MediaCodec.BufferInfo()
            while (running) {
                // Feed mic PCM into the encoder.
                val inIdx = codec.dequeueInputBuffer(10_000)
                if (inIdx >= 0) {
                    val inBuf = codec.getInputBuffer(inIdx)!!.also { it.clear() }
                    val n = recorder?.read(inBuf, inBuf.capacity()) ?: -1
                    codec.queueInputBuffer(inIdx, 0, maxOf(n, 0), 0, 0)
                }
                // Drain encoded AAC access units; one per WebSocket message.
                var outIdx = codec.dequeueOutputBuffer(info, 0)
                while (outIdx >= 0) {
                    // The first output is the AudioSpecificConfig (CSD) — not audio.
                    val isConfig = info.flags and MediaCodec.BUFFER_FLAG_CODEC_CONFIG != 0
                    if (info.size > 0 && !isConfig) {
                        val outBuf = codec.getOutputBuffer(outIdx)!!
                        val au = ByteArray(info.size)
                        outBuf.position(info.offset)
                        outBuf.get(au)
                        webSocket.send(au.toByteString())
                    }
                    codec.releaseOutputBuffer(outIdx, false)
                    outIdx = codec.dequeueOutputBuffer(info, 0)
                }
            }
        }
    }

    /** Idempotent; safe to call from any callback or on button release. */
    fun stop() {
        running = false
        recorder?.apply { runCatching { stop() }; release() }
        recorder = null
        encoder?.apply { runCatching { stop() }; release() }
        encoder = null
        ws?.close(1000, "user released")
        ws = null
    }
}
```

### Hooking up the button (hold-to-talk)

```kotlin
val talk = TalkClient(
    baseWsUrl = "wss://nvr.example.com",
    camId = camera.id,
    token = session.accessToken,
    aac = camera.capabilities.talkCodecs?.contains("aac") == true,
    onReady = { runOnUiThread { button.text = "🔴 Talking — go ahead" } },
    onEnd = { runOnUiThread { button.text = "🎤 Hold to talk" } },
)

button.setOnTouchListener { _, event ->
    when (event.action) {
        MotionEvent.ACTION_DOWN -> {
            button.text = "⏳ Connecting…"
            talk.start(); true
        }
        MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
            talk.stop(); true
        }
        else -> false
    }
}
```

### Java equivalent

Same behaviour as the Kotlin client above.

```java
import android.media.AudioFormat;
import android.media.AudioRecord;
import android.media.MediaCodec;
import android.media.MediaCodecInfo;
import android.media.MediaFormat;
import android.media.MediaRecorder;
import androidx.annotation.Nullable;
import java.io.IOException;
import java.nio.ByteBuffer;
import java.util.concurrent.TimeUnit;
import okhttp3.*;
import okio.ByteString;

/** Streams the mic to wss://<host>/api/camera/<camId>/talk while active. */
public class TalkClient {

    /** UI callbacks (invoked on OkHttp threads — marshal to the UI thread). */
    public interface Listener {
        void onReady();
        void onEnd(@Nullable String reason);
    }

    private static final int SAMPLE_RATE = 16000;   // low rate → less uplink; see "Bandwidth"

    private final String baseWsUrl;   // e.g. "wss://nvr.example.com"
    private final String camId;
    private final String token;       // Bearer access token used for the REST API
    private final boolean aac;        // true → encode AAC-LC on-device; false → PCM (server encodes)
    private final Listener listener;

    private final OkHttpClient client = new OkHttpClient.Builder()
            // Optional: also detect a dead server from the client side.
            .pingInterval(25, TimeUnit.SECONDS)
            .build();

    private WebSocket ws;
    private AudioRecord recorder;
    private MediaCodec encoder;       // AAC path only
    private volatile boolean running;

    public TalkClient(String baseWsUrl, String camId, String token, boolean aac, Listener listener) {
        this.baseWsUrl = baseWsUrl;
        this.camId = camId;
        this.token = token;
        this.aac = aac;
        this.listener = listener;
    }

    public void start() {
        Request request = new Request.Builder()
                .url(baseWsUrl + "/api/camera/" + camId + "/talk")
                // Android can set the Authorization header directly — no token in URL.
                .header("Authorization", "Bearer " + token)
                .build();

        ws = client.newWebSocket(request, new WebSocketListener() {
            @Override
            public void onOpen(WebSocket webSocket, Response response) {
                // 1. Handshake: announce the rate, and the codec when sending AAC.
                if (aac) {
                    webSocket.send("{\"sampleRate\": " + SAMPLE_RATE + ", \"codec\": \"aac\"}");
                    startRecordingAAC(webSocket);
                } else {
                    webSocket.send("{\"sampleRate\": " + SAMPLE_RATE + "}");
                    startRecordingPCM(webSocket);
                }
            }

            @Override
            public void onMessage(WebSocket webSocket, String text) {
                // 2. Server signals the camera backchannel is live.
                if (text.contains("\"ready\"")) listener.onReady();
            }

            @Override
            public void onClosing(WebSocket webSocket, int code, String reason) {
                stop();
                listener.onEnd(reason);
            }

            @Override
            public void onClosed(WebSocket webSocket, int code, String reason) {
                stop();
                listener.onEnd(reason);
            }

            @Override
            public void onFailure(WebSocket webSocket, Throwable t, @Nullable Response response) {
                // response.code() is 401 / 404 / 409 for auth / capability / busy.
                stop();
                listener.onEnd(response != null ? "HTTP " + response.code() : t.getMessage());
            }
        });
    }

    /** Default path: stream raw mono S16LE PCM; the server picks and encodes the best camera codec. */
    @SuppressWarnings("MissingPermission")
    private void startRecordingPCM(final WebSocket webSocket) {
        int minBuf = AudioRecord.getMinBufferSize(
                SAMPLE_RATE, AudioFormat.CHANNEL_IN_MONO, AudioFormat.ENCODING_PCM_16BIT);
        recorder = new AudioRecord(
                MediaRecorder.AudioSource.MIC,
                SAMPLE_RATE, AudioFormat.CHANNEL_IN_MONO, AudioFormat.ENCODING_PCM_16BIT,
                minBuf);
        recorder.startRecording();
        running = true;

        final int bufSize = minBuf;
        new Thread(() -> {
            byte[] buf = new byte[bufSize];
            while (running) {
                int n = recorder != null ? recorder.read(buf, 0, buf.length) : -1;
                if (n > 0) {
                    // AudioRecord gives little-endian S16 — send the bytes as-is.
                    webSocket.send(ByteString.of(buf, 0, n));
                }
            }
        }, "talk-mic").start();
    }

    /**
     * AAC path: encode AAC-LC on-device and send one raw access unit per message;
     * the server forwards them untranscoded. The format (AAC-LC, mono, SAMPLE_RATE)
     * must match the camera's MPEG4-GENERIC track — 16 kHz for these cameras.
     */
    @SuppressWarnings("MissingPermission")
    private void startRecordingAAC(final WebSocket webSocket) {
        int minBuf = AudioRecord.getMinBufferSize(
                SAMPLE_RATE, AudioFormat.CHANNEL_IN_MONO, AudioFormat.ENCODING_PCM_16BIT);
        recorder = new AudioRecord(
                MediaRecorder.AudioSource.MIC,
                SAMPLE_RATE, AudioFormat.CHANNEL_IN_MONO, AudioFormat.ENCODING_PCM_16BIT,
                minBuf);
        recorder.startRecording();

        MediaFormat format = MediaFormat.createAudioFormat(
                MediaFormat.MIMETYPE_AUDIO_AAC, SAMPLE_RATE, 1);
        format.setInteger(MediaFormat.KEY_AAC_PROFILE, MediaCodecInfo.CodecProfileLevel.AACObjectLC);
        format.setInteger(MediaFormat.KEY_BIT_RATE, 32000);   // plenty for 16 kHz voice
        format.setInteger(MediaFormat.KEY_MAX_INPUT_SIZE, minBuf);
        try {
            encoder = MediaCodec.createEncoderByType(MediaFormat.MIMETYPE_AUDIO_AAC);
        } catch (IOException e) {
            stop();
            listener.onEnd("AAC encoder unavailable");
            return;
        }
        encoder.configure(format, null, null, MediaCodec.CONFIGURE_FLAG_ENCODE);
        encoder.start();
        running = true;

        final MediaCodec codec = encoder;
        new Thread(() -> {
            MediaCodec.BufferInfo info = new MediaCodec.BufferInfo();
            while (running) {
                // Feed mic PCM into the encoder.
                int inIdx = codec.dequeueInputBuffer(10_000);
                if (inIdx >= 0) {
                    ByteBuffer inBuf = codec.getInputBuffer(inIdx);
                    inBuf.clear();
                    int n = recorder != null ? recorder.read(inBuf, inBuf.capacity()) : -1;
                    codec.queueInputBuffer(inIdx, 0, Math.max(n, 0), 0, 0);
                }
                // Drain encoded AAC access units; one per WebSocket message.
                int outIdx = codec.dequeueOutputBuffer(info, 0);
                while (outIdx >= 0) {
                    // The first output is the AudioSpecificConfig (CSD) — not audio.
                    boolean isConfig = (info.flags & MediaCodec.BUFFER_FLAG_CODEC_CONFIG) != 0;
                    if (info.size > 0 && !isConfig) {
                        ByteBuffer outBuf = codec.getOutputBuffer(outIdx);
                        byte[] au = new byte[info.size];
                        outBuf.position(info.offset);
                        outBuf.get(au);
                        webSocket.send(ByteString.of(au));
                    }
                    codec.releaseOutputBuffer(outIdx, false);
                    outIdx = codec.dequeueOutputBuffer(info, 0);
                }
            }
        }, "talk-aac").start();
    }

    /** Idempotent; safe to call from any callback or on button release. */
    public void stop() {
        running = false;
        if (recorder != null) {
            try { recorder.stop(); } catch (IllegalStateException ignored) {}
            recorder.release();
            recorder = null;
        }
        if (encoder != null) {
            try { encoder.stop(); } catch (IllegalStateException ignored) {}
            encoder.release();
            encoder = null;
        }
        if (ws != null) {
            ws.close(1000, "user released");
            ws = null;
        }
    }
}
```

Button hookup (hold-to-talk):

```java
boolean useAac = camera.getCapabilities().getTalkCodecs() != null
        && camera.getCapabilities().getTalkCodecs().contains("aac");
TalkClient talk = new TalkClient(
        "wss://nvr.example.com",
        camera.getId(),
        session.getAccessToken(),
        useAac,
        new TalkClient.Listener() {
            @Override public void onReady() {
                runOnUiThread(() -> button.setText("🔴 Talking — go ahead"));
            }
            @Override public void onEnd(@Nullable String reason) {
                runOnUiThread(() -> button.setText("🎤 Hold to talk"));
            }
        });

button.setOnTouchListener((v, event) -> {
    switch (event.getAction()) {
        case MotionEvent.ACTION_DOWN:
            button.setText("⏳ Connecting…");
            talk.start();
            return true;
        case MotionEvent.ACTION_UP:
        case MotionEvent.ACTION_CANCEL:
            talk.stop();
            return true;
        default:
            return false;
    }
});
```

### Notes

- **Wait for `ready` before speaking.** The `onReady` callback marks the moment
  the camera is actually playing your audio; speaking earlier clips the start.
- **Show the button only when `capabilities.talk` is true** (from `/api/cameras`).
- **PCM works with every camera** (the server picks G.722/AAC-LC/G.711 from the
  SDP). Only send client-encoded AAC (`"codec": "aac"`) when
  `capabilities.talk_codecs` contains `"aac"`; otherwise the server closes the
  socket with an `RTSP error`.
- **AAC: one raw access unit per binary message**, AAC-LC / mono / same rate as
  the camera track (16 kHz here). Don't prepend ADTS (the server tolerates it but
  raw AUs from `MediaCodec` are what you want) and skip the codec-config buffer.
- **One session per camera** — expect `409` if someone else is already talking.
- **Half-duplex** — this socket is send-only. Keep the live view playing to hear
  the camera.
- OkHttp responds to the server's pings automatically; the optional
  `pingInterval` above just lets the client also notice a dead server faster.
