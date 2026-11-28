export const dialogState = $state({
  open: false,
  title: "",
  body: "",
  kind: "confirm",
  inputLabel: "",
  inputValue: "",
  input2Label: undefined,
  input2Value: "",
  hasSecond: false,
  mustMatch: undefined,
  okLabel: "",
  cancelLabel: "",
  error: "",
  dismissOnBackdrop: true,
});

let currentResolve = null;

export function openDialog(opts) {
  if (currentResolve) closeDialog(null);
  return new Promise((resolve) => {
    currentResolve = resolve;
    dialogState.title = opts.title || "";
    dialogState.body = opts.body || "";
    dialogState.kind = opts.kind || "confirm";
    dialogState.inputLabel = opts.inputLabel || "";
    dialogState.inputValue = opts.inputValue || "";
    dialogState.input2Label = opts.input2Label;
    dialogState.input2Value = opts.input2Value || "";
    dialogState.hasSecond = opts.input2Label !== undefined;
    dialogState.mustMatch = opts.mustMatch;
    dialogState.okLabel = opts.okLabel || "";
    dialogState.cancelLabel = opts.cancelLabel || "";
    dialogState.error = "";
    dialogState.dismissOnBackdrop = opts.dismissOnBackdrop !== false;
    dialogState.open = true;
  });
}

export function closeDialog(value) {
  if (!dialogState.open) return;
  dialogState.open = false;
  const resolve = currentResolve;
  currentResolve = null;
  if (resolve) resolve(value);
}
