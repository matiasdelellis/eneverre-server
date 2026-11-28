// Promise-based alert/confirm/prompt API, unchanged for callers. The dialog UI
// is DialogHost.svelte; this file only translates the options and labels.
import { t } from "../i18n.js";
import { openDialog } from "./dialog.svelte.js";

export function alertModal(message, opts = {}) {
  return openDialog({
    title: opts.title || t("dlg.notice"),
    body: message,
    kind: "alert",
    okLabel: opts.okLabel || t("dlg.ok"),
  });
}

export function confirmModal(message, opts = {}) {
  return openDialog({
    title: opts.title || t("dlg.confirm"),
    body: message,
    kind: "confirm",
    okLabel: opts.okLabel || t("dlg.ok"),
    cancelLabel: opts.cancelLabel || t("dlg.cancel"),
  });
}

export function promptModal(message, opts = {}) {
  return openDialog({
    title: opts.title || t("dlg.input"),
    body: message,
    kind: "prompt",
    inputLabel: opts.inputLabel || "",
    inputValue: opts.inputValue || "",
    input2Label: opts.input2Label,
    input2Value: opts.input2Value,
    mustMatch: opts.mustMatch,
    okLabel: opts.okLabel || t("dlg.ok"),
    cancelLabel: opts.cancelLabel || t("dlg.cancel"),
  });
}
