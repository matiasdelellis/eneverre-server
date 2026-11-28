export const toasts = $state([]);
let nextId = 1;

export function addToast(message, { type = "info", duration = 3000 } = {}) {
  const id = nextId++;
  toasts.push({ id, message, type, shown: false });
  requestAnimationFrame(() => {
    const item = toasts.find((x) => x.id === id);
    if (item) item.shown = true;
  });
  const timer = setTimeout(() => removeToast(id), duration);
  return () => {
    clearTimeout(timer);
    removeToast(id);
  };
}

export function removeToast(id) {
  const item = toasts.find((x) => x.id === id);
  if (!item || item.closing) return;
  item.closing = true;
  item.shown = false;
  setTimeout(() => {
    const i = toasts.findIndex((x) => x.id === id);
    if (i >= 0) toasts.splice(i, 1);
  }, 400);
}
