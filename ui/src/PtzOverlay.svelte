<script>
  import { onMount } from "svelte";
  import { ptzState } from "../js/views/ptz.svelte.js";
  import { hidePtzModal, openPtzFromFab } from "../js/views/ptz.js";
  import { get, set, PTZ_MODAL_POS_KEY } from "../js/util/storage.js";
  import { icon } from "../js/ui/icons.js";
  import { t } from "../js/i18n.js";
  import PtzPanel from "./PtzPanel.svelte";

  const POS_KEY = PTZ_MODAL_POS_KEY;
  const MOBILE_QUERY = "(max-width: 900px)";

  let modalEl = $state(null);
  let pos = $state(null);
  let dragging = $state(false);
  let mobile = $state(typeof window !== "undefined" && !!window.matchMedia?.(MOBILE_QUERY).matches);
  let drag = null;

  let title = $derived(
    ptzState.cam
      ? `${ptzState.cam.capabilities?.ptz ? t("ptz.title") : t("ptz.control")} — ${ptzState.cam.name || ptzState.cam.id}`
      : t("ptz.title"),
  );

  function loadPos() {
    try {
      const raw = get(POS_KEY);
      if (!raw) return null;
      const saved = JSON.parse(raw);
      if (typeof saved.left === "number" && typeof saved.top === "number") return saved;
    } catch {}
    return null;
  }

  function savePos() {
    if (!pos) return;
    try { set(POS_KEY, JSON.stringify({ left: pos.left, top: pos.top })); } catch {}
  }

  function clampPos(next) {
    const rect = modalEl?.getBoundingClientRect();
    const w = rect?.width || modalEl?.offsetWidth || 244;
    const h = rect?.height || modalEl?.offsetHeight || 240;
    return {
      left: Math.min(Math.max(8, next.left), Math.max(8, window.innerWidth - w - 8)),
      top: Math.min(Math.max(8, next.top), Math.max(8, window.innerHeight - h - 8)),
    };
  }

  function applyDesktopPos() {
    if (!modalEl) return;
    const saved = loadPos() || {
      left: window.innerWidth - (modalEl.offsetWidth || 244) - 16,
      top: 80,
    };
    pos = clampPos(saved);
  }

  function startDrag(e) {
    if (mobile || !modalEl) return;
    if (e.button !== undefined && e.button !== 0) return;
    if (e.target.closest("button")) return;
    const rect = modalEl.getBoundingClientRect();
    drag = {
      pointerId: e.pointerId,
      startX: e.clientX,
      startY: e.clientY,
      originLeft: rect.left,
      originTop: rect.top,
    };
    dragging = true;
    e.currentTarget.setPointerCapture?.(e.pointerId);
    e.preventDefault();
  }

  function moveDrag(e) {
    if (!drag || e.pointerId !== drag.pointerId) return;
    pos = clampPos({
      left: drag.originLeft + (e.clientX - drag.startX),
      top: drag.originTop + (e.clientY - drag.startY),
    });
    e.preventDefault();
  }

  function endDrag(e) {
    if (!drag) return;
    if (e.pointerId !== undefined && e.pointerId !== drag.pointerId) return;
    dragging = false;
    drag = null;
    savePos();
  }

  function onResize() {
    if (!ptzState.open || mobile) return;
    if (!pos) applyDesktopPos();
    else pos = clampPos(pos);
  }

  function onKeydown(e) {
    if (e.key !== "Escape" || !ptzState.open || e.defaultPrevented) return;
    e.preventDefault();
    hidePtzModal();
  }

  onMount(() => {
    const mq = window.matchMedia ? window.matchMedia(MOBILE_QUERY) : null;
    const onChange = (e) => {
      mobile = e.matches;
      if (mobile) {
        pos = null;
        dragging = false;
        drag = null;
      } else if (ptzState.open) {
        applyDesktopPos();
      }
    };
    if (mq?.addEventListener) mq.addEventListener("change", onChange);
    else if (mq?.addListener) mq.addListener(onChange);
    return () => {
      if (mq?.removeEventListener) mq.removeEventListener("change", onChange);
      else if (mq?.removeListener) mq.removeListener(onChange);
    };
  });

  $effect(() => {
    if (ptzState.open && modalEl && !mobile) applyDesktopPos();
    if (!ptzState.open) {
      dragging = false;
      drag = null;
    }
  });
</script>

<svelte:window onresize={onResize} onkeydown={onKeydown} />

<div
  id="ptz-modal"
  class="ptz-modal"
  class:dragging
  role="dialog"
  aria-modal="false"
  aria-labelledby="ptz-modal-title"
  tabindex="-1"
  hidden={!ptzState.open}
  bind:this={modalEl}
  style:left={!mobile && pos ? `${pos.left}px` : null}
  style:top={!mobile && pos ? `${pos.top}px` : null}
>
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <header
    class="ptz-modal-header"
    id="ptz-modal-handle"
    onpointerdown={startDrag}
    onpointermove={moveDrag}
    onpointerup={endDrag}
    onpointercancel={endDrag}
  >
    <h2 id="ptz-modal-title">{title}</h2>
    <button id="ptz-modal-close" class="ghost" aria-label={t("ptz.close")} onclick={hidePtzModal}>{@html icon("x")}</button>
  </header>
  <div class="ptz-modal-body" id="ptz-modal-body">
    {#if ptzState.cam}<PtzPanel cam={ptzState.cam} />{/if}
  </div>
</div>

<button
  id="ptz-fab"
  class="ptz-fab"
  hidden={!ptzState.fabVisible}
  type="button"
  aria-label={t("ptz.open")}
  title={t("ptz.open")}
  onclick={openPtzFromFab}
>{@html icon("move")} PTZ</button>
