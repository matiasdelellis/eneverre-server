export const DISMISS_KEY = "eneverre.upgradePrompt.dismissedVersionCode";

export const upgradeState = $state({
  visible: false,
  kind: "",
  versionName: "",
  versionCode: 0,
  buildUrl: "",
  filename: "",
});
