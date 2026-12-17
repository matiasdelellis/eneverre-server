<script>
  import { tick } from "svelte";
  import { icon } from "../js/ui/icons.js";
  import { closeUserMenu, menuState } from "../js/ui/user-menu.svelte.js";
  import { getSupportedLangs, getLang, setLang, langName, t } from "../js/i18n.js";
  import { effectiveTheme, toggleTheme } from "../js/ui/theme.js";
  import { setOverlay } from "../js/state.js";
  import { openHelp } from "../js/ui/help.js";
  import { logout } from "../js/views/app-shell.js";

  let themeLabel = $state("");
  let menuEl = $state(null);
  let triggerEl = $state(null);
  let listEl = $state(null);

  function menuItems() {
    if (!listEl) return [];
    return [...listEl.querySelectorAll('[role="menuitem"], [role="menuitemradio"]')]
      .filter((el) => el.getClientRects().length > 0);
  }

  // The theme menu item duplicates the topbar button on small screens. Its
  // label depends on the effective theme, so refresh it whenever the menu
  // opens (and let the effect track the language for t()).
  $effect(() => {
    if (!menuState.open) return;
    themeLabel = effectiveTheme() === "light" ? t("menu.theme_dark") : t("menu.theme_light");
  });

  function toggle() {
    if (menuState.open) {
      closeUserMenu();
      triggerEl?.focus();
      return;
    }
    menuState.open = true;
    // Move focus into the menu so arrow keys / Enter work immediately.
    tick().then(() => menuItems()[0]?.focus());
  }

  function chooseLang(code) {
    setLang(code);
    closeUserMenu();
  }

  function chooseTheme() {
    toggleTheme();
    closeUserMenu();
  }

  function chooseOverlay(name) {
    closeUserMenu();
    setOverlay(name);
  }

  function chooseHelp() {
    closeUserMenu();
    openHelp();
  }

  function doLogout() {
    closeUserMenu();
    logout(false);
  }

  function onWindowClick(e) {
    if (!menuState.open) return;
    if (menuEl && !menuEl.contains(e.target)) closeUserMenu();
  }

  function onKeydown(e) {
    if (e.key !== "Escape" || !menuState.open || e.defaultPrevented) return;
    closeUserMenu();
    triggerEl?.focus();
  }

  function onMenuKeydown(e) {
    if (!menuState.open) return;
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      closeUserMenu();
      triggerEl?.focus();
      return;
    }
    if (e.key === "Tab") {
      closeUserMenu();
      return;
    }
    if (!["ArrowDown", "ArrowUp", "Home", "End"].includes(e.key)) return;
    const items = menuItems();
    if (!items.length) return;
    e.preventDefault();
    const idx = items.indexOf(document.activeElement);
    let next = 0;
    if (e.key === "End") next = items.length - 1;
    else if (e.key === "ArrowDown") next = (idx + 1 + items.length) % items.length;
    else if (e.key === "ArrowUp") next = (idx - 1 + items.length) % items.length;
    items[next].focus();
  }
</script>

<svelte:window onclick={onWindowClick} onkeydown={onKeydown} />

<div
  class="user-menu"
  id="user-menu"
  hidden={!menuState.user}
  bind:this={menuEl}
>
  <button
    id="user-menu-trigger"
    class="ghost user-menu-trigger"
    aria-haspopup="menu"
    aria-expanded={menuState.open}
    aria-controls="user-menu-list"
    aria-labelledby="user-menu-name"
    bind:this={triggerEl}
    onclick={toggle}
    onkeydown={onMenuKeydown}
  >
    {@html icon("user")}
    <span class="user-menu-name" id="user-menu-name">{menuState.user?.displayName || menuState.user?.username || ""}</span>
    <span class="user-menu-caret" aria-hidden="true" data-icon="chevron-down"></span>
  </button>
  <ul
    id="user-menu-list"
    class="user-menu-list"
    role="menu"
    hidden={!menuState.open}
    bind:this={listEl}
    onkeydown={onMenuKeydown}
  >
    <li role="none">
      <button id="account-btn" class="user-menu-item" role="menuitem" onclick={() => chooseOverlay("account")}>{t("menu.account")}</button>
    </li>
    <li role="none">
      <button id="users-btn" class="user-menu-item" role="menuitem" hidden={!menuState.user?.is_admin} onclick={() => chooseOverlay("users")}>{t("menu.manage_users")}</button>
    </li>
    <li role="none">
      <button id="cameras-btn" class="user-menu-item" role="menuitem" hidden={!menuState.user?.is_admin} onclick={() => chooseOverlay("cameras")}>{t("menu.manage_cameras")}</button>
    </li>
    <li role="none">
      <button id="status-btn" class="user-menu-item" role="menuitem" hidden={!menuState.user?.is_admin} onclick={() => chooseOverlay("status")}>{t("menu.server_status")}</button>
    </li>
    <li role="none" class="user-menu-item-sm" hidden>
      <button id="theme-toggle-menu" class="user-menu-item" role="menuitem" onclick={chooseTheme}>
        {themeLabel || t("menu.theme")}
      </button>
    </li>
    <!-- The overlay was reachable only by pressing "?", i.e. not at all on a phone. -->
    <li role="none">
      <button id="help-btn" class="user-menu-item" role="menuitem" onclick={chooseHelp}>{t("menu.help")}</button>
    </li>
    <li role="none" class="user-menu-separator"></li>
    <li class="user-menu-heading" id="user-menu-lang-heading" aria-hidden="true">{t("menu.language")}</li>
    {#each getSupportedLangs() as code (code)}
      <li role="none">
        <button
          type="button"
          class="user-menu-item"
          role="menuitemradio"
          data-lang={code}
          aria-checked={getLang() === code}
          onclick={() => chooseLang(code)}
        >{langName(code)}</button>
      </li>
    {/each}
    <li role="none" class="user-menu-separator"></li>
    <li role="none">
      <button id="logout" class="user-menu-item" role="menuitem" onclick={doLogout}>{t("menu.logout")}</button>
    </li>
  </ul>
</div>
