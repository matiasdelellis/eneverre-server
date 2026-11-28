<script>
  import { icon } from "../js/ui/icons.js";

  let { on = false, warn = false, label = "" } = $props();
</script>

<span
  class="status-dot {warn ? 'status-dot-warn' : on ? 'status-dot-on' : 'status-dot-off'}"
  role="img"
  aria-label={label}
  title={warn ? label : undefined}
>{@html icon("circle-dot")}</span>
