export const talkState = $state({
  cam: null,
  visible: false,
  armed: false,
  arming: false,
  sessionState: "idle", // "idle" | "connecting" | "talking"
});
