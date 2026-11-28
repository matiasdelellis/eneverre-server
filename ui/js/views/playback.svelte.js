// Reactive state for the playback transport. The timeline/VOD machinery stays
// in playback.js; the bar's own controls render from this store so the glyph
// and speed selection have a single writer.
export const playbackBarState = $state({
  paused: true,
  speed: 1,
});
