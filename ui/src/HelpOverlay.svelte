<script>
  import { helpState } from "../js/ui/help.svelte.js";
  import { closeHelp } from "../js/ui/help.js";
  import { trapFocus } from "../js/util/focus-trap.js";
  import { icon } from "../js/ui/icons.js";
  import { t } from "../js/i18n.js";

  function trap(node) {
    const release = trapFocus(node);
    return { destroy: release };
  }
</script>

{#if helpState.open}
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div
    id="help-overlay"
    class="help-overlay"
    role="dialog"
    aria-modal="true"
    aria-labelledby="help-title"
    tabindex="-1"
    use:trap
    onclick={(e) => { if (e.target === e.currentTarget) closeHelp(); }}
  >
    <div class="help-card">
      <header class="help-header">
        <h2 id="help-title">{t("help.title")}</h2>
        <button id="help-close" class="ghost" aria-label={t("help.close")} onclick={closeHelp}>{@html icon("x")}</button>
      </header>
      <div class="help-body">
        <section>
          <h3>{t("help.gestures")}</h3>
          <dl class="help-list">
            <div><dt>{t("help.gesture_tap")}</dt><dd>{t("help.gesture_tap_desc")}</dd></div>
            <div><dt>{t("help.gesture_drag")}</dt><dd>{t("help.gesture_drag_desc")}</dd></div>
            <div><dt>{t("help.gesture_pinch")}</dt><dd>{t("help.gesture_pinch_desc")}</dd></div>
          </dl>
        </section>
        <section>
          <h3>{t("help.playback")}</h3>
          <dl class="help-list">
            <div><dt><kbd>Space</kbd> / <kbd>k</kbd></dt><dd>{t("help.play_pause")}</dd></div>
            <div><dt><kbd>j</kbd></dt><dd>{t("help.prev_recording")}</dd></div>
            <div><dt><kbd>l</kbd></dt><dd>{t("help.next_recording")}</dd></div>
            <div><dt><kbd>←</kbd> <kbd>→</kbd></dt><dd>{t("help.seek")}</dd></div>
            <div><dt><kbd>p</kbd></dt><dd>{t("help.prev_event")}</dd></div>
            <div><dt><kbd>n</kbd></dt><dd>{t("help.next_event")}</dd></div>
            <div><dt><kbd>,</kbd> <kbd>.</kbd></dt><dd>{t("help.frame_step")}</dd></div>
            <div><dt><kbd>+</kbd></dt><dd>{t("help.zoom_out")}</dd></div>
            <div><dt><kbd>&minus;</kbd></dt><dd>{t("help.zoom_in")}</dd></div>
          </dl>
        </section>
        <section>
          <h3>{t("help.live_ptz")}</h3>
          <dl class="help-list">
            <div><dt><kbd>↑</kbd><kbd>↓</kbd><kbd>←</kbd><kbd>→</kbd></dt><dd>{t("help.pan_tilt")}</dd></div>
          </dl>
        </section>
        <section>
          <h3>{t("help.general")}</h3>
          <dl class="help-list">
            <div><dt><kbd>f</kbd></dt><dd>{t("help.fullscreen")}</dd></div>
            <div><dt><kbd>m</kbd></dt><dd>{t("help.mute")}</dd></div>
            <div><dt><kbd>?</kbd></dt><dd>{t("help.show_help")}</dd></div>
            <div><dt><kbd>Esc</kbd></dt><dd>{t("help.esc")}</dd></div>
          </dl>
        </section>
      </div>
    </div>
  </div>
{/if}
