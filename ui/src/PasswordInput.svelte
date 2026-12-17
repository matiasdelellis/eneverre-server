<script>
  import { onMount } from "svelte";
  import { t } from "../js/i18n.js";
  import { icon } from "../js/ui/icons.js";

  let { value = $bindable(""), focus = false, ...rest } = $props();
  let visible = $state(false);
  let inputEl = $state(null);
  let label = $derived(visible ? t("pw.hide") : t("pw.show"));

  onMount(() => {
    if (focus) inputEl?.focus();
  });

  function toggle() {
    visible = !visible;
    // Keep the caret/focus on the field after flipping the reveal button
    // from the keyboard so typing can continue immediately.
    inputEl?.focus({ preventScroll: true });
  }
</script>

<span class="pw-wrap">
  <input
    type={visible ? "text" : "password"}
    bind:value
    bind:this={inputEl}
    {...rest}
  />
  <button
    type="button"
    class="pw-toggle"
    aria-label={label}
    aria-pressed={visible ? "true" : "false"}
    title={label}
    onclick={toggle}
  >{@html icon(visible ? "eye-off" : "eye")}</button>
</span>
