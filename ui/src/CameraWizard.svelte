<script>
  import { tick } from "svelte";
  import { camerasState } from "../js/views/cameras.svelte.js";
  import { closeCameraWizard, saveCamera } from "../js/views/cameras.js";
  import { fetchSchedules, fetchStatus, probeCamera, probeThingino } from "../js/api.js";
  import { openSchedules } from "../js/views/schedules.js";
  import { t } from "../js/i18n.js";
  import { trapFocus } from "../js/util/focus-trap.js";

  function trap(node) {
    const release = trapFocus(node);
    return { destroy: release };
  }

  const LAST_STEP = 5;
  const CALIB_DEFAULTS = { pan_steps: 2130, pan_degrees: 360, tilt_steps: 1600, tilt_degrees: 180, fov_h: 113 };

  function emptyFields() {
    return {
      name: "", location: "", comment: "", enabled: true,
      source: "", transport: "", backchannel: "", snapshot_url: "",
      mse: true, relay: true, privacy: true, record: true, playback: true,
      schedule_id: "", width: "", height: "",
      thingino_url: "", thingino_api_key: "", ptz: false,
      home_x: "", home_y: "", privacy_x: "", privacy_y: "",
      pan_steps: "", pan_degrees: "", tilt_steps: "", tilt_degrees: "", fov_h: "",
    };
  }

  let fields = $state(emptyFields());
  let step = $state(1);
  let status = $state("");
  let statusKind = $state("error");
  let busy = $state(false);
  let probeBusy = $state(false);
  let probeResult = $state("");
  let probeKind = $state("muted");
  let thinginoBusy = $state(false);
  let thinginoResult = $state("");
  let thinginoKind = $state("muted");
  let advancedOpen = $state(false);
  let schedulesList = $state([]);
  let recordingEnabled = $state(null);
  let playbackTouched = $state(false);
  let nameInput = $state(null);

  let editingId = $derived(camerasState.wizard.editingId);
  let sinksDisabled = $derived(!fields.enabled);
  let recordDisabled = $derived(sinksDisabled || recordingEnabled === false);

  let seenKey = 0;
  $effect(() => {
    const w = camerasState.wizard;
    if (!w.open || w.key === seenKey) return;
    seenKey = w.key;
    init(w.config);
  });

  function fromConfig(config) {
    const f = emptyFields();
    if (!config) return f;
    f.name = config.name || "";
    f.location = config.location || "";
    f.comment = config.comment || "";
    f.enabled = config.enabled !== false;
    f.source = config.source || "";
    f.transport = config.transport || "";
    f.backchannel = config.backchannel || "";
    f.snapshot_url = config.snapshot_url || "";
    f.mse = !!config.mse;
    f.relay = !!config.relay;
    f.privacy = !!config.privacy;
    f.record = !!config.record;
    f.playback = !!config.playback;
    f.schedule_id = config.schedule_id || "";
    f.width = config.width == null ? "" : String(config.width);
    f.height = config.height == null ? "" : String(config.height);
    f.thingino_url = config.thingino_url || "";
    f.thingino_api_key = config.thingino_api_key || "";
    f.ptz = !!config.ptz;
    for (const k of ["home_x", "home_y", "privacy_x", "privacy_y"]) {
      f[k] = config[k] == null || config[k] < 0 ? "" : String(config[k]);
    }
    for (const [k, def] of Object.entries(CALIB_DEFAULTS)) {
      f[k] = config[k] == null || String(config[k]) === String(def) ? "" : String(config[k]);
    }
    return f;
  }

  async function init(config) {
    fields = fromConfig(config);
    step = 1;
    status = "";
    busy = false;
    predictReset();
    playbackTouched = false;
    await Promise.all([loadSchedules(), refreshRecordingState()]);
    applyRecordingState();
    tick().then(() => nameInput?.focus());
  }

  function predictReset() {
    probeBusy = false;
    probeResult = "";
    probeKind = "muted";
    thinginoBusy = false;
    thinginoResult = "";
    thinginoKind = "muted";
    advancedOpen = false;
  }

  async function loadSchedules() {
    try {
      const list = await fetchSchedules();
      schedulesList = Array.isArray(list) ? list : [];
    } catch {
      schedulesList = [];
    }
    if (fields.schedule_id && !schedulesList.some((s) => s.id === fields.schedule_id)) {
      fields.schedule_id = "";
    }
  }

  async function refreshRecordingState() {
    try {
      const s = await fetchStatus();
      recordingEnabled = !!s.recording_enabled;
    } catch {
      recordingEnabled = true;
    }
    applyRecordingState();
  }

  function applyRecordingState() {
    if (recordingEnabled === false) fields.record = false;
    syncPlayback();
  }

  function syncPlayback() {
    if (editingId || playbackTouched) return;
    fields.playback = fields.record;
  }

  function onEnabledChange(e) {
    fields.enabled = e.currentTarget.checked;
    applyRecordingState();
  }

  function onRecordChange(e) {
    fields.record = e.currentTarget.checked;
    syncPlayback();
  }

  function onPlaybackChange(e) {
    playbackTouched = true;
    fields.playback = e.currentTarget.checked;
  }

  function showStep(n) {
    step = n;
  }

  function validateStep(n) {
    if (n === 1 && !fields.name.trim()) return t("cameras.name_required");
    if (n === 2 && !fields.source.trim()) return t("cameras.source_required");
    return "";
  }

  function next() {
    const err = validateStep(step);
    if (err) { status = err; statusKind = "error"; return; }
    status = "";
    showStep(Math.min(step + 1, LAST_STEP));
  }

  function back() {
    status = "";
    showStep(Math.max(step - 1, 1));
  }

  function goToStep(n) {
    if (n === step) return;
    if (editingId || n < step) {
      status = "";
      showStep(n);
      return;
    }
    for (let s = step; s < n; s++) {
      const err = validateStep(s);
      if (err) { status = err; statusKind = "error"; showStep(s); return; }
    }
    status = "";
    showStep(n);
  }

  function collect() {
    const trim = (v) => String(v || "").trim();
    const num = (v) => {
      const s = String(v ?? "").trim();
      return s === "" ? undefined : Number(s);
    };
    const body = {
      name: trim(fields.name),
      location: trim(fields.location),
      comment: trim(fields.comment),
      source: trim(fields.source),
      transport: fields.transport,
      backchannel: trim(fields.backchannel),
      snapshot_url: trim(fields.snapshot_url),
      schedule_id: fields.schedule_id,
      record: fields.record,
      mse: fields.mse,
      relay: fields.relay,
      privacy: fields.privacy,
      playback: fields.playback,
      enabled: fields.enabled,
      ptz: fields.ptz,
      thingino_url: trim(fields.thingino_url),
      thingino_api_key: trim(fields.thingino_api_key),
    };
    const w = num(fields.width), h = num(fields.height);
    if (w !== undefined) body.width = w;
    if (h !== undefined) body.height = h;
    for (const k of ["home_x", "home_y", "privacy_x", "privacy_y", "pan_steps", "pan_degrees", "tilt_steps", "tilt_degrees", "fov_h"]) {
      const v = num(fields[k]);
      if (v !== undefined) body[k] = v;
    }
    return body;
  }

  function maskSource(url) {
    return String(url || "").replace(/(rtsp:\/\/[^:/@]+:)[^@/]*(@)/i, "$1••••$2");
  }

  function scheduleLabel() {
    const s = schedulesList.find((x) => x.id === fields.schedule_id);
    return s ? (s.name || s.id) : t("wizard.schedule_always");
  }

  let reviewRows = $derived.by(() => {
    if (step !== LAST_STEP) return [];
    const b = collect();
    return [
      [t("cameras.review_name"), b.name || "—"],
      [t("cameras.review_location"), b.location || "—"],
      [t("cameras.review_enabled"), fields.enabled ? t("cameras.yes") : t("cameras.no")],
      [t("cameras.review_source"), maskSource(b.source)],
      [t("cameras.review_transport"), b.transport || t("cameras.transport_auto")],
      [t("cameras.review_sinks"), [b.record && t("cameras.sink_record"), b.mse && t("cameras.sink_mse"), b.relay && t("cameras.sink_relay")].filter(Boolean).join(", ") || t("cameras.sink_none")],
      [t("wizard.schedule"), scheduleLabel()],
      [t("cameras.review_resolution"), b.width && b.height ? `${b.width}×${b.height}` : t("cameras.resolution_default")],
      [t("cameras.review_privacy"), b.privacy ? t("cameras.yes") : t("cameras.no")],
      [t("cameras.review_talk"), b.backchannel ? t("cameras.yes") : t("cameras.no")],
      [t("cameras.review_snapshot"), b.snapshot_url ? t("cameras.yes") : t("cameras.no")],
      [t("cameras.review_thingino"), b.thingino_url ? `${b.thingino_url}${b.ptz ? " (PTZ)" : ""}` : t("cameras.no")],
    ];
  });

  async function runProbe() {
    const source = fields.source.trim();
    const transport = fields.transport;
    if (!source) {
      probeKind = "error";
      probeResult = t("cameras.probe_empty");
      return;
    }
    probeBusy = true;
    probeKind = "muted";
    probeResult = t("cameras.probe_testing");
    try {
      const r = await probeCamera(source, transport);
      if (!r.ok) {
        probeKind = "error";
        probeResult = t("cameras.probe_failed", { error: r.error || t("cameras.probe_unreachable") });
        return;
      }
      probeKind = "ok";
      const codecs = (r.codecs || []).join(", ") || t("cameras.probe_no_codecs");
      const dims = r.width && r.height ? ` · ${r.width}×${r.height}` : "";
      const bc = r.backchannel && r.backchannel.supported;
      const talk = bc
        ? ` · ${t("cameras.probe_talk", { codecs: (r.backchannel.codecs || []).join(" + ") })}`
        : ` · ${t("cameras.probe_talk_none")}`;
      probeResult = t("cameras.probe_connected", { codecs, dims, talk });
      if (r.width && !fields.width) fields.width = String(r.width);
      if (r.height && !fields.height) fields.height = String(r.height);
      if (bc && !fields.backchannel) {
        fields.backchannel = source;
        advancedOpen = true;
      }
    } catch (err) {
      probeKind = "error";
      probeResult = t("cameras.probe_error", { msg: err.message || err });
    } finally {
      probeBusy = false;
    }
  }

  async function runThinginoProbe() {
    const url = fields.thingino_url.trim();
    const apiKey = fields.thingino_api_key.trim();
    if (!url || !apiKey) {
      thinginoKind = "error";
      thinginoResult = t("cameras.probe_thingino_empty");
      return;
    }
    thinginoBusy = true;
    thinginoKind = "muted";
    thinginoResult = t("cameras.probe_testing");
    try {
      const r = await probeThingino(url, apiKey);
      if (!r.ok) {
        thinginoKind = "error";
        thinginoResult = t("cameras.probe_failed", { error: r.error || t("cameras.probe_unreachable") });
        return;
      }
      thinginoKind = "ok";
      thinginoResult = t(r.ptz ? "cameras.probe_thingino_ptz" : "cameras.probe_thingino_connected");
      if (r.ptz) {
        fields.ptz = true;
        for (const k of ["pan_steps", "pan_degrees", "tilt_steps", "tilt_degrees", "home_x", "home_y", "privacy_x", "privacy_y"]) {
          if (r[k] != null && !fields[k]) fields[k] = String(r[k]);
        }
      }
    } catch (err) {
      thinginoKind = "error";
      thinginoResult = t("cameras.probe_error", { msg: err.message || err });
    } finally {
      thinginoBusy = false;
    }
  }

  function manageSchedules() {
    const selected = fields.schedule_id;
    openSchedules({
      onClosed: async () => {
        await loadSchedules();
        if (selected) fields.schedule_id = selected;
      },
    });
  }

  async function submit(e) {
    e.preventDefault();
    if (busy) return;
    busy = true;
    status = "";
    try {
      await saveCamera(collect());
    } catch (err) {
      status = err.message || String(err);
      statusKind = "error";
    } finally {
      busy = false;
    }
  }
</script>

{#if camerasState.wizard.open}
<!-- svelte-ignore a11y_click_events_have_key_events -->
<div
  id="cam-wizard-modal"
  class="user-edit-modal cam-wizard-modal"
  role="dialog"
  aria-modal="true"
  aria-labelledby="cam-wizard-title"
  tabindex="-1"
  onclick={(e) => { if (e.target === e.currentTarget) closeCameraWizard(); }}
  onkeydown={(e) => {
    if (e.key !== "Escape") return;
    e.preventDefault();
    e.stopPropagation();
    closeCameraWizard();
  }}
>
<div class="user-edit-card cam-wizard-card" use:trap>
  <h2 id="cam-wizard-title">{editingId ? t("cameras.edit_title") : t("cameras.add_title")}</h2>

  <ol class="cam-wizard-steps" id="cam-wizard-steps">
    {#each [["1", "wizard.step_basics"], ["2", "wizard.step_connections"], ["3", "wizard.step_options"], ["4", "wizard.step_thingino"], ["5", "wizard.step_review"]] as [num, key] (num)}
      {@const n = Number(num)}
      <!-- svelte-ignore a11y_no_noninteractive_element_to_interactive_role -->
      <li
        data-step={n}
        role="button"
        tabindex="0"
        class:active={step === n}
        class:done={step > n}
        onclick={() => goToStep(n)}
        onkeydown={(e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); goToStep(n); } }}
      >{t(key)}</li>
    {/each}
  </ol>

  <form id="cam-wizard-form" class="users-form" autocomplete="off" onsubmit={submit}>
    {#if step === 1}
      <div class="cam-step" data-step="1">
        <label><span class="label-line"><span>{t("wizard.name")}</span><span class="req">*</span></span>
          <input name="name" bind:this={nameInput} bind:value={fields.name} placeholder={t("wizard.name_placeholder")} />
        </label>
        <label><span>{t("wizard.location")}</span>
          <input name="location" bind:value={fields.location} placeholder={t("wizard.location_placeholder")} />
        </label>
        <label><span>{t("wizard.comment")}</span>
          <input name="comment" bind:value={fields.comment} placeholder={t("wizard.comment_placeholder")} />
        </label>
        <label class="switch"><input type="checkbox" name="enabled" checked={fields.enabled} onchange={onEnabledChange} /><span class="switch-track" aria-hidden="true"></span><span class="switch-text">{t("wizard.enabled")}</span></label>
        {#if !fields.enabled}<p class="muted small" id="cam-disabled-hint">{t("wizard.enabled_hint")}</p>{/if}
      </div>
    {:else if step === 2}
      <div class="cam-step" data-step="2">
        <label><span class="label-line"><span>{t("wizard.source_url")}</span><span class="req">*</span></span>
          <input name="source" bind:value={fields.source} placeholder={t("wizard.source_placeholder")} />
          <small class="muted">{t("wizard.source_hint")}</small>
        </label>
        <label><span>{t("wizard.transport")}</span>
          <select name="transport" bind:value={fields.transport}>
            <option value="">{t("wizard.transport_auto")}</option>
            <option value="tcp">{t("wizard.transport_tcp")}</option>
            <option value="udp">{t("wizard.transport_udp")}</option>
          </select>
        </label>
        <div class="cam-probe">
          <button type="button" id="cam-probe-btn" class="ghost" disabled={probeBusy} onclick={runProbe}>{t("wizard.test")}</button>
          <span id="cam-probe-result" class="cam-probe-result {probeKind}">{probeResult}</span>
        </div>
        <details class="cam-advanced" bind:open={advancedOpen}>
          <summary>{t("wizard.advanced_backchannel")}</summary>
          <label><span>{t("wizard.backchannel")}</span>
            <input name="backchannel" bind:value={fields.backchannel} placeholder={t("wizard.backchannel_placeholder")} />
            <small class="muted">{t("wizard.backchannel_hint")}</small>
          </label>
        </details>
        <label><span>{t("wizard.snapshot_url")}</span>
          <input name="snapshot_url" bind:value={fields.snapshot_url} placeholder={t("wizard.snapshot_url_placeholder")} />
          <small class="muted">{t("wizard.snapshot_url_hint")}</small>
        </label>
      </div>
    {:else if step === 3}
      <div class="cam-step" data-step="3">
        <label class="switch"><input type="checkbox" name="mse" checked={fields.mse} disabled={sinksDisabled} onchange={(e) => (fields.mse = e.currentTarget.checked)} /><span class="switch-track" aria-hidden="true"></span><span class="switch-text">{t("wizard.mse")}</span></label>
        <label class="switch"><input type="checkbox" name="relay" checked={fields.relay} disabled={sinksDisabled} onchange={(e) => (fields.relay = e.currentTarget.checked)} /><span class="switch-track" aria-hidden="true"></span><span class="switch-text">{t("wizard.relay")}</span></label>
        <label class="switch"><input type="checkbox" name="privacy" checked={fields.privacy} disabled={sinksDisabled} onchange={(e) => (fields.privacy = e.currentTarget.checked)} /><span class="switch-track" aria-hidden="true"></span><span class="switch-text">{t("wizard.privacy_toggle")}</span></label>
        {#if recordingEnabled === false}<p class="muted small" id="cam-record-disabled">{t("wizard.record_disabled_msg")}</p>{/if}
        <label class="switch"><input type="checkbox" name="record" checked={fields.record} disabled={recordDisabled} onchange={onRecordChange} /><span class="switch-track" aria-hidden="true"></span><span class="switch-text">{t("wizard.record")}</span></label>
        <label class="switch"><input type="checkbox" name="playback" checked={fields.playback} disabled={sinksDisabled} onchange={onPlaybackChange} /><span class="switch-track" aria-hidden="true"></span><span class="switch-text">{t("wizard.playback")}</span></label>
        <label><span>{t("wizard.schedule")}</span>
          <select name="schedule_id" bind:value={fields.schedule_id}>
            <option value="">{t("wizard.schedule_always")}</option>
            {#each schedulesList as s (s.id)}
              <option value={s.id}>{s.name || s.id}</option>
            {/each}
          </select>
          <small class="muted">{t("wizard.schedule_hint")}</small>
          <button type="button" id="cam-manage-schedules" class="linkish" onclick={manageSchedules}>{t("wizard.manage_schedules")}</button>
        </label>
        <div class="cam-row-2">
          <label><span>{t("wizard.width")}</span><input name="width" type="number" min="0" bind:value={fields.width} placeholder={t("wizard.width_placeholder")} /></label>
          <label><span>{t("wizard.height")}</span><input name="height" type="number" min="0" bind:value={fields.height} placeholder={t("wizard.height_placeholder")} /></label>
        </div>
      </div>
    {:else if step === 4}
      <div class="cam-step" data-step="4">
        <p class="muted">{@html t("wizard.thingino_intro")}</p>
        <label><span>{t("wizard.thingino_url")}</span>
          <input name="thingino_url" bind:value={fields.thingino_url} placeholder={t("wizard.thingino_url_placeholder")} />
        </label>
        <label><span>{t("wizard.thingino_api_key")}</span>
          <input name="thingino_api_key" bind:value={fields.thingino_api_key} placeholder={t("wizard.api_key_placeholder")} />
        </label>
        <div class="cam-probe">
          <button type="button" id="cam-thingino-probe-btn" class="ghost" disabled={thinginoBusy} onclick={runThinginoProbe}>{t("wizard.test")}</button>
          <span id="cam-thingino-probe-result" class="cam-probe-result {thinginoKind}">{thinginoResult}</span>
        </div>
        <label class="switch"><input type="checkbox" name="ptz" bind:checked={fields.ptz} /><span class="switch-track" aria-hidden="true"></span><span class="switch-text">{t("wizard.ptz")}</span></label>
        <div class="cam-row-2">
          <label><span>{t("wizard.home_x")}</span><input name="home_x" type="number" step="any" bind:value={fields.home_x} placeholder="unset" /></label>
          <label><span>{t("wizard.home_y")}</span><input name="home_y" type="number" step="any" bind:value={fields.home_y} placeholder="unset" /></label>
        </div>
        <div class="cam-row-2">
          <label><span>{t("wizard.privacy_x")}</span><input name="privacy_x" type="number" step="any" bind:value={fields.privacy_x} placeholder="unset" /></label>
          <label><span>{t("wizard.privacy_y")}</span><input name="privacy_y" type="number" step="any" bind:value={fields.privacy_y} placeholder="unset" /></label>
        </div>
        <details class="cam-advanced">
          <summary>{t("wizard.ptz_calibration")}</summary>
          <p class="muted small">{t("wizard.ptz_calibration_hint")}</p>
          <div class="cam-row-2">
            <label><span>{t("wizard.pan_steps")}</span><input name="pan_steps" type="number" step="any" bind:value={fields.pan_steps} placeholder="2130" /></label>
            <label><span>{t("wizard.pan_degrees")}</span><input name="pan_degrees" type="number" step="any" bind:value={fields.pan_degrees} placeholder="360" /></label>
          </div>
          <div class="cam-row-2">
            <label><span>{t("wizard.tilt_steps")}</span><input name="tilt_steps" type="number" step="any" bind:value={fields.tilt_steps} placeholder="1600" /></label>
            <label><span>{t("wizard.tilt_degrees")}</span><input name="tilt_degrees" type="number" step="any" bind:value={fields.tilt_degrees} placeholder="180" /></label>
          </div>
          <div class="cam-row-2">
            <label><span>{t("wizard.fov_h")}</span><input name="fov_h" type="number" step="any" bind:value={fields.fov_h} placeholder="113" /></label>
          </div>
        </details>
      </div>
    {:else}
      <div class="cam-step" data-step="5">
        <p class="muted">{t("wizard.review_intro")}</p>
        <dl class="cam-review" id="cam-review">
          {#each reviewRows as [k, v] (k)}
            <div><dt>{k}</dt><dd>{v}</dd></div>
          {/each}
        </dl>
      </div>
    {/if}

    {#if status}
      <p id="cam-wizard-status" class={statusKind === "ok" ? "ok" : "error"} role="alert">{status}</p>
    {/if}
    <div class="user-edit-actions cam-wizard-actions">
      <button type="button" id="cam-wizard-cancel" class="ghost" onclick={closeCameraWizard}>{t("wizard.cancel")}</button>
      <span class="grow"></span>
      {#if step > 1}<button type="button" id="cam-wizard-back" class="ghost" onclick={back}>{t("wizard.back")}</button>{/if}
      {#if step < LAST_STEP}
        <button type="button" id="cam-wizard-next" class="primary" onclick={next}>{t("wizard.next")}</button>
      {:else}
        <button type="submit" id="cam-wizard-create" class="primary" disabled={busy}>
          {editingId ? t("cameras.save_changes") : t("cameras.create")}
        </button>
      {/if}
    </div>
  </form>
</div>
</div>
{/if}
