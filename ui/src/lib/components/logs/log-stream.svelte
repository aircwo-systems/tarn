<script lang="ts" module>
  import type { LogEvent } from "#lib/types";
  export const ROW_H = 24;

  export function keyEvents(events: LogEvent[]): string[] {
    const seen = new Map<string, number>();
    return events.map((ev) => {
      const base = `${ev.timestamp}|${ev.streamName}|${ev.source ?? ""}|${ev.message}`;
      const n = seen.get(base) ?? 0;
      seen.set(base, n + 1);
      return n === 0 ? base : `${base}#${n}`;
    });
  }
</script>

{#snippet highlighted(value: string)}
  {#if highlightPattern?.trim()}
    {#each splitMatches(clip(value), highlightPattern) as seg}
      {#if seg.match}<mark class="log-search-match">{seg.text}</mark>{:else}{seg.text}{/if}
    {/each}
  {:else}
    {clip(value)}
  {/if}
{/snippet}

<script lang="ts">
  import { ArrowUpIcon, ArrowDownIcon, PushPinIcon } from "phosphor-svelte";
  import { buildFlexiblePatternRegex } from "#lib/json-format";
  import { formatLogMessage, shortTraceId } from "#lib/log-format";
  import { onDestroy } from "svelte";

  const OVERSCAN = 12;
  const FRESH_MS = 1400;

  let {
    events, keys, selectedKey = null, highlightKey = null, order = "desc",
    showGroup = false, showStream = true, highlightPattern = "", formatDatadog = false,
    pinnedKeys = new Set<string>(), onTogglePin, onSelect, onViewportChange, timeZone = "local",
  }: {
    events: LogEvent[]; keys: string[]; selectedKey?: string | null; highlightKey?: string | null;
    order?: "asc" | "desc"; showGroup?: boolean; showStream?: boolean; highlightPattern?: string;
    formatDatadog?: boolean; pinnedKeys?: Set<string>;
    onTogglePin?: (event: LogEvent, key: string) => void;
    onSelect: (event: LogEvent, key: string) => void;
    onViewportChange?: (range: { first: number; last: number }) => void;
    timeZone?: "local" | "UTC";
  } = $props();

  const clip = (v: string) => (v.length > 400 ? v.slice(0, 400) : v);
  const groupTag = (stream: string) => stream.split("/").slice(1, -1).join("/");
  const statusClass = (s: number) => (s >= 500 ? "5xx" : s >= 400 ? "4xx" : "ok");
  const levelTag = (level: string) => (level || "").toUpperCase() || "···";

  function splitMatches(text: string, pattern?: string): { text: string; match: boolean }[] {
    const rx = pattern?.trim() ? buildFlexiblePatternRegex(pattern) : null;
    if (!rx) return [{ text, match: false }];
    const segments: { text: string; match: boolean }[] = [];
    let lastIdx = 0;
    for (let m = rx.exec(text); m !== null; m = rx.exec(text)) {
      if (m.index > lastIdx) segments.push({ text: text.slice(lastIdx, m.index), match: false });
      segments.push({ text: m[0], match: true });
      lastIdx = m.index + m[0].length;
      if (m[0].length === 0) rx.lastIndex++;
    }
    if (lastIdx < text.length) segments.push({ text: text.slice(lastIdx), match: false });
    return segments;
  }

  function compactTime(ts: string): string {
    const d = new Date(ts);
    if (Number.isNaN(d.getTime())) return ts;
    const p = (n: number, w = 2) => String(n).padStart(w, "0");
    const utc = timeZone === "UTC";
    return `${p(utc ? d.getUTCHours() : d.getHours())}:${p(utc ? d.getUTCMinutes() : d.getMinutes())}:${p(utc ? d.getUTCSeconds() : d.getSeconds())}.${p(utc ? d.getUTCMilliseconds() : d.getMilliseconds(), 3)}`;
  }

  let scroller = $state<HTMLDivElement | null>(null);
  let viewportH = $state(0);
  let scrollTop = $state(0);
  let atEdge = $state(true);
  let unseen = $state(0);

  const total = $derived(events.length);
  const columns = $derived.by(() => {
    let groupLabel = "";
    let hasTraceColumn = false;
    if (!showGroup && !formatDatadog) return { groupLabel, hasTraceColumn };
    for (const ev of events) {
      const dd = formatDatadog ? formatLogMessage(ev.message) : null;
      if (dd?.traceId || (dd && ev.traceId)) hasTraceColumn = true;
      if (showGroup) {
        const label = dd?.service ?? groupTag(ev.streamName);
        if (label.length > groupLabel.length) groupLabel = label;
      }
    }
    return { groupLabel, hasTraceColumn };
  });
  const start = $derived(Math.max(0, Math.floor(scrollTop / ROW_H) - OVERSCAN));
  const end = $derived(Math.min(total, Math.ceil((scrollTop + viewportH) / ROW_H) + OVERSCAN));
  const indexByKey = $derived(new Map(keys.map((k, i) => [k, i])));
  const visible = $derived(Array.from({ length: Math.max(0, end - start) }, (_, o) => start + o));
  const selectedIdx = $derived(selectedKey ? (indexByKey.get(selectedKey) ?? -1) : -1);
  const selectedLevel = $derived(selectedIdx >= 0 ? events[selectedIdx]?.level : "");

  $effect(() => {
    if (!onViewportChange || viewportH <= 0) return;
    onViewportChange({
      first: Math.min(total - 1, Math.max(0, Math.floor(scrollTop / ROW_H))),
      last: Math.min(total - 1, Math.ceil((scrollTop + viewportH) / ROW_H) - 1),
    });
  });

  function measureEdge() {
    if (!scroller) return;
    atEdge = order === "desc"
      ? scroller.scrollTop <= ROW_H
      : scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight <= ROW_H;
    if (atEdge) unseen = 0;
  }

  let scrollRaf = 0;
  function onScroll() {
    if (scrollRaf) return;
    scrollRaf = requestAnimationFrame(() => {
      scrollRaf = 0;
      if (!scroller) return;
      scrollTop = scroller.scrollTop;
      measureEdge();
      if (pointerInside) resolveHover(lastClientY, 0);
    });
  }

  export function jumpToEdge() {
    if (!scroller) return;
    scroller.scrollTo({ top: order === "desc" ? 0 : scroller.scrollHeight, behavior: "smooth" });
    unseen = 0;
  }

  export function scrollToIndex(idx: number) {
    scroller?.scrollTo({ top: Math.max(0, idx * ROW_H - viewportH / 2 + ROW_H / 2), behavior: "smooth" });
  }

  // Merge handling: preserve reader anchor and highlight fresh rows.
  const arrivals = new Map<string, number>();
  let prevKeys = new Set<string>();
  let prevOrderedKeys: string[] = [];
  let primed = false;
  let instant = $state(false);
  let clock = $state(Date.now());
  let clockHandle: ReturnType<typeof setTimeout> | null = null;

  $effect.pre(() => {
    const nextKeys = keys;
    const el = scroller;
    if (!el) return;
    const anchorIdx = Math.floor(el.scrollTop / ROW_H);
    const anchorKey = prevOrderedKeys[anchorIdx];
    const anchorOffset = el.scrollTop - anchorIdx * ROW_H;
    const wasAtEdge = atEdge;
    const now = Date.now();
    let added = 0;
    const nextSet = new Set(nextKeys);
    if (primed) {
      for (const k of nextKeys) if (!prevKeys.has(k)) { arrivals.set(k, now); added++; }
    }
    for (const k of arrivals.keys()) if (!nextSet.has(k) || now - (arrivals.get(k) ?? 0) > FRESH_MS) arrivals.delete(k);
    prevKeys = nextSet;
    prevOrderedKeys = nextKeys;
    primed = nextKeys.length > 0;
    if (added === 0) return;

    instant = true;
    clock = now;
    if (clockHandle) clearTimeout(clockHandle);
    clockHandle = setTimeout(() => (clock = Date.now()), FRESH_MS);
    queueMicrotask(() => requestAnimationFrame(() => {
      if (!scroller) return;
      if (wasAtEdge) {
        scroller.scrollTop = order === "desc" ? 0 : scroller.scrollHeight;
      } else {
        unseen += added;
        const newIdx = anchorKey ? indexByKey.get(anchorKey) : undefined;
        if (newIdx !== undefined) scroller.scrollTop = newIdx * ROW_H + anchorOffset;
      }
      scrollTop = scroller.scrollTop;
      requestAnimationFrame(() => (instant = false));
    }));
  });

  $effect(() => { void order; unseen = 0; atEdge = true; });

  // Predictive hover (velocity lead, O(1) row lookup).
  let hoverIdx = $state(-1);
  let pointerInside = false;
  let lastClientY = 0, lastSampleY = 0, lastSampleT = 0, vy = 0;

  function resolveHover(clientY: number, lead: number) {
    if (!scroller) return;
    const rel = clientY - scroller.getBoundingClientRect().top + scroller.scrollTop;
    const actual = Math.floor(rel / ROW_H);
    const idx = Math.max(actual - 1, Math.min(actual + 1, Math.floor((rel + lead) / ROW_H)));
    hoverIdx = idx >= 0 && idx < total ? idx : -1;
  }

  function onPointerMove(e: PointerEvent) {
    pointerInside = true;
    const t = performance.now();
    if (t - lastSampleT > 8) { vy = (e.clientY - lastSampleY) / (t - lastSampleT); lastSampleY = e.clientY; lastSampleT = t; }
    lastClientY = e.clientY;
    resolveHover(e.clientY, Math.abs(vy) > 0.18 ? Math.max(-26, Math.min(26, vy * 20)) : 0);
  }

  function onKeydown(e: KeyboardEvent) {
    if (total === 0) return;
    const next = e.key === "ArrowDown" || e.key === "j" ? Math.min(total - 1, selectedIdx + 1)
      : e.key === "ArrowUp" || e.key === "k" ? Math.max(0, selectedIdx < 0 ? 0 : selectedIdx - 1)
      : e.key === "Home" ? 0 : e.key === "End" ? total - 1 : -1;
    if (next < 0) return;
    e.preventDefault();
    onSelect(events[next], keys[next]);
    if (!scroller) return;
    const top = next * ROW_H;
    if (top < scroller.scrollTop) scroller.scrollTop = top;
    else if (top + ROW_H > scroller.scrollTop + viewportH) scroller.scrollTop = top + ROW_H - viewportH;
  }

  onDestroy(() => {
    if (scrollRaf) cancelAnimationFrame(scrollRaf);
    if (clockHandle) clearTimeout(clockHandle);
  });
</script>

<div class="log-stream">
  <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
  <div
    class="log-scroller"
    bind:this={scroller}
    bind:clientHeight={viewportH}
    onscroll={onScroll}
    onpointermove={onPointerMove}
    onpointerleave={() => { pointerInside = false; hoverIdx = -1; }}
    onkeydown={onKeydown}
    tabindex="0"
    role="listbox"
    aria-label="Log events"
    aria-activedescendant={selectedIdx >= 0 ? `log-row-${selectedIdx}` : undefined}
  >
    <div class="log-canvas" style:height="{total * ROW_H}px">
      <div class="log-hover-pill" class:instant style:transform="translate3d(0, {Math.max(hoverIdx, 0) * ROW_H}px, 0)" style:opacity={hoverIdx >= 0 && hoverIdx !== selectedIdx ? 1 : 0} aria-hidden="true"></div>
      <div class="log-active-pill" class:instant data-level={selectedLevel} style:transform="translate3d(0, {Math.max(selectedIdx, 0) * ROW_H}px, 0)" style:opacity={selectedIdx >= 0 ? 1 : 0} aria-hidden="true"></div>

      {#each visible as i (keys[i])}
        {@const ev = events[i]}
        {@const key = keys[i]}
        {@const pinned = pinnedKeys.has(key)}
        {@const arrived = arrivals.get(key)}
        {@const age = arrived ? clock - arrived : FRESH_MS}
        {@const dd = formatDatadog ? formatLogMessage(ev.message) : null}
        {@const text = dd ? dd.message : ev.message}
        {@const traceId = dd ? (dd.traceId ?? ev.traceId ?? "") : ""}
        {@const traceTag = traceId ? shortTraceId(traceId) : ""}
        <div
          id="log-row-{i}"
          class="log-row"
          class:selected={i === selectedIdx}
          class:pinned
          class:highlight={key === highlightKey}
          class:fresh={age < FRESH_MS}
          data-level={ev.level}
          style:transform="translateY({i * ROW_H}px)"
          style:animation-delay={age < FRESH_MS ? `-${age}ms` : undefined}
          role="option"
          tabindex="-1"
          aria-selected={i === selectedIdx}
          onclick={() => { if (!window.getSelection()?.toString().trim()) onSelect(ev, key); }}
          onkeydown={() => {}}
        >
          <span class="log-tick" aria-hidden="true"></span>
          {#if pinned}<span class="log-pin-tick" aria-hidden="true"></span>{/if}
          <span class="log-time">{compactTime(ev.timestamp)}</span>
          <span class="log-level">{levelTag(ev.level)}</span>
          {#if showGroup}
            <span class="log-group-column">
              <span class="log-group column-size" aria-hidden="true">{columns.groupLabel}</span>
              <span class="log-group" class:service={!!dd?.service} title={dd?.service ?? ev.streamName}>{dd?.service ?? groupTag(ev.streamName)}</span>
            </span>
          {/if}
          {#if columns.hasTraceColumn}
            <span class="log-group trace" class:empty={!traceTag} aria-hidden={!traceTag} title={traceTag ? `Trace ${traceId}` : undefined}>{traceTag || "00000000"}</span>
          {/if}
          <span class="log-msg" title={text.length > 120 ? undefined : text}>
            {@render highlighted(text)}
            {#if dd?.extras}<span class="log-extras">{@render highlighted(dd.extras)}</span>{/if}
          </span>
          {#if dd?.status}<span class="log-status" data-class={statusClass(dd.status)}>{dd.status}</span>{/if}
          {#if dd?.durationMs !== undefined}
            <span class="log-duration" role="img" aria-label={`Request duration ${dd.durationMs} milliseconds`} title={`${dd.durationMs} ms`} style:--duration-fill={`${Math.min(100, Math.max(0, dd.durationMs / 10))}%`}>
              <span class="log-duration-fill" class:nonzero={dd.durationMs > 0}></span>
            </span>
          {:else if dd?.service || dd?.traceId}
            <span class="log-duration-slot" aria-hidden="true"></span>
          {/if}
          {#if onTogglePin}
            <button
              type="button" class="log-pin" class:pinned
              aria-label={pinned ? "Unpin log event" : "Pin log event"}
              aria-pressed={pinned}
              title={pinned ? "Unpin log" : "Pin log"}
              onclick={(e) => { e.stopPropagation(); onTogglePin?.(ev, key); }}
              onkeydown={(e) => e.stopPropagation()}
            ><PushPinIcon size={13} weight={pinned ? "fill" : "regular"} /></button>
          {/if}
          {#if showStream && ev.streamName && !showGroup}
            <span class="log-stream-name" title={ev.streamName}>{ev.streamName.slice(-12)}</span>
          {/if}
        </div>
      {/each}
    </div>
  </div>

  {#if !atEdge && unseen > 0}
    <button type="button" class="log-unseen" class:bottom={order === "asc"} onclick={jumpToEdge}>
      {#if order === "desc"}<ArrowUpIcon size={11} weight="bold" />{:else}<ArrowDownIcon size={11} weight="bold" />{/if}
      {unseen} new
    </button>
  {/if}
</div>

<style>
  .log-stream { position: relative; container-type: inline-size; height: 100%; min-height: 0; }
  .log-scroller { height: 100%; overflow-y: auto; overflow-x: hidden; outline: none; overscroll-behavior: contain; scrollbar-width: thin; font-family: var(--font-ui-mono, var(--font-mono, monospace)); font-size: 12px; contain: strict; }
  .log-scroller:focus-visible, .log-pin:focus-visible { outline: 2px solid var(--border-focus); outline-offset: -2px; }
  .log-canvas { position: relative; width: 100%; }
  .log-hover-pill, .log-active-pill { position: absolute; top: 0; left: 2px; right: 2px; height: 24px; border-radius: 4px; pointer-events: none; will-change: transform, opacity; }
  .log-hover-pill { background: var(--bg-element-hover); border: 1px solid var(--border-subtle); transition: transform 130ms var(--ease-snappy), opacity 80ms ease; z-index: 1; }
  .log-active-pill { background: var(--bg-element); border: 1px solid var(--border-default); transition: transform 200ms var(--ease-snappy), opacity 120ms ease; z-index: 2; }
  .log-active-pill::before { content: ""; position: absolute; left: 5px; top: 6px; bottom: 6px; width: 2.5px; border-radius: 2px; background: var(--text-primary); opacity: 0.9; }
  .log-active-pill[data-level="ERROR"]::before, .log-row[data-level="ERROR"] .log-tick { background: var(--accent-red); }
  .log-active-pill[data-level="WARN"]::before, .log-row[data-level="WARN"] .log-tick { background: var(--accent-amber); }
  .log-hover-pill.instant, .log-active-pill.instant { transition: none; }
  .log-row { position: absolute; top: 0; left: 0; right: 0; height: 24px; display: flex; align-items: center; gap: 8px; padding: 0 6px 0 16px; cursor: pointer; color: var(--text-secondary); white-space: nowrap; z-index: 3; contain: layout style; }
  .log-tick, .log-pin-tick { position: absolute; left: 3px; top: 9px; width: 2px; height: 6px; border-radius: 2px; background: transparent; }
  .log-row.selected .log-tick { opacity: 0; }
  .log-pin-tick { background: var(--accent-amber); }
  .log-row.pinned:is([data-level="ERROR"], [data-level="WARN"]) .log-pin-tick, .log-row.selected.pinned .log-pin-tick { left: 8px; }
  .log-time { color: var(--text-tertiary); font-variant-numeric: tabular-nums; font-size: 11px; flex-shrink: 0; user-select: none; transition: color 100ms ease; }
  .log-level { width: 40px; flex-shrink: 0; font-size: 10px; font-weight: 600; letter-spacing: 0.04em; color: var(--text-tertiary); user-select: none; }
  .log-row[data-level="INFO"] .log-level { color: var(--accent-green); opacity: 0.75; }
  .log-row[data-level="WARN"] .log-level { color: var(--accent-amber); }
  .log-row[data-level="ERROR"] .log-level { color: var(--accent-red); }
  .log-group-column { display: grid; flex-shrink: 0; }
  .log-group-column > .log-group { grid-area: 1 / 1; justify-self: end; }
  .log-group.column-size { visibility: hidden; pointer-events: none; }
  .log-group { display: inline-flex; align-items: center; flex-shrink: 0; box-sizing: border-box; width: max-content; white-space: nowrap; font-size: 10.5px; color: var(--text-tertiary); padding: 0 5px; border: 1px solid var(--border-subtle); border-radius: 4px; line-height: 15px; }
  .log-msg { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; color: var(--text-primary); opacity: 0.82; transition: opacity 100ms ease; }
  .log-row[data-level="ERROR"] .log-msg { color: var(--accent-red); opacity: 0.9; }
  .log-row[data-level="DEBUG"] .log-msg { opacity: 0.55; }
  .log-extras { margin-left: 12px; color: var(--text-tertiary); }
  .log-group.service { color: var(--text-secondary); border-color: var(--border-default); }
  .log-group.trace { font-variant-numeric: tabular-nums; color: color-mix(in srgb, var(--accent-green) 45%, var(--text-tertiary)); border-color: color-mix(in srgb, var(--accent-green) 16%, var(--border-subtle)); }
  .log-group.trace.empty { visibility: hidden; }
  .log-status { flex-shrink: 0; height: 16px; padding: 0 5px; border: 1px solid var(--border-default); border-radius: 4px; font-size: 10px; line-height: 14px; font-variant-numeric: tabular-nums; color: var(--text-secondary); }
  .log-status[data-class="4xx"] { color: var(--accent-amber); border-color: color-mix(in srgb, var(--accent-amber) 45%, transparent); }
  .log-status[data-class="5xx"] { color: var(--accent-red); border-color: color-mix(in srgb, var(--accent-red) 45%, transparent); }
  .log-duration, .log-duration-slot { flex-shrink: 0; width: 24px; height: 16px; }
  .log-duration { display: block; border-radius: 2px; overflow: hidden; background: color-mix(in srgb, var(--text-tertiary) 12%, transparent); }
  .log-duration-fill { display: block; width: var(--duration-fill, 0%); height: 100%; background: linear-gradient(90deg, color-mix(in srgb, var(--text-secondary) 25%, transparent), color-mix(in srgb, var(--text-secondary) 85%, transparent)); opacity: 0.8; }
  .log-duration-fill.nonzero { min-width: 2px; }
  .log-row:is(:hover, .selected) .log-duration-fill, .log-row:is(:hover, .selected) .log-msg { opacity: 1; }
  .log-row:is(:hover, .selected) .log-time { color: var(--text-secondary); }
  .log-stream-name { flex-shrink: 0; font-size: 10.5px; color: var(--text-tertiary); opacity: 0.7; }
  .log-pin { display: inline-flex; align-items: center; justify-content: center; width: 22px; height: 22px; flex-shrink: 0; border: 0; background: transparent; color: var(--text-tertiary); opacity: 0; cursor: pointer; }
  .log-row:hover .log-pin, .log-pin:focus-visible { opacity: 1; }
  .log-pin:hover, .log-pin.pinned { color: var(--accent-amber); }
  @container (max-width: 640px) { .log-stream-name { display: none; } }
  :global(.log-search-match) { background: rgba(245, 158, 11, 0.35); color: inherit; border-radius: 2px; padding: 0 1px; font-weight: 600; }
  .log-row.highlight { box-shadow: inset 2px 0 0 var(--accent-amber); background: color-mix(in srgb, var(--accent-amber) 8%, transparent); }
  .log-row.fresh { animation: log-arrive 1400ms var(--ease-snappy) both; }
  .log-row.fresh .log-msg { animation: log-arrive-text 700ms var(--ease-snappy) both; animation-delay: inherit; }
  @keyframes log-arrive { 0% { background: color-mix(in srgb, var(--accent-green) 14%, transparent); } 100% { background: transparent; } }
  @keyframes log-arrive-text { 0% { transform: translateX(-4px); opacity: 0; } 100% { transform: translateX(0); } }
  @media (prefers-reduced-motion: reduce) { .log-row.fresh, .log-row.fresh .log-msg { animation: none; } .log-hover-pill, .log-active-pill { transition: none; } }
  .log-unseen { position: absolute; left: 50%; top: 10px; transform: translateX(-50%); display: inline-flex; align-items: center; gap: 5px; padding: 3px 10px; border-radius: 9999px; border: 1px solid var(--border-default); background: var(--bg-stage); color: var(--text-primary); font-family: var(--font-ui-mono, var(--font-mono, monospace)); font-size: 11px; cursor: pointer; z-index: 10; animation: unseen-in 220ms var(--ease-snappy) both; transition: border-color 100ms ease, background 100ms ease; }
  .log-unseen.bottom { top: auto; bottom: 10px; }
  .log-unseen:hover { border-color: var(--border-focus); background: var(--bg-element); }
  @keyframes unseen-in { from { opacity: 0; transform: translate(-50%, -4px); } to { opacity: 1; transform: translate(-50%, 0); } }
</style>
