// Reactive state for the playback transport. The timeline/VOD machinery stays
// in playback.js; the bar renders its controls and clock from this store so
// the glyph, speed selection and current time have a single writer.
export const playbackBarState = $state({
  paused: true,
  speed: 1,
  timeText: "",
  events: [], // newest-first motion events across the loaded lanes
});
