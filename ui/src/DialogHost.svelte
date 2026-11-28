<script>
  import { tick } from "svelte";
  import { dialogState, closeDialog } from "../js/ui/dialog.svelte.js";
  import { trapFocus } from "../js/util/focus-trap.js";
  import { t } from "../js/i18n.js";

  let inputEl = $state(null);
  let input2El = $state(null);
  let okBtn = $state(null);

  function trap(node) {
    const release = trapFocus(node);
    return { destroy: release };
  }

  $effect(() => {
    if (!dialogState.open) return;
    tick().then(() => {
      if (dialogState.kind === "prompt") {
        inputEl?.focus();
        inputEl?.select();
      } else {
        okBtn?.focus();
      }
    });
  });

  function onOk() {
    if (dialogState.kind === "prompt") {
      const value = dialogState.inputValue;
      if (dialogState.mustMatch !== undefined && value !== dialogState.mustMatch) {
        dialogState.error = t("dlg.must_match", { value: dialogState.mustMatch });
        inputEl?.focus();
        inputEl?.select();
        return;
      }
      if (dialogState.hasSecond) {
        closeDialog({ first: value, second: dialogState.input2Value });
      } else {
        closeDialog(value);
      }
      return;
    }
    closeDialog(true);
  }

  function onInputKeydown(e) {
    if (e.key === "Enter") {
      e.preventDefault();
      onOk();
    }
  }

  function onWindowKeydown(e) {
    if (!dialogState.open || e.key !== "Escape") return;
    e.preventDefault();
    closeDialog(null);
  }
</script>

<svelte:window onkeydown={onWindowKeydown} />

{#if dialogState.open}
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div
    id="dlg-modal"
    class="dlg-modal"
    role="dialog"
    aria-modal="true"
    aria-labelledby="dlg-title"
    tabindex="-1"
    onclick={(e) => {
      if (e.target === e.currentTarget && dialogState.dismissOnBackdrop) closeDialog(null);
    }}
  >
    <div class="dlg-card" use:trap>
      <h2 id="dlg-title" class="dlg-title">{dialogState.title}</h2>
      <p id="dlg-body" class="dlg-body">{dialogState.body}</p>

      {#if dialogState.kind === "prompt"}
        <label id="dlg-input-wrap" class="dlg-input-wrap">
          <span id="dlg-input-label">{dialogState.inputLabel}</span>
          <input
            id="dlg-input"
            type="text"
            autocomplete="off"
            bind:this={inputEl}
            bind:value={dialogState.inputValue}
            onkeydown={onInputKeydown}
          />
        </label>
        {#if dialogState.hasSecond}
          <label id="dlg-input2-wrap" class="dlg-input-wrap">
            <span id="dlg-input2-label">{dialogState.input2Label}</span>
            <input
              id="dlg-input2"
              type="text"
              autocomplete="off"
              bind:this={input2El}
              bind:value={dialogState.input2Value}
              onkeydown={onInputKeydown}
            />
          </label>
        {/if}
      {/if}

      {#if dialogState.error}
        <p id="dlg-error" class="dlg-error" role="alert">{dialogState.error}</p>
      {/if}

      <div class="dlg-actions">
        <button type="button" id="dlg-cancel" class="ghost" onclick={() => closeDialog(null)}>
          {dialogState.cancelLabel || t("dlg.cancel")}
        </button>
        <button type="button" id="dlg-ok" class="primary" bind:this={okBtn} onclick={onOk}>
          {dialogState.okLabel || t("dlg.ok")}
        </button>
      </div>
    </div>
  </div>
{/if}
