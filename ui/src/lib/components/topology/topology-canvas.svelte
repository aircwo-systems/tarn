<script lang="ts">
  import { ArrowsInSimpleIcon, ArrowsOutSimpleIcon, CommandIcon } from "phosphor-svelte";
  import GatewayDetailsPanel from "#lib/components/topology/gateway-details-panel.svelte";
  import { getDashboard, getDashboardFilters, getVisibleInfra } from "#lib/state.svelte";
  import { resolveDirectPrototypeFilter, matchesResourceFilter, matchesInfrastructureFilter } from "#lib/filter-utils";
  import type { InfraProbe } from "#lib/types";
  import type { InfraNodePosition, NodeOverride, NodeSide, NodeSize, TopologyArrangement } from "./topology-connection-model";
  import { resolveTopologyNodeSize, resolveTopologyNodeView } from "./registry";
  import { normalizeTopologyExternalKind } from "./topology-canvas-theme";
  import TopologyComponentsView from "./TopologyComponentsView.svelte";
  import TopologyConnectionView from "./TopologyConnectionView.svelte";
  import type { NodeKind } from "./types";

  const isMac = typeof navigator !== "undefined" && /mac/i.test(navigator.platform);
  const STORAGE = {
    infraOrder: "tarn-ui-topology-infra-order-v1",
    positions: "tarn-ui-topology-all-positions-v4",
    arrangement: "tarn-ui-topology-arrangement-v1",
    overrides: "tarn-ui-topology-node-overrides-v1",
  } as const;
  const NODE_KINDS = new Set<string>([
    "gateway", "eventbridge", "topic", "queue", "dynamodb",
    "bucket", "function", "secret", "extension", "infra",
  ]);
  const VALID_SIDES = new Set(["top", "bottom", "left", "right"]);
  const VALID_SIZES = new Set(["small", "medium", "large"]);

  const dashboard = getDashboard();
  const filters = getDashboardFilters();
  const directTopologyFilter = $derived(resolveDirectPrototypeFilter(filters.tagFilter));
  const f = <T,>(list: T[] | undefined, kind: Parameters<typeof matchesResourceFilter>[0], getTags?: (x: T) => Record<string, string> | undefined) =>
    (list ?? []).filter((x) => matchesResourceFilter(kind, filters.tagFilter, getTags?.(x)));

  const gateways = $derived(f(dashboard.data?.gateways, "gateway", (g) => g.tags));
  const functions = $derived(f(dashboard.data?.functions, "function", (x) => x.tags));
  const queues = $derived(f(dashboard.data?.queues, "queue", (q) => q.tags));
  const dynamodbTables = $derived(f(dashboard.data?.dynamodbTables, "dynamodb"));
  const topics = $derived(f(dashboard.data?.topics, "topic", (t) => t.tags));
  const secrets = $derived(f(dashboard.data?.secrets, "secret", (s) => s.tags));
  const buckets = $derived(f(dashboard.data?.buckets, "bucket"));
  const eventBridgeRules = $derived(f(dashboard.data?.eventBridgeRules, "eventbridge"));
  const eventBridgePipes = $derived(f(dashboard.data?.eventBridgePipes, "eventbridge"));
  const eventSourceMappings = $derived(directTopologyFilter ? [] : (dashboard.data?.eventSourceMappings ?? []));
  const infraConnections = $derived(directTopologyFilter ? [] : (dashboard.data?.connections ?? []));
  const infra = $derived(
    getVisibleInfra(dashboard.data?.infrastructure ?? []).filter((probe) =>
      matchesInfrastructureFilter(normalizeTopologyExternalKind(probe.kind), filters.tagFilter),
    ),
  );
  const recentTraces = $derived(dashboard.data?.recentTraces ?? []);

  let {
    canvasExpanded = false, bare = false,
    onNavigate = (_tab: string) => {}, onExpandedChange = (_expanded: boolean) => {},
  }: {
    canvasExpanded?: boolean; bare?: boolean;
    onNavigate?: (tab: string) => void; onExpandedChange?: (expanded: boolean) => void;
  } = $props();

  const readJson = <T,>(key: string, fallback: T): T => {
    if (typeof window === "undefined") return fallback;
    try { const raw = localStorage.getItem(key); return raw ? (JSON.parse(raw) as T) : fallback; } catch { return fallback; }
  };
  const saveJson = (key: string, value: unknown) => {
    if (typeof window !== "undefined") localStorage.setItem(key, JSON.stringify(value));
  };
  const parseOverrideKind = (key: string): NodeKind | null => {
    const i = key.indexOf(":");
    const k = i === -1 ? key : key.slice(0, i);
    return NODE_KINDS.has(k) ? (k as NodeKind) : null;
  };

  function loadPositions(): Record<string, InfraNodePosition> {
    const raw = readJson<unknown>(STORAGE.positions, null);
    if (!raw || typeof raw !== "object") return {};
    const out: Record<string, InfraNodePosition> = {};
    for (const [id, pos] of Object.entries(raw as Record<string, unknown>)) {
      const p = pos as { x?: unknown; y?: unknown } | null;
      if (p && typeof p === "object" && typeof p.x === "number" && typeof p.y === "number") {
        out[id] = { x: p.x, y: p.y };
      }
    }
    return out;
  }

  function loadOverrides(): Record<string, NodeOverride> {
    const raw = readJson<unknown>(STORAGE.overrides, null);
    if (!raw || typeof raw !== "object") return {};
    const out: Record<string, NodeOverride> = {};
    for (const [id, ov] of Object.entries(raw as Record<string, unknown>)) {
      if (!ov || typeof ov !== "object") continue;
      const c = ov as Record<string, unknown>;
      const entry: NodeOverride = {};
      const kind = parseOverrideKind(id);
      if (VALID_SIDES.has(c.inputSide as string)) entry.inputSide = c.inputSide as NodeSide;
      if (VALID_SIDES.has(c.outputSide as string)) entry.outputSide = c.outputSide as NodeSide;
      if (c.expanded === true) entry.expanded = true;
      if (VALID_SIZES.has(c.size as string)) {
        entry.size = kind ? resolveTopologyNodeSize(kind, c.size as NodeSize) : (c.size as NodeSize);
      }
      if (kind && typeof c.view === "string") {
        entry.view = resolveTopologyNodeView(kind, c.view, entry.size ?? "small");
      }
      if (entry.inputSide || entry.outputSide || entry.size || entry.view || entry.expanded) out[id] = entry;
    }
    return out;
  }

  let viewMode = $state<"components" | "connections">("connections");
  let selectedGatewayId = $state(""), viewportResetToken = $state(0);
  let infraOrderIds = $state<string[]>((() => {
    const raw = readJson<unknown>(STORAGE.infraOrder, []);
    return Array.isArray(raw) ? raw.filter((v): v is string => typeof v === "string") : [];
  })());
  let allNodePositions = $state<Record<string, InfraNodePosition>>(loadPositions());
  let allNodeOverrides = $state<Record<string, NodeOverride>>(loadOverrides());
  let arrangement = $state<TopologyArrangement>((() => {
    const raw = readJson<unknown>(STORAGE.arrangement, {});
    return raw && typeof raw === "object" ? (raw as TopologyArrangement) : {};
  })());

  const infraNodeId = (p: InfraProbe) => `${p.kind}-${p.host}-${p.port}`;
  const resourceCount = $derived(
    gateways.length + functions.length + queues.length + dynamodbTables.length +
      topics.length + buckets.length + secrets.length + infra.length,
  );
  const connectionCount = $derived(infraConnections.length + eventSourceMappings.length);
  const panEnabled = $derived(canvasExpanded && viewMode === "connections");
  const selectedGateway = $derived(gateways.find((gw) => gw.apiId === selectedGatewayId) ?? null);

  $effect(() => {
    if (selectedGatewayId && !gateways.some((gw) => gw.apiId === selectedGatewayId)) selectedGatewayId = "";
  });

  $effect(() => {
    const visibleIds = infra.map(infraNodeId);
    const normalized = [
      ...infraOrderIds.filter((id) => visibleIds.includes(id)),
      ...visibleIds.filter((id) => !infraOrderIds.includes(id)),
    ];
    if (normalized.length !== infraOrderIds.length || normalized.some((id, i) => id !== infraOrderIds[i])) {
      infraOrderIds = normalized;
    }
  });

  $effect(() => saveJson(STORAGE.infraOrder, infraOrderIds));
  $effect(() => saveJson(STORAGE.positions, allNodePositions));
  $effect(() => saveJson(STORAGE.overrides, allNodeOverrides));

  function saveArrangement(next: TopologyArrangement) {
    arrangement = next;
    saveJson(STORAGE.arrangement, next);
  }

  function setNodePosition(id: string, kind: NodeKind, position: InfraNodePosition) {
    allNodePositions = { ...allNodePositions, [`${kind}:${id}`]: position };
  }

  function setNodeOverride(id: string, override: NodeOverride) {
    const kind = parseOverrideKind(id);
    const next = { ...allNodeOverrides[id], ...override };
    if (kind) {
      next.size = resolveTopologyNodeSize(kind, next.size);
      next.view = resolveTopologyNodeView(kind, next.view, next.size ?? "small");
    }
    allNodeOverrides = { ...allNodeOverrides, [id]: next };
  }

  export function recentre() { viewportResetToken += 1; }

  function handleShortcutKeydown(event: KeyboardEvent) {
    if (!canvasExpanded || !(event.metaKey || event.ctrlKey)) return;
    const t = event.target;
    if (t instanceof HTMLElement && (t.isContentEditable || ["INPUT", "TEXTAREA", "SELECT"].includes(t.tagName))) return;
    const key = event.key.toLowerCase();
    if (key === "d") { event.preventDefault(); onExpandedChange(false); }
    else if (key === "c" && viewMode === "connections") { event.preventDefault(); recentre(); }
  }
</script>

<svelte:document onkeydown={handleShortcutKeydown} />

<div class="h-full w-full min-w-0 flex flex-col">
  {#if !bare}
    <div class="flex shrink-0 items-center gap-2 pb-2">
      <span class="font-mono text-[10px] text-muted-foreground/50">
        {viewMode === "components"
          ? `Explore and arrange ${resourceCount} resources of your infra below`
          : `Explore and arrange ${connectionCount} links of your infra below`}
      </span>
      {#if canvasExpanded && viewMode === "connections"}
        <span class="font-mono text-[10px] text-muted-foreground/40">Shift+Click to multi-select</span>
      {/if}
      <div class="ml-auto flex items-center gap-1.5">
        {#if canvasExpanded && viewMode === "connections"}
          <button
            type="button" aria-label="Re-centre canvas" title="Re-centre canvas (Cmd/Ctrl+C)" onclick={recentre}
            class="flex items-center gap-1 rounded px-2 py-1 font-mono text-[10px] text-muted-foreground/60 hover:bg-muted/60 hover:text-foreground transition-colors"
          >
            <CommandIcon size={11} />
            <span>Re-centre <span class="text-muted-foreground/40">(cmd + c)</span></span>
          </button>
        {/if}
        <button
          type="button"
          class="relative flex items-center justify-center rounded text-muted-foreground/60 hover:bg-muted/60 hover:text-foreground transition-colors {canvasExpanded ? 'min-w-6 h-6 px-1.5 gap-2' : 'group h-6 w-6'}"
          aria-label={canvasExpanded ? "Collapse canvas" : "Expand canvas"}
          title={canvasExpanded ? "Done (⌘D)" : "Expand canvas"}
          onclick={() => onExpandedChange(!canvasExpanded)}
        >
          {#if !canvasExpanded}
            <span class="absolute inset-0 rounded animate-[expand-ping_2.5s_ease-in-out_infinite] bg-primary/10"></span>
            <ArrowsOutSimpleIcon size={13} class="relative" />
          {:else}
            <ArrowsInSimpleIcon size={13} />
            <span class="font-mono text-[10px] leading-none rounded px-[5px] py-px border border-[color-mix(in_srgb,currentColor_30%,transparent)] opacity-70" aria-hidden="true">{isMac ? "⌘D" : "Ctrl D"}</span>
          {/if}
        </button>
      </div>
    </div>
  {/if}

  <div class="flex-1 min-h-0 overflow-hidden {bare ? '' : 'rounded-md'}">
    <div class="flex flex-col lg:flex-row h-full min-h-0">
      <div class="relative min-w-0 flex-1 {viewMode === 'connections' ? 'overflow-hidden' : 'overflow-auto overscroll-contain'}">
        {#if viewMode === "components"}
          <TopologyComponentsView {gateways} {functions} {queues} {dynamodbTables} {topics} {secrets} {buckets} {infra} {canvasExpanded} {onNavigate} />
        {:else}
          <TopologyConnectionView
            {gateways} {functions} {queues} {dynamodbTables} {topics} {secrets} {buckets} {infra}
            {allNodePositions} {allNodeOverrides} {eventSourceMappings} {infraConnections} {eventBridgeRules} {eventBridgePipes}
            {infraOrderIds} {recentTraces} {canvasExpanded} {panEnabled} {bare} {viewportResetToken}
            {arrangement} {onNavigate}
            onGatewayClick={(id) => { selectedGatewayId = id; }}
            onNodePositionChange={setNodePosition}
            onNodeOverrideChange={setNodeOverride}
            onSectionOrderChange={(id, keys) => saveArrangement({ ...arrangement, order: { ...arrangement.order, [id]: keys } })}
            onSectionMove={(id, offset) => saveArrangement({ ...arrangement, offsets: { ...arrangement.offsets, [id]: offset } })}
          />
        {/if}
      </div>

      {#if selectedGateway}
        <div class="w-full border-t border-border bg-muted/40 p-3 lg:w-[22rem] lg:border-l lg:border-t-0">
          <GatewayDetailsPanel gateway={selectedGateway} onClose={() => { selectedGatewayId = ""; }} />
        </div>
      {/if}
    </div>
  </div>
</div>

<style>
  @keyframes expand-ping {
    0%, 100% { opacity: 0; transform: scale(1); }
    50% { opacity: 1; transform: scale(1.35); }
  }
</style>
