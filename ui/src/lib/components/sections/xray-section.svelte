<script lang="ts">
  import {
    DetectiveIcon, ArrowUpRightIcon, FlaskIcon, CaretRightIcon, SidebarSimpleIcon,
    ArrowsClockwiseIcon, DatabaseIcon, LightningIcon, XIcon,
  } from "phosphor-svelte";
  import { fade, slide } from "svelte/transition";
  import { runEventBridgeRace, tryOperation, type TryOperationResponse } from "#lib/api";
  import { getDashboard, refresh } from "#lib/state.svelte";
  import type { RequestTrace, TraceSpan } from "#lib/types";
  import FormattedMessageViewer from "#lib/components/common/formatted-message-viewer.svelte";
  import { formatJSONForViewer } from "#lib/json-format";
  import {
    SUB_SPAN_KINDS, spanColor, spanKindLabel, formatMs, buildServiceFlow, buildWaterfall,
    formatSpanDuration, orderSpans, worstSpanStatus, traceTitle,
  } from "#lib/trace-utils";
  import SectionHeader from "./section-header.svelte";

  let {
    initialTraceId = "", sidebarCollapsed = false, onToggleSidebar = () => {}, onNavigate = (_tab: string) => {},
  }: {
    initialTraceId?: string; sidebarCollapsed?: boolean; onToggleSidebar?: () => void; onNavigate?: (tab: string) => void;
  } = $props();

  const dashboard = getDashboard();
  const traces = $derived(dashboard.data?.recentTraces ?? []);
  const eventBridgeRules = $derived(dashboard.data?.eventBridgeRules ?? []);
  const redisViewerEnabled = $derived(dashboard.data?.config?.redisViewerEnabled ?? false);

  interface TraceFlow extends RequestTrace { rawTraces: RequestTrace[]; traceCount: number; }

  let selectedTraceId = $state<string | null>(null);
  let openSpan = $state<number | null>(null);
  let replayRunning = $state(false);
  let replayError = $state<string | null>(null);
  let replayResult = $state<TryOperationResponse | null>(null);
  let searchQuery = $state("");
  let raceRuleName = $state("");
  let raceRuns = $state(20);
  let raceRunning = $state(false);
  let raceSessionFilter = $state("");
  let raceMessage = $state("");
  let racePanelOpen = $state(false);

  $effect(() => { void selectedTraceId; openSpan = null; replayResult = null; replayError = null; });

  function focusSpan(i: number) {
    openSpan = i;
    requestAnimationFrame(() => document.getElementById(`span-row-${i}`)?.scrollIntoView({ block: "nearest", behavior: "smooth" }));
  }

  // Trace list column resize/collapse
  const LIST_MIN = 220, LIST_MAX = 440, LIST_DEFAULT = 288, LIST_COLLAPSE_THRESHOLD = 140;
  let traceListWidth = $state(LIST_DEFAULT);
  let traceListCollapsed = $state(false);
  let listResizing = $state(false);
  let releaseToCollapseList = $state(false);
  let listHandleY = $state<number | null>(null);
  let listDragMoved = false, listDragStartX = 0, listDragStartWidth = 0;

  function onListResizeMove(e: PointerEvent) {
    const next = listDragStartWidth + (e.clientX - listDragStartX);
    if (Math.abs(e.clientX - listDragStartX) > 3) listDragMoved = true;
    releaseToCollapseList = next < LIST_COLLAPSE_THRESHOLD;
    if (releaseToCollapseList) return;
    if (traceListCollapsed) traceListCollapsed = false;
    traceListWidth = Math.round(Math.max(LIST_MIN, Math.min(LIST_MAX, next)));
  }

  function stopListResize() {
    listResizing = false;
    document.body.classList.remove("is-resizing");
    window.removeEventListener("pointermove", onListResizeMove);
    window.removeEventListener("pointerup", stopListResize);
    if (releaseToCollapseList) traceListCollapsed = true;
    else if (!listDragMoved) traceListCollapsed = !traceListCollapsed;
    releaseToCollapseList = false;
  }

  function startListResize(e: PointerEvent) {
    if (e.button !== 0) return;
    e.preventDefault();
    listResizing = true; releaseToCollapseList = false; listDragMoved = false;
    listDragStartX = e.clientX;
    listDragStartWidth = traceListCollapsed ? 0 : traceListWidth;
    document.body.classList.add("is-resizing");
    window.addEventListener("pointermove", onListResizeMove);
    window.addEventListener("pointerup", stopListResize);
  }

  function trackListHandle(e: PointerEvent) {
    const rect = (e.currentTarget as HTMLElement).getBoundingClientRect();
    listHandleY = Math.max(28, Math.min(rect.height - 28, e.clientY - rect.top));
  }

  $effect(() => () => {
    window.removeEventListener("pointermove", onListResizeMove);
    window.removeEventListener("pointerup", stopListResize);
    document.body.classList.remove("is-resizing");
  });

  const RACE_PRESETS = [10, 20, 50];
  const COMPUTE_SPAN_KINDS = ["lambda", "ecs"];
  const INFRA_KINDS = new Set(["queue", "dlq", "topic", "eventbridge", "s3", "dynamodb"]);
  const EXTERNAL_LINK_KINDS = new Set(["http", "https", "tcp"]);
  const EVIDENCE_LABELS: Record<string, string> = { env: "env var", secret: "secret" };
  const EMPTY_LEGEND: [string, string][] = [
    ["API Gateway", "var(--color-red)"], ["Lambda", "var(--color-accent)"], ["SQS / DLQ", "var(--color-amber)"],
    ["SNS", "var(--color-primary)"], ["EventBridge", "var(--color-blue)"], ["Secrets / DB", "var(--color-blue)"],
  ];

  const traceRaceSession = (t: RequestTrace) => t.spans.find((s) => s.kind === "eventbridge")?.meta?.raceSession ?? "";
  const traceCoreSpans = (t: RequestTrace) => t.spans.filter((s) => !SUB_SPAN_KINDS.has(s.kind.toLowerCase()));
  const traceSourceLabel = (t: RequestTrace) => t.spans.find((s) => s.kind.toLowerCase() === "external")?.name?.trim() ?? "";
  const traceComputeName = (t: RequestTrace) => {
    for (const kind of COMPUTE_SPAN_KINDS) {
      const m = t.spans.find((s) => s.kind.toLowerCase() === kind);
      if (m) return m.name;
    }
    return "";
  };
  const queueReceiveCount = (t: RequestTrace) => {
    const parsed = Number.parseInt(t.spans.find((s) => s.kind.toLowerCase() === "queue")?.meta?.receiveCount ?? "", 10);
    return Number.isFinite(parsed) ? parsed : 0;
  };
  const sameQueueLambdaAttempt = (a: RequestTrace, b: RequestTrace) => {
    const aq = a.spans.find((s) => s.kind.toLowerCase() === "queue")?.name ?? "";
    const bq = b.spans.find((s) => s.kind.toLowerCase() === "queue")?.name ?? "";
    const ac = traceComputeName(a);
    return !!aq && aq === bq && !!ac && ac === traceComputeName(b);
  };

  function compactTraceSpans(spans: TraceSpan[]): TraceSpan[] {
    const out: TraceSpan[] = [];
    for (const span of spans) {
      const prev = out.at(-1);
      if (prev && !span.id && !prev.id && prev.kind === span.kind && prev.name === span.name) {
        prev.durationMs = Math.max(prev.durationMs, span.durationMs);
        prev.status = worstSpanStatus(prev.status, span.status);
        if (span.meta) prev.meta = { ...(prev.meta ?? {}), ...span.meta };
      } else out.push({ ...span, meta: span.meta ? { ...span.meta } : undefined });
    }
    return out;
  }

  function appendTraceFlow(flow: TraceFlow, next: RequestTrace): TraceFlow {
    const flowStart = new Date(flow.startedAt).getTime();
    const flowEnd = Math.max(...flow.rawTraces.map((t) => new Date(t.startedAt).getTime() + t.durationMs));
    const nextEnd = new Date(next.startedAt).getTime() + next.durationMs;
    return {
      ...flow,
      correlationId: flow.correlationId ?? next.correlationId ?? flow.id,
      durationMs: Math.max(flowEnd, nextEnd) - flowStart,
      status: Math.max(flow.status, next.status),
      spans: compactTraceSpans([...flow.spans, ...next.spans]),
      rawTraces: [...flow.rawTraces, next],
      traceCount: flow.traceCount + 1,
    };
  }

  function shouldChainTrace(flow: TraceFlow, cand: RequestTrace): boolean {
    if (flow.accountId || cand.accountId) return flow.id === cand.id;
    if (flow.correlationId && cand.correlationId && flow.correlationId === cand.correlationId) {
      return !(queueReceiveCount(cand) > 1 && flow.rawTraces.some((t) => sameQueueLambdaAttempt(t, cand)));
    }
    const candStart = new Date(cand.startedAt).getTime();
    const flowStart = new Date(flow.startedAt).getTime();
    const flowEnd = Math.max(...flow.rawTraces.map((t) => new Date(t.startedAt).getTime() + t.durationMs));
    if (candStart < flowStart - 250 || candStart - flowEnd > 5000) return false;
    const flowRace = traceRaceSession(flow);
    if (flowRace && flowRace === traceRaceSession(cand)) return true;
    const term = traceCoreSpans(flow).at(-1) ?? flow.spans.at(-1);
    const entry = traceCoreSpans(cand)[0] ?? cand.spans[0];
    if (!term || !entry) return false;
    const fk = term.kind.trim().toLowerCase();
    return INFRA_KINDS.has(fk) && fk === entry.kind.trim().toLowerCase() && term.name === entry.name;
  }

  function chainTraceFlows(input: RequestTrace[]): TraceFlow[] {
    const sorted = [...input].sort((a, b) => new Date(a.startedAt).getTime() - new Date(b.startedAt).getTime());
    const used = new Set<string>();
    const flows: TraceFlow[] = [];
    for (const trace of sorted) {
      if (used.has(trace.id)) continue;
      let flow: TraceFlow = {
        ...trace, correlationId: trace.correlationId ?? trace.id,
        spans: trace.spans.map((s) => ({ ...s, meta: s.meta ? { ...s.meta } : undefined })),
        rawTraces: [trace], traceCount: 1,
      };
      used.add(trace.id);
      for (let appended = true; appended;) {
        appended = false;
        for (const cand of sorted) {
          if (used.has(cand.id) || !shouldChainTrace(flow, cand)) continue;
          used.add(cand.id);
          flow = appendTraceFlow(flow, cand);
          appended = true;
          break;
        }
      }
      flows.push(flow);
    }
    return flows.sort((a, b) => new Date(b.startedAt).getTime() - new Date(a.startedAt).getTime());
  }

  const raceSessions = $derived([...new Set(traces.map(traceRaceSession).filter(Boolean))]);
  const traceFlows = $derived(chainTraceFlows(traces));

  const raceSessionSummaries = $derived(
    raceSessions.map((session) => {
      const sFlows = traceFlows.filter((f) => traceRaceSession(f) === session);
      const durs = sFlows.map((f) => f.durationMs).sort((a, b) => a - b);
      return {
        session, count: sFlows.length,
        successCount: sFlows.filter((f) => f.status < 400).length,
        p95Ms: durs.length > 0 ? durs[Math.min(durs.length - 1, Math.floor(durs.length * 0.95))] : 0,
      };
    }).sort((a, b) => b.count - a.count),
  );

  $effect(() => {
    if ((!raceRuleName && eventBridgeRules.length > 0) || (raceRuleName && !eventBridgeRules.some((r) => r.name === raceRuleName))) {
      raceRuleName = eventBridgeRules[0]?.name ?? "";
    }
  });
  $effect(() => { if (raceSessionFilter && !raceSessions.includes(raceSessionFilter)) raceSessionFilter = ""; });
  $effect(() => {
    if (!initialTraceId) return;
    const matched = traceFlows.find((t) => t.id === initialTraceId || t.rawTraces.some((r) => r.id === initialTraceId));
    if (matched) selectedTraceId = matched.id;
  });

  const filteredTraces = $derived(
    traceFlows.filter((t) => {
      if (raceSessionFilter && traceRaceSession(t) !== raceSessionFilter) return false;
      const q = searchQuery.trim().toLowerCase();
      if (!q) return true;
      return [t.path, t.method, t.gatewayName, t.id, traceRaceSession(t)].some((v) => (v ?? "").toLowerCase().includes(q)) ||
        t.spans.some((s) => s.name.toLowerCase().includes(q) || s.kind.toLowerCase().includes(q));
    }),
  );

  const effectiveId = $derived(filteredTraces.some((t) => t.id === selectedTraceId) ? selectedTraceId : (filteredTraces[0]?.id ?? null));
  const selectedTrace = $derived(filteredTraces.find((t) => t.id === effectiveId) ?? null);
  const traceSpans = $derived(selectedTrace ? orderSpans(selectedTrace.spans) : []);
  const traceFlow = $derived(buildServiceFlow(traceSpans));
  const traceRows = $derived(selectedTrace ? buildWaterfall(traceSpans, selectedTrace.durationMs, selectedTrace.startedAt) : []);

  const replayGatewayId = $derived.by(() => {
    if (!selectedTrace) return null;
    if (selectedTrace.gatewayId) return selectedTrace.gatewayId;
    const gws = dashboard.data?.gateways ?? [];
    if (selectedTrace.gatewayName) { const m = gws.find((g) => g.name === selectedTrace.gatewayName); if (m) return m.apiId; }
    if (selectedTrace.path) { const m = gws.find((g) => g.routeKeys?.some((rk) => rk.includes(selectedTrace.path!))); if (m) return m.apiId; }
    return gws.length === 1 && selectedTrace.method && selectedTrace.path ? gws[0].apiId : null;
  });
  const canReplayTrace = $derived(Boolean(selectedTrace?.method && selectedTrace?.path && replayGatewayId));

  async function handleReplayTrace() {
    if (!selectedTrace?.method || !selectedTrace?.path || !replayGatewayId) return;
    replayRunning = true; replayError = null; replayResult = null;
    try { replayResult = await tryOperation(replayGatewayId, { method: selectedTrace.method, path: selectedTrace.path }); }
    catch (err) { replayError = err instanceof Error ? err.message : "Replay failed"; }
    finally { replayRunning = false; }
  }

  const errorCount = $derived(traceFlows.filter((t) => t.status >= 500).length);
  const clientErrorCount = $derived(traceFlows.filter((t) => t.status >= 400 && t.status < 500).length);
  const avgMs = $derived(traceFlows.length > 0 ? Math.round(traceFlows.reduce((s, t) => s + t.durationMs, 0) / traceFlows.length) : 0);
  const p95Ms = $derived(traceFlows.length >= 5 ? [...traceFlows].sort((a, b) => a.durationMs - b.durationMs)[Math.floor(traceFlows.length * 0.95)].durationMs : 0);

  function timeAgo(iso: string): string {
    const diff = Date.now() - new Date(iso).getTime();
    if (diff < 2000) return "just now";
    if (diff < 60_000) return `${Math.floor(diff / 1000)}s ago`;
    if (diff < 3_600_000) return `${Math.floor(diff / 60_000)}m ago`;
    return new Date(iso).toLocaleTimeString();
  }

  async function launchRace() {
    if (!raceRuleName) { raceMessage = "Pick an EventBridge rule first."; return; }
    raceRunning = true; raceMessage = "";
    try {
      const runs = Math.max(1, Math.min(500, raceRuns));
      const result = await runEventBridgeRace(raceRuleName, runs, Math.max(1, Math.min(100, Math.ceil(runs / 5))));
      raceSessionFilter = result.sessionId;
      raceMessage = `Race ${result.sessionId}: ${result.successful}/${result.runs} successful`;
      await refresh();
    } catch (err) { raceMessage = err instanceof Error ? err.message : "Race run failed"; }
    finally { raceRunning = false; }
  }

  function logGroupForSpan(span: TraceSpan): string | null {
    if (span.meta?.logGroup) return span.meta.logGroup;
    const k = span.kind.toLowerCase();
    return k === "lambda" ? `/aws/lambda/${span.name}` : k === "ecs" ? `/ecs/${span.meta?.taskDefinitionFamily || span.name}` : null;
  }

  function viewInLogs(span: TraceSpan, traceStartedAt?: string) {
    const group = logGroupForSpan(span);
    if (!group) return;
    window.location.hash = `logs?group=${encodeURIComponent(group)}${traceStartedAt ? `&ts=${encodeURIComponent(traceStartedAt)}` : ""}`;
  }

  const traceAccentColor = (s: number) => s >= 500 ? "var(--accent-red)" : s >= 400 ? "var(--accent-amber)" : "var(--text-primary)";
  const statusBadgeClass = (s: number) => s >= 500 ? "status-error" : s >= 400 ? "status-warn" : "status-ok";
  const spanBadge = (span: TraceSpan) =>
    span.status === "error" ? { label: "✕ error", colorClass: "tx-error" }
    : span.status === "client_error" ? { label: "⚠ warn", colorClass: "tx-warn" }
    : { label: "✓ ok", colorClass: "tx-ok" };

  const potentialCalls = $derived.by(() => {
    if (!selectedTrace) return [];
    const fns = new Set(selectedTrace.spans.filter((s) => s.kind.toLowerCase() === "lambda").map((s) => s.name));
    if (fns.size === 0) return [];
    return (dashboard.data?.connections ?? []).filter((c) => fns.has(c.sourceFunction) && EXTERNAL_LINK_KINDS.has(c.targetKind.toLowerCase()));
  });

  // Flow SVG geometry
  const NODE_W = 116, NODE_H = 58, ARROW_LEN = 40, PAD_X = 20, PAD_Y = 26, FLOW_CH = NODE_H + PAD_Y * 2, nodeCY = PAD_Y + NODE_H / 2;
  const flowCW = (n: number) => PAD_X * 2 + n * NODE_W + Math.max(0, n - 1) * ARROW_LEN;
  const nodeX = (i: number) => PAD_X + i * (NODE_W + ARROW_LEN) + NODE_W / 2;
  const flowLabel = (name: string) => name.length > 20 ? `${name.slice(0, 9)}…${name.slice(-10)}` : name;
</script>

<div class="xray space-y-4">
  <div class="space-y-3">
    <SectionHeader title="Traces" description="End-to-end request flow visualiser." {sidebarCollapsed} {onToggleSidebar}>
      {#snippet actions()}
        <div class="flex flex-wrap items-center gap-4 font-mono text-[11px] tx-tertiary">
          <span class="tx-tertiary">{traceFlows.length} flow{traceFlows.length !== 1 ? "s" : ""}</span>
          {#if traceFlows.length !== traces.length}<span class="tx-tertiary opacity-70">from {traces.length} traces</span>{/if}
          {#if errorCount > 0}<span class="tx-error">{errorCount} 5xx</span>{/if}
          {#if clientErrorCount > 0}<span class="tx-warn">{clientErrorCount} 4xx</span>{/if}
          {#if traces.length > 0}<span class="tx-tertiary">avg {formatMs(avgMs)}</span>{/if}
          {#if p95Ms > 0}<span class="tx-tertiary">p95 {formatMs(p95Ms)}</span>{/if}
          <button type="button" class="pill pill-btn race-toggle" class:is-active={racePanelOpen} onclick={() => (racePanelOpen = !racePanelOpen)}>
            <FlaskIcon size={11} /> Race
          </button>
        </div>
      {/snippet}
    </SectionHeader>

    {#if racePanelOpen}
      <div transition:slide={{ duration: 200 }}>
        <div class="race-bar">
          <select bind:value={raceRuleName} class="field min-w-48">
            <option value="">Select EventBridge rule</option>
            {#each eventBridgeRules as rule (rule.arn)}<option value={rule.name}>{rule.name}</option>{/each}
          </select>
          <div class="segmented" role="group" aria-label="Run count">
            {#each RACE_PRESETS as preset (preset)}
              <button type="button" class="segmented-opt" class:is-active={raceRuns === preset} onclick={() => (raceRuns = preset)}>×{preset}</button>
            {/each}
          </div>
          <button type="button" disabled={raceRunning || !raceRuleName} onclick={launchRace} class="pill pill-btn accent">
            {raceRunning ? "Running race..." : "Run race"}
          </button>
        </div>
        {#if raceMessage}<p class="text-[11px] tx-tertiary mt-2">{raceMessage}</p>{/if}
        {#if raceSessionSummaries.length > 0}
          <div class="race-sessions">
            {#each raceSessionSummaries as summary (summary.session)}
              {@const active = raceSessionFilter === summary.session}
              <button type="button" class="race-session-item" class:is-active={active} onclick={() => (raceSessionFilter = active ? "" : summary.session)}>
                <span class="mono race-session-id">{summary.session}</span>
                <span class="race-session-stat">{summary.successCount}/{summary.count} ok</span>
                <span class="race-session-stat tx-tertiary">p95 {formatMs(summary.p95Ms)}</span>
              </button>
            {/each}
          </div>
        {/if}
      </div>
    {/if}
  </div>

  {#if traces.length === 0}
    <div class="empty-state panel">
      <div class="empty-icon"><DetectiveIcon size={22} weight="regular" /></div>
      <div class="text-center space-y-1.5">
        <p class="text-[13px] font-semibold tx-secondary">No traces recorded yet</p>
        <p class="text-[11.5px] tx-tertiary max-w-sm leading-relaxed">
          Make HTTP requests through an API Gateway or trigger SQS event source mappings. Traces will appear here showing the full request flow through each component.
        </p>
      </div>
      <div class="empty-legend">
        {#each EMPTY_LEGEND as [label, color] (label)}
          <span class="legend-item" style="color:{color}">{label}</span>
        {/each}
      </div>
    </div>
  {:else}
    <div class="trace-split">
      <div class="trace-list-col" class:collapsed={traceListCollapsed} class:no-transition={listResizing} style:width={traceListCollapsed ? "0px" : `${traceListWidth}px`}>
        <div class="trace-search">
          <input type="text" bind:value={searchQuery} placeholder="Filter by path, method..." aria-label="Filter traces by path or method" class="field w-full" />
        </div>
        <div class="trace-list">
          {#each filteredTraces as trace (trace.id)}
            {@const logSpan = trace.spans.find((s) => logGroupForSpan(s) !== null)}
            {@const isActive = effectiveId === trace.id}
            <div class="trace-item" class:is-active={isActive} style="--accent:{traceAccentColor(trace.status)}">
              <button type="button" class="trace-row" aria-current={isActive ? "true" : undefined} onclick={() => (selectedTraceId = trace.id)}>
                <div class="flex items-center gap-2 mb-1 min-w-0">
                  <span class="text-[11px] font-mono tx-primary truncate flex-1">{traceTitle(trace)}</span>
                </div>
                <div class="flex items-center gap-1.5 text-[10px] font-mono tx-tertiary">
                  <span class={trace.status >= 500 ? "tx-error" : trace.status >= 400 ? "tx-warn" : "tx-tertiary"}>{trace.status}</span>
                  <span>·</span><span>{formatMs(trace.durationMs)}</span>
                  {#if trace.traceCount > 1}<span>·</span><span>{trace.traceCount} hops</span>{/if}
                  {#if traceSourceLabel(trace)}<span>·</span><span>from {traceSourceLabel(trace)}</span>{/if}
                  <span class="ml-auto">{timeAgo(trace.startedAt)}</span>
                </div>
                {#if traceRaceSession(trace)}<div class="mt-1"><span class="pill pill-blue">race {traceRaceSession(trace)}</span></div>{/if}
                {#if trace.traceCount > 1}<div class="mt-1"><span class="pill pill-accent">chained flow</span></div>{/if}
              </button>
              {#if trace.status >= 500 && logSpan}
                <div class="trace-context">
                  <button type="button" onclick={() => viewInLogs(logSpan, trace.startedAt)} class="context-link">
                    <ArrowUpRightIcon size={9} /> View in context
                  </button>
                </div>
              {/if}
            </div>
          {:else}
            <div class="px-3 py-8 text-center text-[11px] tx-tertiary">No matching traces</div>
          {/each}
        </div>
      </div>

      {#if !traceListCollapsed}
        <!-- svelte-ignore a11y_no_static_element_interactions -->
        <div
          class="list-resizer" class:resizing={listResizing} style:left="{traceListWidth - 3}px"
          title="Drag to resize trace list (click to collapse, double-click to reset)"
          onpointerdown={startListResize} onpointermove={trackListHandle}
          ondblclick={() => { traceListWidth = LIST_DEFAULT; traceListCollapsed = false; }}
        >
          <div class="resizer-line"></div>
          <div class="resizer-pill-handle" style:top={listHandleY === null ? undefined : `${listHandleY}px`}></div>
          {#if listResizing}
            <div class="resizer-width-badge" class:collapse-hint={releaseToCollapseList} style:top={listHandleY === null ? undefined : `${listHandleY}px`}>
              {releaseToCollapseList ? "Release to collapse" : `${traceListWidth}px`}
            </div>
          {/if}
        </div>
      {/if}

      {#if selectedTrace}
        <div class="flex-1 min-w-0 space-y-5" class:pl-4={!traceListCollapsed}>
          <div class="pb-3 border-b bd-subtle">
            <div class="flex items-center gap-3 flex-wrap min-w-0">
              {#if traceListCollapsed}
                <button type="button" class="list-open-btn" onclick={() => (traceListCollapsed = false)} title="Show trace list" aria-label="Show trace list" in:fade={{ duration: 160 }}>
                  <SidebarSimpleIcon size={14} />
                </button>
              {/if}
              {#if selectedTrace.method}<span class="pill mono">{selectedTrace.method}</span>{/if}
              <span class="font-mono text-[13px] tx-primary truncate flex-1 min-w-0">
                {selectedTrace.path || (selectedTrace.gatewayName ? `via ${selectedTrace.gatewayName}` : traceTitle(selectedTrace))}
              </span>
              {#if traceRaceSession(selectedTrace)}<span class="pill pill-blue shrink-0">race {traceRaceSession(selectedTrace)}</span>{/if}
              {#if selectedTrace.traceCount > 1}<span class="pill pill-accent shrink-0">chained {selectedTrace.traceCount} traces</span>{/if}
              {#if traceSourceLabel(selectedTrace)}<span class="pill shrink-0">from {traceSourceLabel(selectedTrace)}</span>{/if}
              <span class="pill status-pill {statusBadgeClass(selectedTrace.status)} shrink-0">{selectedTrace.status}</span>
              <span class="shrink-0 text-[11px] font-mono tx-tertiary">{formatMs(selectedTrace.durationMs)} total</span>
              <span class="shrink-0 text-[11px] font-mono tx-tertiary">{timeAgo(selectedTrace.startedAt)}</span>
              {#if canReplayTrace}
                <button type="button" class="replay-trigger-btn shrink-0" onclick={handleReplayTrace} disabled={replayRunning} title="Replay this HTTP request against API Gateway">
                  <ArrowsClockwiseIcon size={11} class={replayRunning ? "animate-spin" : ""} />
                  <span>{replayRunning ? "Replaying…" : "Replay Request"}</span>
                </button>
              {/if}
            </div>
            {#if traceSpans.length > 0}
              <div class="mt-2 text-[10px] font-mono tx-tertiary flex items-center gap-1 flex-wrap">
                {#each traceFlow.nodes as { span }, i (i)}
                  {#if i > 0}<span class="opacity-40 select-none" aria-hidden="true">→</span>{/if}
                  <span style="color: {spanColor(span.kind)}">{spanKindLabel(span.kind)}</span>
                {/each}
              </div>
            {/if}
          </div>

          {#if replayResult || replayError}
            <div class="replay-card" transition:slide={{ duration: 180 }}>
              <div class="replay-card-head">
                <div class="replay-card-meta">
                  <span class="replay-pill {replayResult && replayResult.status < 400 ? 'status-ok' : 'status-err'}">
                    {replayResult ? `${replayResult.status} ${replayResult.status < 400 ? "OK" : "Error"}` : "Error"}
                  </span>
                  <span class="replay-url">{replayResult?.url ?? (selectedTrace?.path || "")}</span>
                  {#if replayResult}<span class="replay-dur">{replayResult.durationMs}ms</span>{/if}
                </div>
                <div class="replay-card-actions">
                  <button type="button" class="tool-btn" onclick={handleReplayTrace} disabled={replayRunning}>
                    <ArrowsClockwiseIcon size={11} class={replayRunning ? "animate-spin" : ""} /> Replay again
                  </button>
                  <button type="button" class="close-btn" onclick={() => { replayResult = null; replayError = null; }} aria-label="Close replay results">
                    <XIcon size={12} />
                  </button>
                </div>
              </div>
              {#if replayError}
                <p class="replay-err">{replayError}</p>
              {:else if replayResult}
                {@const formatted = formatJSONForViewer(replayResult.body || "")}
                <div class="replay-body">
                  {#if formatted}
                    <FormattedMessageViewer raw={replayResult.body} formatted={formatted.formatted} formattedHtml={formatted.formattedHtml} formattedContentClass="text-[11px] text-muted-foreground" rawContentClass="text-[11px] text-muted-foreground" formattedMaxHeightClass="max-h-60" rawMaxHeightClass="max-h-60" />
                  {:else}
                    <pre class="replay-raw">{replayResult.body || "(empty response body)"}</pre>
                  {/if}
                </div>
              {/if}
            </div>
          {/if}

          {#if traceSpans.length > 0}
            {@const cw = flowCW(traceFlow.nodes.length)}
            <div class="panel">
              <p class="section-label">Request Flow</p>
              <div class="overflow-x-auto">
                <svg role="img" aria-label="Request flow diagram" viewBox="0 0 {cw} {FLOW_CH}" width={cw} height={FLOW_CH} style="display:block; min-height:{FLOW_CH}px">
                  {#each Array(Math.ceil(cw / 32)) as _, ix (ix)}
                    {#each Array(Math.ceil(FLOW_CH / 32)) as _, iy (iy)}
                      <circle cx={16 + ix * 32} cy={16 + iy * 32} r="0.5" class="fill-border" opacity="0.35" />
                    {/each}
                  {/each}
                  {#each traceFlow.edges as [from, to] (`${from}>${to}`)}
                    {#if to === from + 1}
                      {@const fx = nodeX(from) + NODE_W / 2}
                      {@const tx = nodeX(to) - NODE_W / 2}
                      <line x1={fx} y1={nodeCY} x2={tx - 7} y2={nodeCY} stroke="var(--color-text-faint)" stroke-width="1.5" stroke-dasharray="5 3" stroke-linecap="round" opacity="0.5" class="connector-flow" />
                      <polygon points="{tx},{nodeCY} {tx - 8},{nodeCY - 4.5} {tx - 8},{nodeCY + 4.5}" fill="var(--color-text-faint)" opacity="0.5" />
                    {:else}
                      {@const px = nodeX(from)}
                      {@const cx = nodeX(to)}
                      {@const top = nodeCY - NODE_H / 2}
                      <path d="M {px} {top} C {px} 4, {cx} 4, {cx} {top}" fill="none" stroke="var(--color-text-faint)" stroke-width="1.5" stroke-dasharray="5 3" opacity="0.6" />
                      <polygon points="{cx},{top} {cx - 4},{top - 7} {cx + 4},{top - 7}" fill="var(--color-text-faint)" />
                    {/if}
                  {/each}
                  {#each traceFlow.nodes as { span, calls }, i (i)}
                    {@const cx = nodeX(i)}
                    {@const color = spanColor(span.kind)}
                    {@const isDLQ = span.kind.toLowerCase() === "dlq"}
                    {@const hasErr = span.status === "error" || span.status === "client_error"}
                    {#if hasErr}
                      <rect x={cx - NODE_W / 2 - 4} y={nodeCY - NODE_H / 2 - 4} width={NODE_W + 8} height={NODE_H + 8} rx="12" fill="none" stroke="var(--color-red)" stroke-width="1.5" stroke-dasharray="4 2" opacity="0.55">
                        <animate attributeName="opacity" values="0.55;0.1;0.55" dur="1.8s" repeatCount="indefinite" />
                      </rect>
                    {/if}
                    <rect x={cx - NODE_W / 2} y={nodeCY - NODE_H / 2} width={NODE_W} height={NODE_H} rx="8" class="fill-bg-overlay" stroke={hasErr ? "var(--color-red)" : color} stroke-width={isDLQ || hasErr ? 1.8 : 1.2} opacity="0.93" />
                    {#if isDLQ}<rect x={cx - NODE_W / 2} y={nodeCY - NODE_H / 2} width={NODE_W} height={NODE_H} rx="8" fill="var(--color-red)" opacity="0.06" />{/if}
                    <rect x={cx - NODE_W / 2 + 8} y={nodeCY - NODE_H / 2} width={NODE_W - 16} height="2.5" rx="1" fill={color} opacity="0.7" />
                    <text x={cx} y={nodeCY - 12} text-anchor="middle" font-size="7.5" font-family="var(--font-mono)" fill={color}>{spanKindLabel(span.kind).toUpperCase()}</text>
                    <text x={cx} y={nodeCY + 2} text-anchor="middle" font-size="8.5" font-family="var(--font-mono)" class="fill-text"><title>{span.name}</title>{flowLabel(span.name)}</text>
                    <text x={cx} y={nodeCY + 16} text-anchor="middle" font-size="7" font-family="var(--font-mono)" fill={hasErr ? "var(--color-red)" : "var(--color-text-faint)"}>{formatMs(span.durationMs)}{calls > 1 ? ` · ×${calls}` : ""}{hasErr ? " ✕" : ""}</text>
                  {/each}
                </svg>
              </div>
            </div>

            <div class="flat-block">
              <p class="section-label">Timeline</p>
              <div class="tl-rows">
                {#each traceRows as { span, offsetPct, widthPct, depth }, i (i)}
                  {@const hasErr = span.status === "error" || span.status === "client_error"}
                  {@const nested = depth > 0}
                  <button
                    type="button" class="tl-row" class:selected={openSpan === i} class:nested
                    style="--accent:{hasErr ? (span.status === 'error' ? 'var(--accent-red)' : 'var(--accent-amber)') : 'var(--text-primary)'};--depth:{depth}"
                    onclick={() => (openSpan === i ? (openSpan = null) : focusSpan(i))}
                  >
                    <span class="tl-step">{nested ? "└" : i + 1}</span>
                    <span class="tl-kind" title={spanKindLabel(span.kind)} style="color:{spanColor(span.kind)}">{spanKindLabel(span.kind)}</span>
                    <span class="tl-name" class:tx-error={span.status === "error"} title={[span.service, span.meta?.operation].filter(Boolean).join(" · ") || span.name}>{span.name}</span>
                    <span class="tl-track"><span class="tl-bar" style="left:{offsetPct}%;width:{widthPct}%;background:{spanColor(span.kind)};opacity:{hasErr ? 0.85 : nested ? 0.45 : 0.6}"></span></span>
                    <span class="tl-dur">{formatSpanDuration(span)}</span>
                  </button>
                {/each}
              </div>
              <div class="tl-ruler">
                <span>0ms</span><span>{formatMs(Math.round(selectedTrace.durationMs / 2))}</span><span>{formatMs(selectedTrace.durationMs)}</span>
              </div>
            </div>

            <div class="flat-block">
              <p class="section-label">Span Details</p>
              <div class="span-rows">
                {#each traceSpans as span, i (i)}
                  {@const badge = spanBadge(span)}
                  {@const hasErr = span.status === "error" || span.status === "client_error"}
                  {@const hasMeta = !!span.meta && Object.keys(span.meta).length > 0}
                  <div id="span-row-{i}" class="span-row" class:open={openSpan === i} class:err={hasErr} style="--accent:{hasErr ? (span.status === 'error' ? 'var(--accent-red)' : 'var(--accent-amber)') : 'var(--text-primary)'}">
                    <div class="span-head">
                      <button type="button" class="span-toggle" aria-expanded={openSpan === i} onclick={() => (openSpan = openSpan === i ? null : i)}>
                        <CaretRightIcon size={9} class="span-caret" />
                        <span class="span-step">{i + 1}</span>
                        <span class="span-name" title={span.service ?? span.name}>{span.name}</span>
                        <span class="span-kind" style="color:{spanColor(span.kind)}">{spanKindLabel(span.kind)}</span>
                        <span class="span-badge {badge.colorClass}">{badge.label}</span>
                        <span class="span-dur">{formatSpanDuration(span)}</span>
                      </button>
                      {#if hasErr && logGroupForSpan(span)}
                        <button type="button" onclick={() => viewInLogs(span, selectedTrace?.startedAt)} class="context-link context-link--badge shrink-0">
                          <ArrowUpRightIcon size={10} /> View in context
                        </button>
                      {/if}
                      {#if span.kind.toLowerCase() === "lambda"}
                        <button type="button" onclick={() => onNavigate(`functions?function=${encodeURIComponent(span.name)}`)} class="context-link context-link--badge shrink-0" title="Open test & invoke panel for this Lambda function">
                          <LightningIcon size={10} /> Test in Lambda
                        </button>
                      {/if}
                      {#if span.kind.toLowerCase() === "redis" && redisViewerEnabled}
                        <button type="button" onclick={() => onNavigate("redis")} class="context-link context-link--badge shrink-0" title="Inspect Redis keys and stats in Redis Viewer">
                          <DatabaseIcon size={10} /> Redis Viewer
                        </button>
                      {/if}
                    </div>
                    {#if openSpan === i}
                      <div class="span-meta" transition:slide={{ duration: 200 }}>
                        {#if span.id}
                          <div class="meta-line"><span class="meta-k">span ID</span><span class="meta-v">{span.id}</span></div>
                          {#if span.parentId}<div class="meta-line"><span class="meta-k">parent ID</span><span class="meta-v">{span.parentId}</span></div>{/if}
                          <div class="meta-line"><span class="meta-k">started at</span><span class="meta-v">{span.startedAt}</span></div>
                        {/if}
                        {#if hasMeta}
                          {#each Object.entries(span.meta ?? {}) as [k, v] (k)}
                            <div class="meta-line"><span class="meta-k">{k}</span><span class="meta-v">{v === "" ? "—" : v}</span></div>
                          {/each}
                        {:else}
                          <div class="meta-line"><span class="meta-v">No attributes</span></div>
                        {/if}
                      </div>
                    {/if}
                  </div>
                {/each}
              </div>

              {#if potentialCalls.length > 0}
                <div class="potential">
                  <p class="potential-label">Potential external calls <span class="potential-hint">from configuration, not observed</span></p>
                  {#each potentialCalls as c (c.sourceFunction + c.targetId + c.source)}
                    {@const toRedis = c.targetKind === "redis" && redisViewerEnabled}
                    <button
                      type="button" class="potential-row"
                      onclick={() => onNavigate(toRedis ? `redis?target=${encodeURIComponent(c.targetId)}` : `services?id=${encodeURIComponent(c.targetId)}`)}
                      title={toRedis ? `Open ${c.targetName} in Redis Viewer` : `Open ${c.targetName} in Services`}
                    >
                      <span class="potential-fn mono">{c.sourceFunction}</span>
                      <span class="potential-arrow">&rarr;</span>
                      <span class="potential-target mono">{c.targetName}</span>
                      <span class="potential-addr mono">{c.targetHost}:{c.targetPort}</span>
                      <span class="potential-evidence">{EVIDENCE_LABELS[c.evidence] ?? c.evidence}{c.source ? ` · ${c.source.replace(/^secret:/, "")}` : ""}</span>
                    </button>
                  {/each}
                </div>
              {/if}
            </div>
          {:else}
            <div class="py-10 text-center"><p class="text-[11px] tx-tertiary">No span data available for this trace</p></div>
          {/if}
        </div>
      {:else if filteredTraces.length === 0 && searchQuery}
        <div class="flex-1 pl-4 py-12 text-center"><p class="text-[11px] tx-tertiary">No traces match "{searchQuery}"</p></div>
      {/if}
    </div>
  {/if}
</div>

<style>
  .connector-flow { animation: dash-flow 2s linear infinite; }
  @keyframes dash-flow { from { stroke-dashoffset: 16; } to { stroke-dashoffset: 0; } }
  @keyframes panelIn { from { opacity: 0; transform: translateY(6px); } }
  .potential { margin-top: 14px; padding-top: 12px; border-top: 1px dashed var(--border-subtle); }
  .potential-label { display: flex; align-items: baseline; gap: 8px; margin-bottom: 6px; font-size: 10px; letter-spacing: 0.06em; text-transform: uppercase; color: var(--text-tertiary); }
  .potential-hint { text-transform: none; letter-spacing: 0; font-size: 10.5px; opacity: 0.8; }
  .potential-row { display: flex; align-items: center; gap: 8px; width: 100%; height: 28px; padding: 0 8px; border-radius: 8px; text-align: left; font-size: 11.5px; color: var(--text-secondary); transition: background 120ms ease; }
  .potential-row:hover { background: var(--bg-element-hover); }
  .potential-arrow { color: var(--text-tertiary); }
  .potential-target { color: var(--text-primary); }
  .potential-addr, .potential-evidence { color: var(--text-tertiary); font-size: 10.5px; }
  .potential-addr { margin-left: auto; }
  .xray :global(.tx-primary) { color: var(--text-primary); }
  .xray :global(.tx-secondary) { color: var(--text-secondary); }
  .xray :global(.tx-tertiary) { color: var(--text-tertiary); }
  .xray :global(.tx-error) { color: var(--accent-red); }
  .xray :global(.tx-warn) { color: var(--accent-amber); }
  .xray :global(.tx-ok) { color: var(--accent-green); }
  .xray :global(.bd-subtle) { border-color: var(--border-subtle); }
  .xray :global(.bg-el) { background: var(--bg-element); }
  .xray :global(.mono) { font-family: var(--font-mono, ui-monospace, monospace); }
  .panel { padding: 6px 2px 22px; animation: panelIn 320ms var(--ease-snappy) both; }
  .section-label { font-size: 10px; font-family: var(--font-mono, ui-monospace, monospace); text-transform: uppercase; letter-spacing: 0.08em; color: var(--text-tertiary); margin-bottom: 12px; }
  .race-bar { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
  .field { appearance: none; -webkit-appearance: none; height: 30px; padding: 0 10px; border-radius: 8px; border: 1px solid var(--border-subtle); background: var(--bg-app); color: var(--text-primary); font-size: 12px; outline: none; transition: border-color 120ms ease, background 120ms ease; }
  select.field { padding-right: 26px; background-image: url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='10' height='6' viewBox='0 0 10 6' fill='none'%3E%3Cpath d='M1 1L5 5L9 1' stroke='%23888' stroke-width='1.4' stroke-linecap='round' stroke-linejoin='round'/%3E%3C/svg%3E"); background-repeat: no-repeat; background-position: right 10px center; }
  .field::placeholder { color: var(--text-tertiary); }
  .field:hover { border-color: var(--border-default); }
  .field:focus { border-color: var(--border-focus); }
  .segmented { display: inline-flex; height: 30px; padding: 2px; border-radius: 8px; border: 1px solid var(--border-subtle); background: var(--bg-app); gap: 2px; }
  .segmented-opt { cursor: pointer; padding: 0 10px; border-radius: 6px; font-size: 11px; font-family: var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); background: transparent; transition: color 120ms ease, background 120ms ease; }
  .segmented-opt:hover { color: var(--text-secondary); background: var(--bg-element-hover); }
  .segmented-opt.is-active { color: var(--text-primary); background: var(--bg-element); }
  .race-sessions { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 2px; }
  .race-session-item { cursor: pointer; display: inline-flex; align-items: center; gap: 8px; height: 26px; padding: 0 10px; border-radius: 8px; border: 1px solid var(--border-subtle); background: transparent; font-size: 11px; color: var(--text-secondary); transition: border-color 120ms ease, background 120ms ease, color 120ms ease; }
  .race-session-item:hover { border-color: var(--border-default); background: var(--bg-element-hover); }
  .race-session-item.is-active, .race-toggle.is-active { border-color: var(--border-default); background: var(--bg-element); color: var(--text-primary); }
  .race-session-id { color: var(--text-primary); }
  .race-session-stat { color: var(--text-tertiary); }
  .race-session-item.is-active .race-session-stat { color: var(--text-secondary); }
  .pill { display: inline-flex; align-items: center; gap: 4px; height: 22px; padding: 0 9px; border-radius: 8px; font-size: 11px; color: var(--text-secondary); border: 1px solid var(--border-subtle); white-space: nowrap; background: transparent; }
  .pill-btn { cursor: pointer; height: 26px; padding: 0 12px; transition: color 120ms ease, background 120ms ease, border-color 120ms ease, transform 120ms ease; }
  .pill-btn:hover { color: var(--text-primary); border-color: var(--border-default); background: var(--bg-element-hover); }
  .pill-btn:active { transform: scale(0.96); }
  .pill-btn:disabled { opacity: 0.5; cursor: not-allowed; transform: none; }
  .pill-btn.accent { color: var(--accent-green); border-color: color-mix(in srgb, var(--accent-green) 45%, transparent); background: color-mix(in srgb, var(--accent-green) 10%, transparent); }
  .pill-btn.accent:hover { background: color-mix(in srgb, var(--accent-green) 16%, transparent); }
  .pill-accent { color: var(--accent-green); border-color: color-mix(in srgb, var(--accent-green) 35%, transparent); background: color-mix(in srgb, var(--accent-green) 10%, transparent); }
  .pill-blue { color: var(--color-blue, #60a5fa); border-color: color-mix(in srgb, var(--color-blue, #60a5fa) 35%, transparent); background: color-mix(in srgb, var(--color-blue, #60a5fa) 10%, transparent); }
  .status-pill { border-radius: 8px; padding: 0 10px; }
  .status-pill.status-error { color: var(--accent-red); border-color: color-mix(in srgb, var(--accent-red) 40%, transparent); background: color-mix(in srgb, var(--accent-red) 8%, transparent); }
  .status-pill.status-warn { color: var(--accent-amber); border-color: color-mix(in srgb, var(--accent-amber) 40%, transparent); background: color-mix(in srgb, var(--accent-amber) 8%, transparent); }
  .status-pill.status-ok { color: var(--accent-green); border-color: color-mix(in srgb, var(--accent-green) 50%, transparent); background: color-mix(in srgb, var(--accent-green) 10%, transparent); }
  :global(body.is-resizing) { cursor: col-resize !important; user-select: none !important; -webkit-user-select: none !important; }
  .trace-split { position: relative; display: flex; align-items: flex-start; }
  .trace-list-col { flex-shrink: 0; border-right: 1px solid var(--border-subtle); overflow: hidden; display: flex; flex-direction: column; transition: width 180ms var(--ease-snappy), opacity 180ms var(--ease-snappy); }
  .trace-list-col.no-transition, .list-resizer.resizing { transition: none; }
  .trace-list-col.collapsed { border-right: none; opacity: 0; pointer-events: none; }
  .list-resizer { position: absolute; top: 0; bottom: 0; width: 22px; margin-left: -11px; cursor: col-resize; z-index: 10; touch-action: none; transition: left 180ms var(--ease-snappy); }
  .list-resizer .resizer-line { position: absolute; top: 8px; bottom: 8px; left: 14px; width: 1px; background: transparent; pointer-events: none; transition: background 140ms ease; }
  .list-resizer:hover .resizer-line { background: var(--border-default); }
  .list-resizer.resizing .resizer-line { background: var(--text-tertiary); }
  .resizer-pill-handle { position: absolute; left: 7px; top: 50%; transform: translateY(-50%) scale(0.95); width: 4px; height: 44px; border-radius: 9999px; background: var(--text-tertiary); opacity: 0; pointer-events: none; transition: opacity 140ms ease, transform 140ms ease, background 100ms ease; }
  .list-resizer:hover .resizer-pill-handle, .list-resizer.resizing .resizer-pill-handle { opacity: 1; transform: translateY(-50%) scale(1); }
  .list-resizer:hover .resizer-pill-handle { background: var(--text-secondary); }
  .list-resizer.resizing .resizer-pill-handle { background: var(--text-primary); }
  .list-open-btn { display: inline-flex; align-items: center; justify-content: center; width: 24px; height: 24px; flex-shrink: 0; border-radius: 8px; color: var(--text-tertiary); transition: color 120ms ease, background 120ms ease, transform 120ms ease; }
  .list-open-btn:hover { color: var(--text-primary); background: var(--bg-element-hover); }
  .list-open-btn:active { transform: scale(0.96); }
  .resizer-width-badge { position: absolute; left: 24px; top: 50%; transform: translateY(-50%); background: var(--bg-element); border: 1px solid var(--border-default); color: var(--text-primary); font-family: var(--font-mono, ui-monospace, monospace); font-size: 10.5px; padding: 2px 7px; border-radius: 6px; pointer-events: none; white-space: nowrap; z-index: 10; }
  .resizer-width-badge.collapse-hint { color: var(--accent-red); }
  .trace-search { padding: 10px; }
  .trace-list { overflow-y: auto; max-height: calc(100vh - 18rem); padding: 4px; display: flex; flex-direction: column; gap: 2px; }
  .trace-item, .span-row { position: relative; border-radius: 8px; border: 1px solid transparent; transition: background 120ms ease, border-color 120ms ease; }
  .trace-item:hover, .span-row:hover, .tl-row:hover { background: var(--bg-element-hover); }
  .trace-item.is-active, .span-row.open { background: var(--bg-element); border-color: var(--border-default); }
  .trace-item.is-active::before { content: ""; position: absolute; left: 6px; top: 8px; bottom: 8px; width: 2.5px; border-radius: 2px; background: var(--accent, var(--text-primary)); opacity: 0.9; }
  .trace-row { display: block; width: 100%; text-align: left; padding: 8px 10px 8px 12px; border-radius: 8px; transition: padding-left 200ms var(--ease-snappy); }
  .trace-item.is-active .trace-row { padding-left: 20px; }
  .trace-context { padding: 0 12px 8px; }
  .context-link { display: inline-flex; align-items: center; gap: 4px; font-size: 10px; font-family: var(--font-mono, ui-monospace, monospace); color: color-mix(in srgb, var(--accent-red) 70%, var(--text-tertiary)); transition: color 120ms ease; }
  .context-link:hover { color: var(--accent-red); }
  .context-link--badge { height: 22px; border: 1px solid color-mix(in srgb, var(--accent-red) 30%, transparent); background: color-mix(in srgb, var(--accent-red) 8%, transparent); border-radius: 8px; padding: 2px 6px; color: var(--accent-red); }
  .context-link--badge:hover { background: color-mix(in srgb, var(--accent-red) 14%, transparent); }
  .flat-block { animation: panelIn 320ms var(--ease-snappy) both; }
  .flat-block + .flat-block { animation-delay: 40ms; }
  .tl-rows { display: flex; flex-direction: column; gap: 1px; margin: 0 -8px; }
  .tl-row { position: relative; display: flex; align-items: center; gap: 12px; width: 100%; height: 28px; padding: 0 10px 0 8px; border-radius: 8px; border: 1px solid transparent; text-align: left; transition: background 120ms ease, border-color 120ms ease, padding-left 200ms var(--ease-snappy); }
  .tl-row.selected { background: var(--bg-element); border-color: var(--border-default); padding-left: 16px; }
  .tl-row.selected::before, .span-row.open::before { content: ""; position: absolute; left: 5px; top: 6px; bottom: 6px; width: 2.5px; border-radius: 2px; background: var(--accent); }
  .tl-step { width: 16px; flex-shrink: 0; text-align: right; font: 10px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); }
  .tl-row.nested .tl-step { width: auto; min-width: 16px; padding-left: calc(4px + (var(--depth, 1) - 1) * 10px); }
  .tl-kind { width: 96px; flex-shrink: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font: 10px var(--font-mono, ui-monospace, monospace); }
  .tl-name { width: 160px; flex-shrink: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font: 11px var(--font-mono, ui-monospace, monospace); color: var(--text-secondary); }
  .tl-track { position: relative; flex: 1; height: 6px; border-radius: 3px; background: var(--bg-element); overflow: hidden; }
  .tl-row.nested .tl-track { height: 4px; }
  .tl-row:hover .tl-track, .tl-row.selected .tl-track { background: var(--bg-element-hover); }
  .tl-bar { position: absolute; top: 0; height: 100%; min-width: 2px; border-radius: 3px; }
  .tl-dur { width: 48px; flex-shrink: 0; text-align: right; font: 10px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); }
  .tl-ruler { display: flex; justify-content: space-between; margin-top: 6px; padding: 0 2px 0 calc(16px + 96px + 160px + 36px); font: 10px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); }
  .span-rows { display: flex; flex-direction: column; gap: 2px; margin: 0 -8px; }
  .span-row.err { background: color-mix(in srgb, var(--accent) 5%, transparent); }
  .span-row.err:hover { background: color-mix(in srgb, var(--accent) 9%, transparent); }
  .span-row.err.open { background: color-mix(in srgb, var(--accent) 7%, var(--bg-element)); border-color: color-mix(in srgb, var(--accent) 35%, transparent); }
  .span-head { display: flex; align-items: center; gap: 8px; padding-right: 8px; }
  .span-toggle { display: flex; align-items: center; gap: 8px; flex: 1; min-width: 0; height: 32px; padding-left: 8px; text-align: left; transition: padding-left 200ms var(--ease-snappy); }
  .span-row.open .span-toggle { padding-left: 16px; }
  .span-toggle :global(.span-caret) { flex-shrink: 0; color: var(--text-tertiary); transition: transform 200ms var(--ease-snappy); }
  .span-row.open .span-toggle :global(.span-caret) { transform: rotate(90deg); }
  .span-step { width: 14px; flex-shrink: 0; text-align: right; font: 10px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); }
  .span-name { font-size: 11px; font-weight: 600; color: var(--text-primary); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; min-width: 0; }
  .span-kind, .span-badge { flex-shrink: 0; font: 10px var(--font-mono, ui-monospace, monospace); white-space: nowrap; }
  .span-dur { margin-left: auto; flex-shrink: 0; font: 10px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); }
  .span-meta { display: grid; grid-template-columns: max-content 1fr; column-gap: 16px; row-gap: 3px; padding: 2px 12px 12px 55px; }
  .meta-line { display: contents; }
  .meta-k, .meta-v { font: 10px var(--font-mono, ui-monospace, monospace); }
  .meta-k { color: var(--text-secondary); }
  .meta-v { color: var(--text-tertiary); word-break: break-all; }
  .replay-trigger-btn { display: inline-flex; align-items: center; gap: 5px; height: 22px; padding: 0 8px; border-radius: 6px; border: 1px solid color-mix(in srgb, var(--accent-green, #10b981) 40%, transparent); background: color-mix(in srgb, var(--accent-green, #10b981) 10%, transparent); color: var(--accent-green, #10b981); font: 11px var(--font-mono, ui-monospace, monospace); cursor: pointer; transition: all 120ms ease; }
  .replay-trigger-btn:hover:not(:disabled) { background: color-mix(in srgb, var(--accent-green, #10b981) 20%, transparent); border-color: var(--accent-green, #10b981); }
  .replay-trigger-btn:disabled { opacity: 0.5; cursor: not-allowed; }
  .replay-card { border-radius: 10px; border: 1px solid var(--border-default); background: var(--bg-surface, var(--bg-app)); padding: 12px; display: flex; flex-direction: column; gap: 8px; }
  .replay-card-head { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; }
  .replay-card-meta { display: flex; align-items: center; gap: 8px; min-width: 0; }
  .replay-pill { font: 600 11px var(--font-mono, ui-monospace, monospace); padding: 1px 6px; border-radius: 4px; }
  .replay-pill.status-ok { background: color-mix(in srgb, var(--accent-green, #10b981) 15%, transparent); color: var(--accent-green, #10b981); border: 1px solid color-mix(in srgb, var(--accent-green, #10b981) 30%, transparent); }
  .replay-pill.status-err { background: color-mix(in srgb, var(--accent-red, #fb7185) 15%, transparent); color: var(--accent-red, #fb7185); border: 1px solid color-mix(in srgb, var(--accent-red, #fb7185) 30%, transparent); }
  .replay-url { font: 11.5px var(--font-mono, ui-monospace, monospace); color: var(--text-primary); }
  .replay-dur { font: 11px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); }
  .replay-card-actions { display: flex; align-items: center; gap: 6px; }
  .replay-card-actions .tool-btn { display: inline-flex; align-items: center; gap: 4px; height: 22px; padding: 0 7px; border-radius: 6px; border: 1px solid var(--border-subtle); background: var(--bg-element); font-size: 11px; color: var(--text-secondary); cursor: pointer; }
  .replay-card-actions .tool-btn:hover, .replay-card-actions .close-btn:hover { color: var(--text-primary); background: var(--bg-element-hover); }
  .replay-card-actions .close-btn { display: inline-flex; align-items: center; justify-content: center; width: 22px; height: 22px; border-radius: 6px; color: var(--text-tertiary); cursor: pointer; }
  .replay-err { font-size: 11.5px; color: var(--accent-red, #fb7185); }
  .replay-body { border-top: 1px solid var(--border-subtle); padding-top: 8px; }
  .replay-raw { font: 11px var(--font-mono, ui-monospace, monospace); color: var(--text-secondary); max-height: 15rem; overflow-y: auto; white-space: pre-wrap; word-break: break-all; }
  .empty-state { display: flex; flex-direction: column; align-items: center; gap: 16px; padding: 56px 32px; }
  .empty-icon { display: flex; align-items: center; justify-content: center; height: 44px; width: 44px; border-radius: 10px; border: 1px solid var(--border-subtle); background: var(--bg-element); color: var(--text-tertiary); }
  .empty-legend { display: flex; align-items: center; gap: 18px; margin-top: 2px; font: 10px var(--font-mono, ui-monospace, monospace); flex-wrap: wrap; justify-content: center; }
  .legend-item { opacity: 0.75; }
  @media (prefers-reduced-motion: reduce) { .panel, .flat-block { animation: none; } .tl-row, .span-row, .span-toggle, .trace-row, .trace-item { transition: none; } }
</style>
