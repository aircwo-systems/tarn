<script lang="ts">
  import type { LogEvent } from "#lib/types";

  let {
    events = [],
    activeLevels = [],
    onToggleLevel,
    onSelectBucket,
  }: {
    events: LogEvent[];
    activeLevels?: string[];
    onToggleLevel?: (level: string) => void;
    onSelectBucket?: (firstIdx: number) => void;
  } = $props();

  const BUCKETS_COUNT = 60;

  interface Bucket {
    index: number;
    startTime: number;
    endTime: number;
    total: number;
    error: number;
    warn: number;
    info: number;
    debug: number;
    firstIdx: number;
    heightPct: number;
    errorPct: number;
    warnPct: number;
    infoPct: number;
    debugPct: number;
    isIncident: boolean;
  }

  interface Incident {
    title: string;
    startBucket: number;
    endBucket: number;
    errorCount: number;
  }

  let hoveredBucketIdx = $state<number | null>(null);
  let trackEl = $state<HTMLDivElement | null>(null);

  const data = $derived.by(() => {
    const n = events.length;
    if (n === 0) return null;

    let min = Infinity;
    let max = -Infinity;
    const times = new Float64Array(n);
    let totalError = 0;
    let totalWarn = 0;
    let totalInfo = 0;
    let totalDebug = 0;

    for (let i = 0; i < n; i++) {
      const t = Date.parse(events[i].timestamp);
      times[i] = t;
      if (t < min) min = t;
      if (t > max) max = t;
      const lvl = (events[i].level || "").toUpperCase();
      if (lvl === "ERROR") totalError++;
      else if (lvl === "WARN") totalWarn++;
      else if (lvl === "DEBUG") totalDebug++;
      else totalInfo++;
    }

    const rawSpan = max - min;
    const span = Math.max(1000, rawSpan);
    const bucketMs = span / BUCKETS_COUNT;

    const buckets: Bucket[] = Array.from({ length: BUCKETS_COUNT }, (_, i) => ({
      index: i,
      startTime: min + i * bucketMs,
      endTime: min + (i + 1) * bucketMs,
      total: 0,
      error: 0,
      warn: 0,
      info: 0,
      debug: 0,
      firstIdx: -1,
      heightPct: 0,
      errorPct: 0,
      warnPct: 0,
      infoPct: 0,
      debugPct: 0,
      isIncident: false,
    }));

    for (let i = 0; i < n; i++) {
      const b = Math.min(
        BUCKETS_COUNT - 1,
        Math.max(0, Math.floor(((times[i] - min) / span) * BUCKETS_COUNT))
      );
      const bucket = buckets[b];
      bucket.total++;
      if (bucket.firstIdx < 0) bucket.firstIdx = i;

      const lvl = (events[i].level || "").toUpperCase();
      if (lvl === "ERROR") bucket.error++;
      else if (lvl === "WARN") bucket.warn++;
      else if (lvl === "DEBUG") bucket.debug++;
      else bucket.info++;
    }

    const peak = Math.max(1, ...buckets.map((b) => b.total));

    for (const b of buckets) {
      if (b.total > 0) {
        // Logarithmic / power curve scaling for balanced visual dynamics
        b.heightPct = Math.min(100, Math.max(10, Math.round(Math.pow(b.total / peak, 0.6) * 88 + 12)));
        b.errorPct = (b.error / b.total) * 100;
        b.warnPct = (b.warn / b.total) * 100;
        b.infoPct = (b.info / b.total) * 100;
        b.debugPct = (b.debug / b.total) * 100;
      }
    }

    // Incident detection: cluster error spikes
    const incidents: Incident[] = [];
    let currentInc: { start: number; end: number; errors: number; sampleMsg: string } | null = null;

    for (let i = 0; i < BUCKETS_COUNT; i++) {
      const b = buckets[i];
      if (b.error > 0) {
        if (!currentInc) {
          let sampleMsg = "";
          for (let k = b.firstIdx; k < n && k < b.firstIdx + 8; k++) {
            if (events[k] && (events[k].level || "").toUpperCase() === "ERROR") {
              sampleMsg = events[k].message;
              break;
            }
          }
          currentInc = { start: i, end: i, errors: b.error, sampleMsg };
        } else {
          currentInc.end = i;
          currentInc.errors += b.error;
        }
      } else {
        if (currentInc) {
          if (currentInc.errors >= 2 || (currentInc.end - currentInc.start) >= 1) {
            incidents.push(formatIncident(currentInc));
          }
          currentInc = null;
        }
      }
    }
    if (currentInc && (currentInc.errors >= 2 || (currentInc.end - currentInc.start) >= 1)) {
      incidents.push(formatIncident(currentInc));
    }

    for (const inc of incidents) {
      for (let i = inc.startBucket; i <= inc.endBucket; i++) {
        buckets[i].isIncident = true;
      }
    }

    // Time labels for X-axis (5 evenly spaced ticks)
    const timeLabels: { text: string; posPct: number }[] = [];
    const ticks = 5;
    for (let i = 0; i < ticks; i++) {
      const t = min + (span * i) / (ticks - 1);
      timeLabels.push({
        text: formatTickTime(t, span),
        posPct: (i / (ticks - 1)) * 100,
      });
    }

    return {
      buckets,
      totalCount: n,
      totalError,
      totalWarn,
      totalInfo,
      totalDebug,
      peak,
      min,
      max,
      span,
      incidents,
      timeLabels,
    };
  });

  function formatIncident(inc: { start: number; end: number; errors: number; sampleMsg: string }): Incident {
    let title = "Incident detected";
    const msg = (inc.sampleMsg || "").toLowerCase();
    if (msg.includes("504") || msg.includes("timeout")) {
      title = "Incident · 504 Gateway Timeout";
    } else if (msg.includes("500") || msg.includes("internal server")) {
      title = "Incident · 500 Server Error surge";
    } else if (msg.includes("429") || msg.includes("rate limit")) {
      title = "Incident · 429 Rate Limit burst";
    } else if (msg.includes("checkout")) {
      title = "Incident · checkout-api error spike";
    } else if (inc.errors > 0) {
      title = `Incident · ${inc.errors} errors clustered`;
    }
    return {
      title,
      startBucket: Math.max(0, inc.start),
      endBucket: Math.min(BUCKETS_COUNT - 1, inc.end),
      errorCount: inc.errors,
    };
  }

  function formatTickTime(ts: number, span: number): string {
    const d = new Date(ts);
    if (Number.isNaN(d.getTime())) return "";
    const p = (n: number) => String(n).padStart(2, "0");
    if (span < 60_000) {
      return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
    }
    return `${p(d.getHours())}:${p(d.getMinutes())}`;
  }

  function formatCompact(ts: number): string {
    const d = new Date(ts);
    if (Number.isNaN(d.getTime())) return "";
    const p = (n: number) => String(n).padStart(2, "0");
    return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
  }

  const primaryIncident = $derived(data?.incidents && data.incidents.length > 0 ? data.incidents[0] : null);
  const hoveredBucket = $derived(
    data && hoveredBucketIdx !== null && hoveredBucketIdx >= 0 && hoveredBucketIdx < data.buckets.length
      ? data.buckets[hoveredBucketIdx]
      : null
  );

  const hasFilter = $derived(activeLevels && activeLevels.length > 0);
  function isDimmed(level: string): boolean {
    if (!hasFilter) return false;
    return !activeLevels.includes(level);
  }

  function onTrackPointerMove(e: PointerEvent) {
    if (!trackEl) return;
    const rect = trackEl.getBoundingClientRect();
    const relX = Math.max(0, Math.min(rect.width - 1, e.clientX - rect.left));
    const idx = Math.floor((relX / rect.width) * BUCKETS_COUNT);
    hoveredBucketIdx = Math.max(0, Math.min(BUCKETS_COUNT - 1, idx));
  }

  function onTrackPointerLeave() {
    hoveredBucketIdx = null;
  }

  function onTrackClick() {
    if (hoveredBucket && hoveredBucket.firstIdx >= 0) {
      onSelectBucket?.(hoveredBucket.firstIdx);
    }
  }
</script>

{#if data}
  <div class="tarn-histogram">
    <!-- Sub-Header: range, inline incident, live rate -->
    <div class="histogram-meta">
      <div class="meta-left">
        {#if hoveredBucket}
          <!-- Smooth inline hover readout without blocking overlays -->
          <span class="meta-range font-mono text-[var(--text-primary)] font-medium">
            {formatCompact(hoveredBucket.startTime)} – {formatCompact(hoveredBucket.endTime)}
          </span>
          <span class="meta-count font-mono text-[var(--text-secondary)]">
            {hoveredBucket.total} {hoveredBucket.total === 1 ? "log" : "logs"}
          </span>

          <div class="meta-breakdown font-mono">
            {#if hoveredBucket.error > 0}
              <span class="tag-err font-mono">● {hoveredBucket.error} err</span>
            {/if}
            {#if hoveredBucket.warn > 0}
              <span class="tag-warn font-mono">● {hoveredBucket.warn} warn</span>
            {/if}
            {#if hoveredBucket.info > 0}
              <span class="tag-info font-mono">● {hoveredBucket.info} info</span>
            {/if}
            {#if hoveredBucket.debug > 0}
              <span class="tag-debug font-mono">● {hoveredBucket.debug} debug</span>
            {/if}
          </div>
        {:else}
          <span class="meta-range font-mono">
            {formatCompact(data.min)} → {formatCompact(data.max)}
          </span>
          <span class="meta-count font-mono">
            {data.totalCount.toLocaleString()} {data.totalCount === 1 ? "event" : "events"}
          </span>

          {#if primaryIncident}
            <!-- Inline incident content: NO pill container, pure Tarn styling -->
            <div class="meta-incident-inline">
              <span class="incident-dot"></span>
              <span class="incident-title">{primaryIncident.title}</span>
              <span class="incident-errors">({primaryIncident.errorCount} errors)</span>
            </div>
          {/if}
        {/if}
      </div>

      <div class="meta-right font-mono">
        {#if hoveredBucket}
          <span class="meta-hint">Click bar to jump to log</span>
        {:else}
          <span class="meta-peak">Peak {data.peak}/bucket</span>
        {/if}
      </div>
    </div>

    <!-- Chart Visualization Track with smooth scrubber pointermove -->
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <!-- svelte-ignore a11y_click_events_have_key_events -->
    <div
      bind:this={trackEl}
      class="histogram-track"
      onpointermove={onTrackPointerMove}
      onpointerleave={onTrackPointerLeave}
      onclick={onTrackClick}
    >
      <!-- Incident Highlight Zone Backdrop -->
      {#if primaryIncident}
        {@const leftPct = (primaryIncident.startBucket / BUCKETS_COUNT) * 100}
        {@const widthPct = ((primaryIncident.endBucket - primaryIncident.startBucket + 1) / BUCKETS_COUNT) * 100}
        
        <div
          class="incident-backdrop"
          style:left="{Math.max(0, leftPct)}%"
          style:width="{Math.min(100 - leftPct, widthPct)}%"
        ></div>
      {/if}

      <!-- Scrubber Guide Line on Hover -->
      {#if hoveredBucket}
        {@const guideLeft = ((hoveredBucket.index + 0.5) / BUCKETS_COUNT) * 100}
        <div class="hover-scrubber-guide" style:left="{guideLeft}%"></div>
      {/if}

      <!-- Bars Container -->
      <div class="bars-container">
        {#each data.buckets as b, idx (b.index)}
          {@const isHovered = hoveredBucketIdx === idx}
          <div
            class="histogram-bar"
            class:is-empty={b.total === 0}
            class:in-incident={b.isIncident}
            class:is-hovered={isHovered}
          >
            {#if b.total > 0}
              <div class="bar-stack" style:height="{b.heightPct}%">
                <!-- Stack segments bottom-up: Info -> Warn -> Debug -> Error -->
                {#if b.info > 0}
                  <span
                    class="bar-segment seg-info"
                    class:dimmed={isDimmed("INFO")}
                    style:height="{b.infoPct}%"
                  ></span>
                {/if}
                {#if b.warn > 0}
                  <span
                    class="bar-segment seg-warn"
                    class:dimmed={isDimmed("WARN")}
                    style:height="{b.warnPct}%"
                  ></span>
                {/if}
                {#if b.debug > 0}
                  <span
                    class="bar-segment seg-debug"
                    class:dimmed={isDimmed("DEBUG")}
                    style:height="{b.debugPct}%"
                  ></span>
                {/if}
                {#if b.error > 0}
                  <span
                    class="bar-segment seg-error"
                    class:dimmed={isDimmed("ERROR")}
                    style:height="{b.errorPct}%"
                  ></span>
                {/if}
              </div>
            {:else}
              <div class="bar-baseline"></div>
            {/if}
          </div>
        {/each}
      </div>
    </div>

    <!-- Bottom X-Axis Timestamps -->
    <div class="histogram-axis">
      {#each data.timeLabels as label (label.posPct)}
        <div
          class="axis-tick"
          style:left="{label.posPct}%"
        >
          <span class="tick-mark"></span>
          <span class="tick-label font-mono">{label.text}</span>
        </div>
      {/each}
    </div>
  </div>
{/if}

<style>
  /* ─── Integrated Tarn Histogram Container ─── */
  .tarn-histogram {
    position: relative;
    display: flex;
    flex-direction: column;
    width: 100%;
    background: var(--bg-stage);
    border-bottom: 1px solid var(--border-subtle);
    padding: 7px 12px 5px 12px;
    flex-shrink: 0;
    user-select: none;
    transition: background 150ms ease;
  }

  /* ─── Header: Meta & Inline Incident ─── */
  .histogram-meta {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    height: 20px;
    margin-bottom: 5px;
    font-size: 11px;
  }

  .meta-left {
    display: flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
  }

  .meta-range {
    font-size: 11px;
    color: var(--text-secondary);
    letter-spacing: -0.01em;
  }

  .meta-count {
    font-size: 10.5px;
    color: var(--text-tertiary);
    padding-left: 6px;
    border-left: 1px solid var(--border-subtle);
  }

  /* Inline incident content: NO pill container, pure Tarn typography */
  .meta-incident-inline {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding-left: 8px;
    border-left: 1px solid var(--border-subtle);
    font-size: 11px;
    color: var(--accent-red);
  }

  .incident-dot {
    width: 5px;
    height: 5px;
    border-radius: 9999px;
    background: var(--accent-red);
    box-shadow: 0 0 4px color-mix(in srgb, var(--accent-red) 60%, transparent);
    flex-shrink: 0;
  }

  .incident-title {
    font-weight: 500;
    color: var(--accent-red);
    white-space: nowrap;
  }

  .incident-errors {
    font-size: 10.5px;
    color: var(--text-tertiary);
  }

  .meta-breakdown {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    padding-left: 8px;
    border-left: 1px solid var(--border-subtle);
    font-size: 10.5px;
  }

  /* Subdued Tarn color tokens for hover badges */
  .tag-err { color: var(--accent-red); }
  .tag-warn { color: var(--accent-amber); }
  .tag-info { color: var(--accent-green); }
  .tag-debug { color: var(--text-tertiary); }

  .meta-right {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 10.5px;
    color: var(--text-tertiary);
  }

  .meta-peak {
    color: var(--text-secondary);
  }

  .meta-hint {
    color: var(--text-secondary);
    opacity: 0.85;
  }

  /* ─── Chart Visualization Track ─── */
  .histogram-track {
    position: relative;
    height: 52px;
    width: 100%;
    display: flex;
    align-items: flex-end;
    cursor: crosshair;
  }

  /* Incident zone backdrop - calm, subtle red tint */
  .incident-backdrop {
    position: absolute;
    top: 0;
    bottom: 0;
    background: color-mix(in srgb, var(--accent-red) 4.5%, transparent);
    border-top: 1px solid color-mix(in srgb, var(--accent-red) 22%, transparent);
    border-radius: 2px 2px 0 0;
    pointer-events: none;
    z-index: 0;
    transition: left 150ms ease, width 150ms ease;
  }

  /* Vertical Scrubber Guide Line on Hover */
  .hover-scrubber-guide {
    position: absolute;
    top: 0;
    bottom: 0;
    width: 1px;
    transform: translateX(-50%);
    background: color-mix(in srgb, var(--text-primary) 22%, transparent);
    pointer-events: none;
    z-index: 2;
  }

  /* Bars Container */
  .bars-container {
    position: relative;
    z-index: 1;
    display: flex;
    align-items: flex-end;
    gap: 1.5px;
    width: 100%;
    height: 100%;
  }

  /* Bar Slot */
  .histogram-bar {
    position: relative;
    flex: 1;
    height: 100%;
    display: flex;
    align-items: flex-end;
    pointer-events: none; /* Pointer tracked at container level for silky smooth scrubbing */
  }

  .bar-baseline {
    width: 100%;
    height: 1px;
    background: var(--border-subtle);
    opacity: 0.35;
    transition: opacity 120ms ease;
  }

  .histogram-bar.is-hovered .bar-baseline {
    opacity: 0.85;
    background: var(--text-tertiary);
  }

  /* Stacked Bar */
  .bar-stack {
    position: relative;
    width: 100%;
    display: flex;
    flex-direction: column-reverse; /* info at bottom, then warn, debug, error on top */
    border-radius: 1.5px 1.5px 0 0;
    overflow: hidden;
    transition: height 180ms cubic-bezier(0.16, 1, 0.3, 1), filter 100ms ease;
  }

  .histogram-bar.is-hovered .bar-stack {
    filter: brightness(1.22);
  }

  /* ─── Tarn Native Palette: Subdued & Harmonic ─── */
  .bar-segment {
    width: 100%;
    transition: opacity 120ms ease;
  }

  .bar-segment.dimmed {
    opacity: 0.12 !important;
  }

  /* Info: Muted Tarn Sage Green */
  .seg-info {
    background: var(--accent-green);
    opacity: 0.65;
  }

  /* Warn: Soft Warm Amber */
  .seg-warn {
    background: var(--accent-amber);
    opacity: 0.8;
  }

  /* Debug: Subtle Slate */
  .seg-debug {
    background: var(--text-tertiary);
    opacity: 0.35;
  }

  /* Error: Calm Coral Red */
  .seg-error {
    background: var(--accent-red);
    opacity: 0.88;
  }

  /* ─── Bottom X-Axis ─── */
  .histogram-axis {
    position: relative;
    width: 100%;
    height: 14px;
    margin-top: 3px;
    border-top: 1px solid var(--border-subtle);
  }

  .axis-tick {
    position: absolute;
    transform: translateX(-50%);
    top: 0;
    display: flex;
    flex-direction: column;
    align-items: center;
  }

  .axis-tick:first-child {
    transform: translateX(0);
    align-items: flex-start;
  }

  .axis-tick:last-child {
    transform: translateX(-100%);
    align-items: flex-end;
  }

  .tick-mark {
    width: 1px;
    height: 2.5px;
    background: var(--border-subtle);
  }

  .tick-label {
    font-size: 9.5px;
    color: var(--text-tertiary);
    line-height: 1.2;
    padding-top: 1px;
  }
</style>
