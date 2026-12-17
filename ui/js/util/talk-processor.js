// AudioWorklet capture for push-to-talk. Runs on the audio thread (not the main
// UI thread), converts mono float32 input to S16LE PCM, batches ~20 ms worth of
// samples and transfers each Int16Array buffer to the main thread.
class TalkProcessor extends AudioWorkletProcessor {
  constructor(options) {
    super();
    const opts = (options && options.processorOptions) || {};
    const batch = Math.max(128, Math.round(opts.batchFrames || 1024));
    this.buf = new Int16Array(batch);
    this.fill = 0;
  }

  process(inputs) {
    const input = inputs[0] && inputs[0][0];
    if (!input) return true;
    for (let i = 0; i < input.length; i++) {
      const s = Math.max(-1, Math.min(1, input[i]));
      this.buf[this.fill++] = s < 0 ? s * 0x8000 : s * 0x7fff;
      if (this.fill === this.buf.length) {
        const out = this.buf;
        this.buf = new Int16Array(out.length);
        this.fill = 0;
        this.port.postMessage(out.buffer, [out.buffer]);
      }
    }
    return true;
  }
}

registerProcessor("talk-pcm", TalkProcessor);
