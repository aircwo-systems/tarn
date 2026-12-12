<script lang="ts">
  import { untrack } from "svelte";
  import { ArrowUpRightIcon, CaretDownIcon } from "phosphor-svelte";
  import RcTonePill, { type Tone } from "#lib/components/rack/rc-tone-pill.svelte";
  import FormattedMessageViewer from "#lib/components/common/formatted-message-viewer.svelte";
  import { formatJSONForViewer } from "#lib/json-format";
  import type { StateMachineExecutionSummary, StateMachineEventSummary } from "#lib/types";

  let { execution }: { execution: StateMachineExecutionSummary } = $props();

  type IterGroup = { index: number; label: string; status: "succeeded" | "failed" | "running"; events: StateMachineEventSummary[]; start?: string; end?: string; error?: string };

  const events = $derived(execution.events ?? []);
  const model = $derived.by(() => {
    const groups = new Map<number, IterGroup>(), order: number[] = [], top: StateMachineEventSummary[] = [];
    let firstIterId = Infinity;
    for (const ev of events) {
      const it = typeof ev.details?.iteration === "number" ? (ev.details.iteration as number) : null;
      if (it === null) { top.push(ev); continue; }
      firstIterId = Math.min(firstIterId, ev.id);
      let g = groups.get(it);
      if (!g) { g = { index: it, label: `Item ${it}`, status: "running", events: [] }; groups.set(it, g); order.push(it); }
      if (ev.type === "MapIterationStarted") {
        const cid = (ev.details?.input as Record<string, unknown> | undefined)?.certificateId;
        if (typeof cid === "string" && cid) g.label = cid;
        g.start = ev.timestamp; continue;
      }
      if (ev.type === "MapIterationSucceeded") { g.status = "succeeded"; g.end = ev.timestamp; continue; }
      if (ev.type === "MapIterationFailed") { g.status = "failed"; g.end = ev.timestamp; if (typeof ev.details?.error === "string") g.error = ev.details.error; continue; }
      g.events.push(ev);
      if (ev.type.includes("Failed")) g.status = "failed";
    }
    return { pre: top.filter((e) => e.id < firstIterId), post: top.filter((e) => e.id >= firstIterId), groups: order.sort((a, b) => a - b).map((i) => groups.get(i)!) };
  });

  const hasGroups = $derived(model.groups.length > 0);
  const groupStats = $derived({ total: model.groups.length, ok: model.groups.filter((g) => g.status === "succeeded").length, failed: model.groups.filter((g) => g.status === "failed").length });

  let viewMode = $state<"grouped" | "full">("grouped"), openGroups = $state<Set<number>>(new Set());
  const executionArn = $derived(execution.arn);
  $effect(() => {
    void executionArn; viewMode = "grouped";
    openGroups = new Set(untrack(() => model.groups).filter((g) => g.status === "failed").map((g) => g.index));
  });

  function toggleGroup(i: number) { const n = new Set(openGroups); if (n.has(i)) n.delete(i); else n.add(i); openGroups = n; }
  const groupTone = (s: IterGroup["status"]): Tone => (s === "succeeded" ? "green" : s === "failed" ? "red" : "amber");
  const execTone = (s: string): Tone => (s === "SUCCEEDED" ? "green" : s === "RUNNING" ? "amber" : ["FAILED", "TIMED_OUT", "ABORTED"].includes(s) ? "red" : "neutral");
  const detailStr = (ev: StateMachineEventSummary, k: string) => (typeof ev.details?.[k] === "string" ? (ev.details[k] as string) : "");
  const traceHash = $derived(execution.traceId ? `xray?trace=${encodeURIComponent(execution.traceId)}` : null);
  const outputFormatted = $derived(execution.output ? formatJSONForViewer(execution.output) : null);
  const navigate = (hash: string) => { window.location.hash = hash; };

  function groupDuration(g: IterGroup): string {
    const a = g.start ?? g.events[0]?.timestamp, b = g.end ?? g.events.at(-1)?.timestamp;
    if (!a || !b) return "";
    const ms = new Date(b).getTime() - new Date(a).getTime();
    return !Number.isFinite(ms) || ms < 0 ? "" : ms < 1000 ? `${ms}ms` : `${(ms / 1000).toFixed(1)}s`;
  }
  function lambdaLogHash(ev: StateMachineEventSummary): string | null {
    const group = detailStr(ev, "logGroup");
    if (!group) return null;
    const qs = new URLSearchParams({ group }), stream = detailStr(ev, "logStream");
    if (stream) qs.set("stream", stream);
    if (ev.timestamp) qs.set("ts", ev.timestamp);
    return `logs?${qs}`;
  }
  const EVENT_LABELS: Record<string, string> = {
    ExecutionStarted: "Execution started", ExecutionSucceeded: "Execution succeeded", ExecutionFailed: "Execution failed",
    ExecutionAborted: "Execution aborted", ExecutionTimedOut: "Execution timed out",
    LambdaFunctionScheduled: "Lambda scheduled", LambdaFunctionSucceeded: "Lambda succeeded", LambdaFunctionFailed: "Lambda failed",
  };
  const eventLabel = (ev: StateMachineEventSummary) => {
    const sn = detailStr(ev, "name") || detailStr(ev, "stateName");
    return ev.type.endsWith("StateEntered") ? `Entered ${sn}`.trim() : ev.type.endsWith("StateExited") ? `Exited ${sn}`.trim() : (EVENT_LABELS[ev.type] ?? ev.type);
  };
  const eventTag = (t: string): { label: string; tone: Tone } => (/Failed|TimedOut|Aborted/.test(t) ? { label: "err", tone: "red" } : t.includes("Succeeded") ? { label: "ok", tone: "green" } : /Scheduled|Started|StateEntered$/.test(t) ? { label: "run", tone: "amber" } : { label: "···", tone: "neutral" });
  const compactTime = (v?: string) => {
    if (!v) return "";
    const d = new Date(v);
    if (Number.isNaN(d.getTime())) return v;
    const p = (n: number, w = 2) => String(n).padStart(w, "0");
    return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}.${p(d.getMilliseconds(), 3)}`;
  };
</script>

<div class="flex flex-col gap-3 font-mono text-[12px]">
  <div class="flex items-center gap-2 min-w-0">
    <span class="min-w-0 flex-1 truncate text-[var(--text-primary)]" title={execution.name}>{execution.name}</span>
    <RcTonePill tone={execTone(execution.status)}>{execution.status.toLowerCase()}</RcTonePill>
  </div>

  {#if execution.error}
    <div class="border border-[color-mix(in_srgb,var(--accent-red)_30%,transparent)] bg-[color-mix(in_srgb,var(--accent-red)_5%,transparent)] rounded-lg px-2.5 py-2">
      <p class="font-sans text-[12px] font-semibold text-[var(--accent-red)]">{execution.error}</p>
      {#if execution.cause}<p class="mt-1 whitespace-pre-wrap break-all text-[11px] text-[var(--text-secondary)]">{execution.cause}</p>{/if}
    </div>
  {/if}

  {#if execution.output}
    <div class="flex flex-col gap-1.5">
      <p class="text-[10.5px] tracking-wider uppercase text-[var(--text-tertiary)]">Output</p>
      <FormattedMessageViewer raw={execution.output} formatted={outputFormatted?.formatted} formattedHtml={outputFormatted?.formattedHtml} formattedLabel="JSON" rawLabel="Raw" formattedContentClass="text-[11px] text-foreground" rawContentClass="text-[11px] text-muted-foreground" formattedMaxHeightClass="max-h-100" rawMaxHeightClass="max-h-100" />
    </div>
  {/if}

  <div class="flex flex-col gap-1.5 min-w-0">
    <div class="flex items-center justify-between gap-2">
      <p class="text-[10.5px] tracking-wider uppercase text-[var(--text-tertiary)]">History</p>
      <div class="flex items-center gap-2.5">
        {#if hasGroups}<button type="button" onclick={() => (viewMode = viewMode === "grouped" ? "full" : "grouped")} class="inline-flex items-center gap-1 text-[10.5px] text-[var(--text-tertiary)] hover:text-[var(--text-primary)]" title={viewMode === "grouped" ? "Show the full raw event history" : "Group events by certificate"}>{viewMode === "grouped" ? "Full history" : "Grouped"}</button>{/if}
        {#if traceHash}<button type="button" onclick={() => navigate(traceHash)} class="inline-flex items-center gap-1 text-[10.5px] text-[var(--accent-green)] opacity-85 hover:opacity-100" title="View this execution in Traces"><ArrowUpRightIcon size={10} />Traces</button>{/if}
      </div>
    </div>

    {#snippet eventRow(ev: StateMachineEventSummary)}
      {@const logHash = lambdaLogHash(ev)}
      {@const tag = eventTag(ev.type)}
      {@const detail = detailStr(ev, "resource") || detailStr(ev, "error")}
      {@const reqId = detailStr(ev, "requestId")}
      <li class="ev" data-tone={tag.tone}>
        <span class="ev-tick" aria-hidden="true"></span>
        <span class="shrink-0 text-[11px] text-[var(--text-tertiary)] tabular-nums select-none">{compactTime(ev.timestamp)}</span>
        <span class="ev-tag">{tag.label}</span>
        <span class="ev-msg" title={detail || eventLabel(ev)}>{eventLabel(ev)}{#if detail}<span class="text-[var(--text-tertiary)] opacity-70 ml-2">{detail}</span>{/if}</span>
        {#if logHash}<button type="button" onclick={() => navigate(logHash)} class="ev-link" title={reqId ? `View invoked logs (RequestId ${reqId})` : "View invoked logs"}><ArrowUpRightIcon size={9} />logs</button>{/if}
      </li>
    {/snippet}

    {#if !events.length}<p class="rc-empty font-sans">No history recorded for this execution.</p>
    {:else if viewMode === "grouped" && hasGroups}
      <p class="text-[10.5px] text-[var(--text-tertiary)]">{groupStats.total} certificate{groupStats.total === 1 ? "" : "s"} · {groupStats.ok} ok{groupStats.failed ? ` · ${groupStats.failed} failed` : ""}</p>
      {#if model.pre.length}<ol class="flex flex-col">{#each model.pre as ev (ev.id)}{@render eventRow(ev)}{/each}</ol>{/if}
      <ul class="flex flex-col gap-1">
        {#each model.groups as g (g.index)}
          {@const open = openGroups.has(g.index)}
          {@const dur = groupDuration(g)}
          <li class="border border-[var(--border-subtle)] rounded-lg overflow-hidden">
            <button type="button" onclick={() => toggleGroup(g.index)} class="group-head" aria-expanded={open}>
              <span class="ev-tick !top-[11px]" data-tone={groupTone(g.status)} aria-hidden="true"></span>
              <span class="flex-1 min-w-0 truncate text-[var(--text-primary)]" title={g.label}>{g.label}</span>
              <span class="shrink-0 text-[10px] text-[var(--text-tertiary)] tabular-nums">{g.events.length} steps</span>
              {#if dur}<span class="shrink-0 text-[10px] text-[var(--text-tertiary)] tabular-nums">{dur}</span>{/if}
              <RcTonePill tone={groupTone(g.status)}>{g.status}</RcTonePill>
              <span class="shrink-0 inline-flex text-[var(--text-tertiary)] transition-transform" class:rotate-180={open}><CaretDownIcon size={11} /></span>
            </button>
            {#if open}
              <ol class="flex flex-col border-t border-[var(--border-subtle)] pt-0.5 pb-1 pl-2">
                {#each g.events as ev (ev.id)}{@render eventRow(ev)}{/each}
                {#if g.error}<li class="ev" data-tone="red"><span class="ev-tick" aria-hidden="true"></span><span class="ev-tag">err</span><span class="ev-msg">{g.error}</span></li>{/if}
              </ol>
            {/if}
          </li>
        {/each}
      </ul>
      {#if model.post.length}<ol class="flex flex-col">{#each model.post as ev (ev.id)}{@render eventRow(ev)}{/each}</ol>{/if}
    {:else}
      <ol class="flex flex-col">{#each events as ev (ev.id)}{@render eventRow(ev)}{/each}</ol>
    {/if}
  </div>
</div>

<style>
  .ev { position: relative; display: flex; align-items: center; gap: 8px; min-height: 24px; padding: 3px 6px 3px 14px; border-radius: 4px; white-space: nowrap; }
  .ev:hover, .group-head:hover { background: var(--bg-element-hover); }
  .ev-tick { position: absolute; left: 5px; top: 9px; width: 2px; height: 6px; border-radius: 2px; background: transparent; }
  .ev[data-tone="red"] .ev-tick, .ev-tick[data-tone="red"] { background: var(--accent-red); }
  .ev[data-tone="amber"] .ev-tick, .ev-tick[data-tone="amber"] { background: var(--accent-amber); }
  .ev-tick[data-tone="green"] { background: var(--accent-green); }
  .ev-tag { width: 30px; flex-shrink: 0; font-size: 10px; font-weight: 600; color: var(--text-tertiary); user-select: none; }
  .ev[data-tone="green"] .ev-tag { color: var(--accent-green); opacity: 0.8; }
  .ev[data-tone="amber"] .ev-tag { color: var(--accent-amber); }
  .ev[data-tone="red"] .ev-tag { color: var(--accent-red); }
  .ev-msg { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; color: var(--text-primary); opacity: 0.82; }
  .ev[data-tone="red"] .ev-msg { color: var(--accent-red); opacity: 0.9; }
  .ev:hover .ev-msg { opacity: 1; }
  .ev-link { flex-shrink: 0; display: inline-flex; align-items: center; gap: 3px; font-size: 10px; color: var(--text-tertiary); opacity: 0; }
  .ev:hover .ev-link, .ev-link:focus-visible { opacity: 1; }
  .ev-link:hover { color: var(--accent-green); }
  .group-head { position: relative; display: flex; align-items: center; gap: 8px; width: 100%; padding: 5px 8px 5px 14px; text-align: left; }
</style>
