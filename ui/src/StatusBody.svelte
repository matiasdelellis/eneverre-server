<script>
  import { statusState } from "../js/views/status.svelte.js";
  import { t } from "../js/i18n.js";
  import { formatBitrate, formatBytes, formatUptime } from "../js/util/format.js";
  import { icon } from "../js/ui/icons.js";
  import StatusDot from "./StatusDot.svelte";

  let data = $derived(statusState.data);
  let totals = $derived(data?.totals || {});
  let storage = $derived(data?.storage || null);
  let pct = $derived(
    storage && storage.total_bytes > 0
      ? Math.min(100, Math.round(((storage.used_bytes || 0) / storage.total_bytes) * 100))
      : 0,
  );

  // "1920×1080 · H264 · 1.5 Mbit/s": what the camera really sends.
  function streamLine(s) {
    const parts = [];
    if (s.width && s.height) parts.push(`${s.width}×${s.height}`);
    if (s.codec) parts.push(s.codec);
    if (s.bitrate_bps) parts.push(formatBitrate(s.bitrate_bps));
    return parts.join(" · ");
  }

  function healthLine(h) {
    const now = Date.now();
    const span = (now - Date.parse(h.since)) / 1000;
    // The history lives in memory: soon after a restart it covers less than a day.
    const period = span >= 86000
      ? t("status.period_day")
      : t("status.period_since", { time: formatUptime(Math.max(0, span)) });
    if (!h.drops) return t("status.no_drops", { period });
    const vars = {
      n: h.drops,
      period,
      down: formatUptime(h.downtime_seconds),
      ago: formatUptime(Math.max(0, (now - Date.parse(h.last_drop_at)) / 1000)),
      cause: causeLabel(h.last_cause),
    };
    if (h.down) return t("status.down_now", vars);
    return h.drops === 1 ? t("status.one_drop", vars) : t("status.drops", vars);
  }

  function causeLabel(cause) {
    switch (cause) {
      case "closed": return t("status.cause_closed");
      case "stalled": return t("status.cause_stalled");
      case "timeout": return t("status.cause_timeout");
      case "unreachable": return t("status.cause_unreachable");
      case "auth": return t("status.cause_auth");
      case "not_found": return t("status.cause_not_found");
      case "codec": return t("status.cause_codec");
      default: return t("status.cause_protocol");
    }
  }

  // Unknown codes (a newer server) are skipped.
  function warningLabel(w) {
    switch (w) {
      case "unstable": return t("status.warn_unstable");
      case "resolution_mismatch": return t("status.warn_resolution");
      case "high_bitrate": return t("status.warn_bitrate");
      default: return "";
    }
  }

  function yesNo(on) {
    return on ? t("status.yes") : t("status.no");
  }
</script>

{#if statusState.error}
  <p class="error" role="alert">{statusState.error}</p>
{/if}

{#if data}
  <section class="users-card">
    <h2>
      {t("status.overview")}
      {#if data.recording_enabled}
        <span class="status-badge status-badge-on">{t("status.recording_on")}</span>
      {:else}
        <span class="status-badge">{t("status.recording_off")}</span>
      {/if}
    </h2>
    <p class="muted">
      {t("status.version", { version: data.version || "—" })} ·
      {t("status.uptime", { uptime: formatUptime(data.uptime_seconds) })}
    </p>
    <div class="status-grid">
      <div class="status-tile"><div class="status-tile-value">{totals.cameras ?? 0}</div><div class="status-tile-label">{t("status.total_cameras")}</div></div>
      <div class="status-tile"><div class="status-tile-value">{totals.connected ?? 0}</div><div class="status-tile-label">{t("status.connected")}</div></div>
      <div class="status-tile"><div class="status-tile-value">{totals.recording ?? 0}</div><div class="status-tile-label">{t("status.recording")}</div></div>
      <div class="status-tile"><div class="status-tile-value">{totals.privacy ?? 0}</div><div class="status-tile-label">{t("status.privacy")}</div></div>
      <div class="status-tile"><div class="status-tile-value">{totals.disabled ?? 0}</div><div class="status-tile-label">{t("status.disabled")}</div></div>
    </div>
  </section>

  {#if !storage}
    <section class="users-card">
      <h2>{t("status.storage")}</h2>
      <p class="muted">{t("status.storage_na")}</p>
    </section>
  {:else}
    <section class="users-card">
      <h2>
        {t("status.storage")}
        {#if storage.low_space}
          <span class="status-badge status-badge-low">{@html icon("alert-triangle")}<span>{t("status.low")}</span></span>
        {/if}
      </h2>
      <p class="muted status-storage-dir">{storage.record_dir || ""}</p>
      <div class="status-bar" role="img" aria-label={t("status.disk_usage", { pct })}>
        <div class="status-bar-fill" class:status-bar-fill-low={!!storage.low_space} style:width={`${pct}%`}></div>
      </div>
      <p class="status-storage-line">
        {t("status.disk_line", {
          free: formatBytes(storage.free_bytes),
          total: formatBytes(storage.total_bytes || 0),
          pct,
        })}
      </p>
      {#if storage.min_free_bytes}
        <p class="muted status-storage-min">{t("status.min_free", { size: formatBytes(storage.min_free_bytes) })}</p>
      {/if}
    </section>
  {/if}

  <section class="users-card">
    <h2>{t("status.cameras")}</h2>
    <div class="users-table status-cam-table">
      <div class="users-row users-header status-cam-row">
        <div>{t("status.col_camera")}</div>
        <div>{t("status.col_connected")}</div>
        <div>{t("status.col_recording")}</div>
        <div>{t("status.col_mse")}</div>
        <div>{t("status.col_privacy")}</div>
        <div>{t("status.col_enabled")}</div>
      </div>
      {#each data.cameras || [] as c (c.id)}
        <div class="users-row status-cam-row">
          <div class="status-cam-name">{c.name || c.id}</div>
          <div>
            <StatusDot
              on={c.connected}
              warn={!c.connected && c.audio_only}
              label={!c.connected && c.audio_only ? t("status.audio_only") : yesNo(c.connected)}
            />
          </div>
          <div><StatusDot on={c.recording} label={yesNo(c.recording)} /></div>
          <div><StatusDot on={c.mse_active} label={yesNo(c.mse_active)} /></div>
          <div><StatusDot on={c.privacy} label={yesNo(c.privacy)} /></div>
          <div><StatusDot on={c.enabled} label={yesNo(c.enabled)} /></div>
          {#if c.stream || c.health}
            <div class="status-cam-detail">
              {#if c.stream}<span>{streamLine(c.stream)}</span>{/if}
              {#if c.health}<span class:status-cam-down={c.health.down}>{healthLine(c.health)}</span>{/if}
              {#each (c.warnings || []).map(warningLabel).filter(Boolean) as w (w)}
                <span class="status-badge status-badge-low">{@html icon("alert-triangle")}<span>{w}</span></span>
              {/each}
            </div>
          {/if}
        </div>
      {:else}
        <div class="users-row status-cam-row"><div class="muted">{t("status.no_cameras")}</div></div>
      {/each}
    </div>
  </section>
{/if}
