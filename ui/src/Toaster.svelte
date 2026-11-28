<script>
  import { toasts } from "../js/ui/toast.svelte.js";
  import { icon } from "../js/ui/icons.js";
</script>

<div class="toast-container" aria-live="polite" role="status">
  {#each toasts as item (item.id)}
    <div class="toast toast-{item.type}" class:toast-show={item.shown}>
      <span class="toast-icon" aria-hidden="true">
        {@html icon(item.type === "success" ? "check" : item.type === "error" ? "x" : "info")}
      </span>
      <span class="toast-text">{item.message}</span>
    </div>
  {/each}
</div>
