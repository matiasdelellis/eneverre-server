<script>
  import { onMount } from "svelte";
  import { effectiveTheme, toggleTheme } from "../js/ui/theme.js";
  import { icon } from "../js/ui/icons.js";
  import { t } from "../js/i18n.js";

  let theme = $state(effectiveTheme());

  function sync() {
    theme = effectiveTheme();
  }

  onMount(() => {
    document.addEventListener("eneverre:themechange", sync);
    sync();
    return () => document.removeEventListener("eneverre:themechange", sync);
  });
</script>

<button
  id="theme-toggle"
  class="ghost icon-btn topbar-hide-sm"
  title={t("theme.toggle")}
  aria-label={t("theme.toggle")}
  onclick={toggleTheme}
>
  {@html icon(theme === "light" ? "moon" : "sun")}
</button>
