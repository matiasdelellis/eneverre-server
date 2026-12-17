<script>
  import { tick } from "svelte";
  import { schedulesState } from "../js/views/schedules.svelte.js";
  import {
    DAY_KEYS,
    closeSchedules,
    deleteEditingSchedule,
    openEditor,
    saveSchedule,
    showList,
  } from "../js/views/schedules.js";
  import { t } from "../js/i18n.js";
  import { trapFocus } from "../js/util/focus-trap.js";

  function trap(node) {
    const release = trapFocus(node);
    return { destroy: release };
  }

  let id = $state("");
  let name = $state("");
  let days = $state(Object.fromEntries(DAY_KEYS.map((k) => [k, ""])));
  let busy = $state(false);
  let idInput = $state(null);
  let nameInput = $state(null);

  let list = $derived(schedulesState.list || []);
  let editing = $derived(schedulesState.editingId !== null);

  // Repopulate the form when the controller switches into create/edit mode.
  // The local fields stay unmanaged by the store so the list refreshes do not
  // clobber what the operator is typing.
  let seenEditing;
  $effect(() => {
    const editingId = schedulesState.editingId;
    if (editingId === seenEditing) return;
    seenEditing = editingId;
    if (editingId === null) return;
    const s = editingId ? schedulesState.list.find((x) => x.id === editingId) : null;
    id = s?.id || "";
    name = s?.name || "";
    for (const k of DAY_KEYS) {
      days[k] = ((s?.days && s.days[k]) || []).join(", ");
    }
    tick().then(() => {
      (editingId ? nameInput : idInput)?.focus();
    });
  });

  function summarize(s) {
    const parts = [];
    for (const k of DAY_KEYS) {
      const w = (s.days && s.days[k]) || [];
      if (w.length) parts.push(`${t("day." + k).slice(0, 3)} ${w.join(", ")}`);
    }
    return parts.length ? parts.join(" · ") : t("schedules.summary_off");
  }

  function onRowKeydown(e, s) {
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      openEditor(s);
    }
  }

  async function save(e) {
    e.preventDefault();
    if (busy) return;
    busy = true;
    const body = { id: id.trim(), name: name.trim(), days: {} };
    for (const k of DAY_KEYS) {
      const windows = (days[k] || "").split(",").map((x) => x.trim()).filter(Boolean);
      if (windows.length) body.days[k] = windows;
    }
    await saveSchedule(body);
    busy = false;
  }

  async function remove() {
    if (busy) return;
    busy = true;
    await deleteEditingSchedule();
    busy = false;
  }
</script>

{#if schedulesState.open}
<!-- svelte-ignore a11y_click_events_have_key_events -->
<div
  id="schedules-modal"
  class="user-edit-modal"
  role="dialog"
  aria-modal="true"
  aria-labelledby="schedules-title"
  tabindex="-1"
  onclick={(e) => { if (e.target === e.currentTarget) closeSchedules(); }}
  onkeydown={(e) => {
    if (e.key !== "Escape") return;
    e.preventDefault();
    e.stopPropagation();
    closeSchedules();
  }}
>
<div class="user-edit-card sched-card" use:trap>
  <h2 id="schedules-title">{t("schedules.title")}</h2>

  {#if !editing}
    <div id="schedules-list-view">
      <p class="muted small">{t("schedules.intro")}</p>
      <div id="schedules-list" class="sched-list">
        {#each list as s (s.id)}
          <div
            class="sched-row"
            data-id={s.id}
            role="button"
            tabindex="0"
            onclick={() => openEditor(s)}
            onkeydown={(e) => onRowKeydown(e, s)}
          >
            <div class="sched-row-main">
              <div class="sched-row-name">{s.name || s.id}</div>
              <div class="muted sched-row-sum">{summarize(s)}</div>
            </div>
            <span class="sched-row-edit">{t("cameras.edit")}</span>
          </div>
        {:else}
          <div class="muted sched-empty">{t("schedules.empty")}</div>
        {/each}
      </div>
      {#if schedulesState.listStatus}
        <p id="schedules-status" class={schedulesState.listKind === "ok" ? "ok" : "error"} role="alert">
          {schedulesState.listStatus}
        </p>
      {/if}
      <div class="user-edit-actions">
        <button type="button" id="schedules-close" class="ghost" onclick={closeSchedules}>{t("schedules.close")}</button>
        <span class="grow"></span>
        <button type="button" id="schedule-new" class="primary" onclick={() => openEditor(null)}>{t("schedules.add")}</button>
      </div>
    </div>
  {:else}
    <form id="schedule-form" class="users-form" autocomplete="off" onsubmit={save}>
      <label>
        <span class="label-line"><span>{t("schedules.id")}</span><span class="req">*</span></span>
        <input
          name="id"
          bind:this={idInput}
          bind:value={id}
          readonly={!!schedulesState.editingId}
          class:readonly={!!schedulesState.editingId}
          required
          pattern={"[A-Za-z0-9][A-Za-z0-9_\\-]{0,63}"}
          placeholder={t("schedules.id_placeholder")}
        />
        <small class="muted">{t("schedules.id_hint")}</small>
      </label>
      <label>
        <span>{t("schedules.name")}</span>
        <input name="name" bind:this={nameInput} bind:value={name} placeholder={t("schedules.name_placeholder")} />
      </label>
      <small class="muted">{t("schedules.days_hint")}</small>
      <div class="sched-days" id="sched-days">
        {#each DAY_KEYS as k (k)}
          <label class="sched-day">
            <span class="sched-day-name">{t("day." + k)}</span>
            <input
              name={`day-${k}`}
              data-day={k}
              bind:value={days[k]}
              placeholder={t("schedules.day_placeholder")}
            />
          </label>
        {/each}
      </div>
      {#if schedulesState.formStatus}
        <p id="schedule-status" class={schedulesState.formKind === "ok" ? "ok" : "error"} role="alert">
          {schedulesState.formStatus}
        </p>
      {/if}
      <div class="user-edit-actions">
        {#if schedulesState.editingId}
          <button type="button" id="schedule-delete" class="danger" disabled={busy} onclick={remove}>{t("schedules.delete")}</button>
        {/if}
        <span class="grow"></span>
        <button type="button" id="schedule-cancel" class="ghost" onclick={showList}>{t("schedules.cancel")}</button>
        <button type="submit" id="schedule-save" class="primary" disabled={busy}>{t("schedules.save")}</button>
      </div>
    </form>
  {/if}
</div>
</div>
{/if}
