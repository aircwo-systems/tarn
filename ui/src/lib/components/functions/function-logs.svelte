<script lang="ts">
  import { untrack } from "svelte";
  import { fetchLogEvents } from "#lib/api";
  import type { LogEvent } from "#lib/types";

  let { functionName = "", logGroup, revision = 0, limit = 10 }: {
    functionName?: string; logGroup?: string; revision?: number; limit?: number;
  } = $props();

  let events = $state<LogEvent[]>([]);
  let loading = $state(true);
  const group = $derived(logGroup ?? `/aws/lambda/${functionName}`);
  let lastGroup = "";

  $effect(() => {
    const name = group;
    void revision;
    const ctrl = new AbortController();
    untrack(() => {
      if (name !== lastGroup) { lastGroup = name; events = []; }
      loading = events.length === 0;
    });
    fetchLogEvents(name, { limit, order: "desc" }, ctrl.signal)
      .then((res) => (events = res.events ?? []))
      .catch(() => { if (!ctrl.signal.aborted) events = []; })
      .finally(() => { if (!ctrl.signal.aborted) loading = false; });
    return () => ctrl.abort();
  });

  const clock = (ts: string) => { const d = new Date(ts); return Number.isNaN(d.getTime()) ? "" : d.toLocaleTimeString([], { hour12: false }); };
  const href = (e: LogEvent) => {
    const qs = new URLSearchParams({ groups: group, ts: e.timestamp });
    if (e.streamName) qs.set("stream", e.streamName);
    return `#logs?${qs}`;
  };
</script>

{#if loading}
  <div class="skeleton">{#each Array(4) as _, i (i)}<span style:width="{70 - i * 12}%"></span>{/each}</div>
{:else if !events.length}
  <p class="empty">No log lines in <code>{group}</code> yet.</p>
{:else}
  <ol class="lines">
    {#each events as e, i (e.timestamp + i)}
      <li><a class="line" data-level={(e.level || "info").toLowerCase()} href={href(e)}><span class="ts">{clock(e.timestamp)}</span><span class="msg">{e.message}</span></a></li>
    {/each}
  </ol>
{/if}

<style>
  .empty { font-size: 11.5px; color: var(--text-tertiary); }
  code { font-family: var(--font-mono, ui-monospace, monospace); font-size: 11px; color: var(--text-secondary); }
  .lines { display: flex; flex-direction: column; gap: 1px; }
  .line { --lvl: transparent; position: relative; display: flex; gap: 12px; padding: 4px 10px; border-radius: 6px; text-decoration: none; font: 11.5px/1.5 var(--font-mono, ui-monospace, monospace); }
  .line::before { content: ""; position: absolute; left: 3px; top: 6px; bottom: 6px; width: 2px; border-radius: 2px; background: var(--lvl); }
  .line:hover { background: var(--bg-element-hover); }
  .line[data-level="error"], .line[data-level="fatal"] { --lvl: var(--accent-red); }
  .line[data-level="warn"], .line[data-level="warning"] { --lvl: var(--accent-amber); }
  .ts { flex-shrink: 0; color: var(--text-tertiary); font-variant-numeric: tabular-nums; }
  .msg { min-width: 0; color: var(--text-secondary); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .line:hover .msg { color: var(--text-primary); }
  [data-level="error"] .msg, [data-level="fatal"] .msg { color: var(--accent-red); }
  .skeleton { display: flex; flex-direction: column; gap: 8px; padding: 4px 10px; }
  .skeleton span { height: 10px; border-radius: 4px; background: var(--bg-element); animation: tarnPulse 1.4s ease-in-out infinite; }
</style>
