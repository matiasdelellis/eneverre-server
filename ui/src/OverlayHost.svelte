<script>
  import { appState } from "../js/state.svelte.js";
  import { deviceAuthState } from "../js/views/device-auth.svelte.js";
  import UsersView from "./UsersView.svelte";
  import CamerasView from "./CamerasView.svelte";
  import StatusView from "./StatusView.svelte";
  import DeviceAuthView from "./DeviceAuthView.svelte";

  let overlay = $derived(appState.overlay);
  let deviceAuthVisible = $derived(deviceAuthState.visible);

  // The full-screen overlay covers #app visually; make the background chrome
  // inert too so Tab/AT can't reach controls underneath. #ptz-root lives
  // outside #app and needs the same treatment.
  $effect(() => {
    const blocked = !!(overlay || deviceAuthVisible);
    for (const id of ["app", "ptz-root"]) {
      const el = document.getElementById(id);
      if (el) el.inert = blocked;
    }
  });
</script>

{#if overlay === "account" || overlay === "users"}
  <section id="users-view" class="users-view">
    <UsersView />
  </section>
{:else if overlay === "cameras"}
  <section id="cameras-view" class="users-view">
    <CamerasView />
  </section>
{:else if overlay === "status"}
  <section id="status-view" class="users-view">
    <StatusView />
  </section>
{/if}

{#if deviceAuthVisible}
  <section id="device-auth-view" class="users-view">
    <DeviceAuthView />
  </section>
{/if}
