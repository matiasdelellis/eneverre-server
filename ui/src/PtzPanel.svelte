<script>
  import { api } from "../js/api.js";
  import { alertModal } from "../js/ui/dialog.js";
  import { icon } from "../js/ui/icons.js";
  import { t } from "../js/i18n.js";

  let { cam } = $props();
  const STEP_DEG = 10;

  async function move(path) {
    try {
      await api(path, { method: "POST" });
    } catch (err) {
      alertModal(t("ptz.error", { msg: err.message }), { title: t("ptz.error_title") });
    }
  }

  function dir(pan, tilt) {
    move(`/api/camera/${encodeURIComponent(cam.id)}/ptz/move?pan=${pan}&tilt=${tilt}`);
  }

  function home() {
    move(`/api/camera/${encodeURIComponent(cam.id)}/ptz/home`);
  }
</script>

<div class="ptz-panel">
  <div class="ptz-pad" role="group" aria-label={t("ptz.title")}>
    <span class="ptz-ring" aria-hidden="true"></span>
    <button class="ptz-dir up" title={t("ptz.up")} aria-label={t("ptz.up")} onclick={() => dir(0, -STEP_DEG)}>{@html icon("arrow-up")}</button>
    <button class="ptz-dir right" title={t("ptz.right")} aria-label={t("ptz.right")} onclick={() => dir(STEP_DEG, 0)}>{@html icon("arrow-right")}</button>
    <button class="ptz-dir down" title={t("ptz.down")} aria-label={t("ptz.down")} onclick={() => dir(0, STEP_DEG)}>{@html icon("arrow-down")}</button>
    <button class="ptz-dir left" title={t("ptz.left")} aria-label={t("ptz.left")} onclick={() => dir(-STEP_DEG, 0)}>{@html icon("arrow-left")}</button>
    <button class="ptz-home" title={t("ptz.home")} aria-label={t("ptz.home")} onclick={home}>{@html icon("home")}</button>
  </div>
  <p class="ptz-hint">{t("ptz.hint")}</p>
</div>
