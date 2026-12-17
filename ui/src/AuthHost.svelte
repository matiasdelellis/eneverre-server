<script>
  import { appState } from "../js/state.svelte.js";
  import Login from "./Login.svelte";
  import ForcePassword from "./ForcePassword.svelte";

  let screen = $derived(appState.screen);

  // #app stays a static wrapper in index.html (its inner shell is Svelte);
  // keep its hidden state in step with the active screen so the boot overlay
  // is the only thing visible before app.js decides login vs app.
  $effect(() => {
    const app = document.getElementById("app");
    if (app) app.hidden = screen !== "app";
  });
</script>

{#if screen === "login"}
  <div id="login" class="screen">
    <Login />
  </div>
{:else if screen === "force-pw"}
  <div id="force-pw" class="screen">
    <ForcePassword />
  </div>
{/if}
