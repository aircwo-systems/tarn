<script lang="ts">
  import {
    SquaresFourIcon, GlobeHemisphereWestIcon, LightningIcon, ChatCircleIcon, BellIcon,
    KeyIcon, LockKeyIcon, HardDriveIcon, ArrowsClockwiseIcon, ShieldWarningIcon, BridgeIcon,
    ScrollIcon, DetectiveIcon, StackIcon, DatabaseIcon, FlowArrowIcon, CubeIcon,
    PlugsConnectedIcon, FingerprintIcon,
  } from "phosphor-svelte";
  import { onMount, type Component } from "svelte";
  import { unlockAWSOwnerFromLocation } from "#lib/aws-connections";
  import AppSidebar, { type NavSection } from "#lib/components/layout/app-sidebar.svelte";
  import CommandPalette from "#lib/components/layout/command-palette.svelte";
  import { getLogPulse, startLogPulse } from "#lib/log-pulse.svelte";
  import { page } from "$app/state";
  import HomeView from "#lib/components/home/home-view.svelte";
  import { normalizeTopologyInfraKind } from "#lib/components/topology/topology-canvas-theme";
  import { getDashboard, getDashboardFilters, getUISettings, getAccountSettings, getVisibleInfra } from "#lib/state.svelte";
  import { matchesResourceFilter, matchesResourceType, matchesInfrastructureFilter, type ResourceFilterKind } from "#lib/filter-utils";
  import { countECSResources, countRunningECSTasks } from "#lib/ecs";
  import { isRedisProbeKind } from "#lib/redis";
  import { TabNavigationHistory, logStateFromLocation, tabFromHash, type DashboardTab, type LogSortOrder } from "#lib/navigation-history";

  const dashboard = getDashboard(), filters = getDashboardFilters(), uiSettings = getUISettings(), accountSettings = getAccountSettings();
  const tabHistory = new TabNavigationHistory();
  const isDynamoPopout = $derived(page.url.searchParams.get("popout") === "dynamodb");
  const isRedisPopout = $derived(page.url.searchParams.get("popout") === "redis");
  const isPopout = $derived(isDynamoPopout || isRedisPopout);
  const EMPTY_LOGS = { group: "", timestamp: "", levels: [] as string[], pattern: "", stream: "", order: "desc" as LogSortOrder };

  let activeTab = $state<DashboardTab>("home");
  let logsInitial = $state({ ...EMPTY_LOGS });
  let xrayInitialTraceId = $state(""), homeSection = $state("");
  let commandPaletteOpen = $state(false), sidebarCollapsed = $state(false);

  function readHash() {
    void unlockAWSOwnerFromLocation();
    const popoutTab: DashboardTab | null = isDynamoPopout ? "dynamodb" : isRedisPopout ? "redis" : null;
    if (popoutTab) {
      activeTab = popoutTab;
      if (!window.location.hash.startsWith(`#${popoutTab}`)) window.history.replaceState(null, "", `#${popoutTab}`);
      return;
    }
    if (window.location.hash.split("?", 1)[0] === "#overview") window.history.replaceState(null, "", "#home?section=topology");
    const [tab, qs] = window.location.hash.replace("#", "").split("?");
    homeSection = new URLSearchParams(qs ?? "").get("section") ?? "";
    const nextTab = tabFromHash(window.location.hash);
    if (nextTab) activeTab = nextTab;
    tabHistory.remember(window.location.hash);
    logsInitial = tab === "logs" ? logStateFromLocation(window.location.hash) : { ...EMPTY_LOGS };
    xrayInitialTraceId = tab === "xray" && qs ? (new URLSearchParams(qs).get("trace") ?? "") : "";
  }

  function setTab(tab: string) {
    const nextTab = tabFromHash(tab);
    if (!nextTab) return;
    tabHistory.remember(window.location.hash);
    activeTab = nextTab;
    const qs = tab.replace(/^#/, "").split("?").slice(1).join("?");
    window.location.hash = qs ? `#${nextTab}?${qs}` : tabHistory.destination(nextTab);
  }

  function navigateFromPopout(target: string) {
    const clean = target.replace(/^#/, "");
    const url = `${window.location.pathname}?account=${encodeURIComponent(accountSettings.activeAccountId)}#${clean}`;
    if (clean.startsWith("dynamodb") || clean.startsWith("redis")) { window.location.href = url; return; }
    try {
      if (window.opener && !window.opener.closed && window.opener.location.origin === window.location.origin) {
        window.opener.location.hash = `#${clean}`; window.opener.focus(); return;
      }
    } catch { /* fall through */ }
    window.open(url, "_blank");
  }

  function openTrace(traceId: string) {
    activeTab = "xray"; xrayInitialTraceId = traceId;
    window.location.hash = `xray?trace=${encodeURIComponent(traceId)}`;
  }

  type SectionComponent = Component<Record<string, unknown>>;
  const lazy = <T,>(load: () => Promise<{ default: T }>) => () => load().then((m) => m.default as unknown as SectionComponent);
  const sectionLoaders: Partial<Record<DashboardTab, () => Promise<SectionComponent>>> = {
    gateways: lazy(() => import("#lib/components/sections/api-gateways-section.svelte")),
    functions: lazy(() => import("#lib/components/sections/functions-section.svelte")),
    ecs: lazy(() => import("#lib/components/sections/ecs-section.svelte")),
    logs: lazy(() => import("#lib/components/sections/logs-section.svelte")),
    queues: lazy(() => import("#lib/components/sections/queues-section.svelte")),
    dynamodb: () => (import.meta.env.DEV && page.url.searchParams.get("aws-poc") === "1"
      ? import("#lib/components/dynamodb/aws-prototype/aws-prototype.svelte")
      : import("#lib/components/sections/dynamodb-section.svelte")
    ).then((m) => m.default as unknown as SectionComponent),
    redis: lazy(() => import("#lib/components/sections/redis-section.svelte")),
    sns: lazy(() => import("#lib/components/sections/sns-section.svelte")),
    secrets: lazy(() => import("#lib/components/sections/secrets-section.svelte")),
    kms: lazy(() => import("#lib/components/sections/kms-section.svelte")),
    cognito: lazy(() => import("#lib/components/sections/cognito-section.svelte")),
    triggers: lazy(() => import("#lib/components/sections/triggers-section.svelte")),
    eventbridge: lazy(() => import("#lib/components/sections/eventbridge-section.svelte")),
    stepfunctions: lazy(() => import("#lib/components/sections/stepfunctions-section.svelte")),
    storage: lazy(() => import("#lib/components/sections/storage-section.svelte")),
    services: lazy(() => import("#lib/components/sections/services-section.svelte")),
    xray: lazy(() => import("#lib/components/sections/xray-section.svelte")),
    stack: lazy(() => import("#lib/components/sections/stack-section.svelte")),
    settings: lazy(() => import("#lib/components/sections/settings-section.svelte")),
    chaos: lazy(() => import("#lib/components/sections/chaos-section.svelte")),
  };
  let loadedSections = $state.raw<Partial<Record<DashboardTab, SectionComponent>>>({});
  let sectionLoadError = $state("");
  const ActiveSection = $derived(loadedSections[activeTab]);

  $effect(() => {
    const tab = activeTab, load = sectionLoaders[tab];
    if (!load || loadedSections[tab]) return;
    sectionLoadError = "";
    load().then(
      (comp) => (loadedSections = { ...loadedSections, [tab]: comp }),
      (err) => (sectionLoadError = err instanceof Error ? err.message : String(err)),
    );
  });

  const logPulse = $derived(getLogPulse());
  const toggleSidebar = () => (sidebarCollapsed = !sidebarCollapsed);

  const sectionProps = $derived.by<Record<string, unknown>>(() => {
    const base: Record<string, unknown> = { sidebarCollapsed, onToggleSidebar: toggleSidebar };
    if (activeTab === "logs") return { ...base, initialGroup: logsInitial.group || (import.meta.env.DEV && page.url.searchParams.get("logs-poc") === "1" ? "__all__" : ""), initialTimestamp: logsInitial.timestamp, initialLevels: logsInitial.levels, initialPattern: logsInitial.pattern, initialStream: logsInitial.stream, initialOrder: logsInitial.order };
    if (activeTab === "dynamodb") return { ...base, popout: isDynamoPopout, onNavigate: isDynamoPopout ? navigateFromPopout : setTab };
    if (activeTab === "redis") return { ...base, popout: isRedisPopout, onNavigate: isRedisPopout ? navigateFromPopout : setTab };
    if (activeTab === "xray") return { ...base, initialTraceId: xrayInitialTraceId, onNavigate: setTab };
    if (activeTab === "settings") return { ...base, instanceInfo: dashboard.data?.config ?? null, onNavigate: setTab };
    if (activeTab === "chaos") return { ...base, gateways: dashboard.data?.gateways ?? [] };
    if (activeTab === "kms" || activeTab === "services" || activeTab === "stack") return { ...base, onNavigate: setTab };
    return base;
  });

  onMount(() => {
    const stopLogPulse = startLogPulse();
    readHash();
    const onHashChange = (e: HashChangeEvent) => { tabHistory.remember(new URL(e.oldURL).hash); readHash(); };
    const onKeydown = (e: KeyboardEvent) => { if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") { e.preventDefault(); commandPaletteOpen = !commandPaletteOpen; } };
    window.addEventListener("hashchange", onHashChange);
    window.addEventListener("keydown", onKeydown);
    return () => { window.removeEventListener("hashchange", onHashChange); window.removeEventListener("keydown", onKeydown); stopLogPulse(); };
  });

  const navSections = $derived.by<NavSection[]>(() => {
    const d = dashboard.data, tf = filters.tagFilter;
    const tagged = <T extends { tags?: Record<string, string> }>(list: T[] | undefined, type: ResourceFilterKind) => (list ?? []).filter((x) => matchesResourceFilter(type, tf, x.tags));
    const untagged = (list: unknown[] | undefined, type: ResourceFilterKind) => (list ?? []).filter(() => matchesResourceFilter(type, tf)).length;
    const fns = tagged(d?.functions, "function"), qs = tagged(d?.queues, "queue"), ecs = matchesResourceType("ecs", tf) ? d?.ecs : undefined;
    const c = {
      gateways: tagged(d?.gateways, "gateway").length, functions: fns.length, ecs: countECSResources(ecs), ecsRunning: countRunningECSTasks(ecs),
      queues: qs.length, topics: tagged(d?.topics, "topic").length, dynamodb: untagged(d?.dynamodbTables, "dynamodb"),
      secrets: tagged(d?.secrets, "secret").length, kms: tagged(d?.kmsKeys, "kmskey").length, pools: tagged(d?.cognitoPools, "userpool").length,
      buckets: untagged(d?.buckets, "bucket"), eventBridge: untagged(d?.eventBridgeRules, "eventbridge") + untagged(d?.eventBridgePipes, "eventbridge"),
      stateMachines: matchesResourceType("stepfunctions", tf) ? (d?.stateMachines ?? []).length : 0,
      triggers: matchesResourceType("trigger", tf) ? (d?.eventSourceMappings ?? []).length : 0,
    };
    const traces = d?.recentTraces ?? [], conns = d?.connections ?? [];
    const infra = getVisibleInfra(d?.infrastructure ?? []).filter((p) => matchesInfrastructureFilter(normalizeTopologyInfraKind(p.kind), tf));
    const services = infra.map((p) => { const id = `${p.kind}-${p.host}-${p.port}`; return { id, name: p.name, kind: p.kind, status: p.status, latencyMs: p.latencyMs, linkedFunctions: new Set(conns.filter((cn) => cn.targetId === id).map((cn) => cn.sourceFunction)).size }; });
    const staleNote = dashboard.error ? "Refresh failed · showing last known data" : undefined;
    const totalAws = c.gateways + c.functions + c.ecs + c.queues + c.topics + c.dynamodb + c.secrets + c.pools + c.buckets + c.eventBridge + c.stateMachines + c.triggers;
    const errTraces = traces.filter((t) => t.status >= 500).length;

    return [
      { id: "home", label: "Home", items: [{ id: "home", label: "Home", icon: SquaresFourIcon, count: null, widget: { kind: "summary", note: staleNote, rows: [
        { label: "AWS resources", value: totalAws }, { label: "Last sync", value: dashboard.lastRefresh || "Waiting" },
        { label: "Services", value: `${infra.filter((p) => p.status === "connected").length} / ${infra.length} reachable`, minWidth: 340 },
      ] } }] },
      { id: "infra", label: "Infra", items: [
        { id: "gateways", label: "Gateways", icon: GlobeHemisphereWestIcon, count: c.gateways },
        { id: "functions", label: "Functions", icon: LightningIcon, count: c.functions, widget: { kind: "summary", note: staleNote, rows: [
          { label: "Active", value: `${fns.filter((fn) => fn.state.toLowerCase() === "active").length} / ${c.functions}`, blocks: fns.map((fn) => { const s = fn.state.toLowerCase(); return { id: fn.name, title: `${fn.name} · ${s} · ${fn.invocations === undefined ? "invocations unavailable" : `${fn.invocations} invocations`}`, color: s === "failed" ? "var(--accent-red)" : s === "active" ? "var(--accent-green)" : "var(--accent-amber)", dimmed: s !== "active" && s !== "failed" }; }) },
          { label: "Invocations", value: fns.some((fn) => fn.invocations !== undefined) ? fns.reduce((s, fn) => s + (fn.invocations ?? 0), 0) : "--" },
        ] } },
        { id: "ecs", label: "ECS", icon: CubeIcon, count: c.ecsRunning },
        { id: "queues", label: "Queues", icon: ChatCircleIcon, count: c.queues, widget: { kind: "summary", note: staleNote, rows: [
          { label: "Waiting", value: `≈ ${qs.reduce((s, q) => s + q.approxVisible, 0)}`, blocks: qs.map((q) => ({ id: q.name, title: `${q.name} · ≈ ${q.approxVisible} waiting · ≈ ${q.approxInFlight} in flight${q.approxDelayed > 0 ? ` · ≈ ${q.approxDelayed} delayed` : ""}${q.approxStale > 0 ? ` · ≈ ${q.approxStale} stale` : ""}${q.disruptEnabled ? " · disruptor armed" : ""}`, color: q.disruptEnabled || q.approxStale > 0 ? "var(--accent-red)" : "var(--accent-amber)", dimmed: !q.disruptEnabled && !(q.approxStale > 0 || q.approxVisible > 0 || q.approxInFlight > 0 || q.approxDelayed > 0) })) },
          { label: "In flight", value: `≈ ${qs.reduce((s, q) => s + q.approxInFlight, 0)}` },
        ] } },
        { id: "dynamodb", label: "DynamoDB", icon: DatabaseIcon, count: c.dynamodb },
        ...(d?.config?.redisViewerEnabled ? [{ id: "redis", label: "Redis", icon: DatabaseIcon, count: infra.filter((p) => isRedisProbeKind(p.kind)).length }] : []),
        { id: "sns", label: "SNS", icon: BellIcon, count: c.topics },
        { id: "secrets", label: "Secrets", icon: KeyIcon, count: c.secrets },
        { id: "kms", label: "KMS", icon: LockKeyIcon, count: c.kms },
        { id: "cognito", label: "Cognito", icon: FingerprintIcon, count: c.pools },
        { id: "triggers", label: "Triggers", icon: ArrowsClockwiseIcon, count: c.triggers },
        { id: "eventbridge", label: "EventBridge", icon: BridgeIcon, count: c.eventBridge },
        { id: "stepfunctions", label: "Step Functions", icon: FlowArrowIcon, count: c.stateMachines },
        { id: "storage", label: "Storage", icon: HardDriveIcon, count: c.buckets },
        { id: "services", label: "Services", icon: PlugsConnectedIcon, count: infra.length, widget: { kind: "services", services, stale: !!dashboard.error } },
      ] },
      { id: "observability", label: "Observability", items: [
        { id: "logs", label: "Logs", icon: ScrollIcon, count: null, pulse: logPulse, widget: { kind: "logs", pulse: logPulse, groups: d?.counts.logGroups ?? 0 } },
        { id: "xray", label: "Traces", icon: DetectiveIcon, count: null, widget: { kind: "summary", note: "Recent request sample", rows: [{ label: "Requests", value: traces.length }, { label: "5xx responses", value: errTraces, tone: errTraces > 0 ? "error" : undefined }] } },
        { id: "stack", label: "Stack", icon: StackIcon, count: null },
      ] },
      { id: "tools", label: "Tools", items: [{ id: "chaos", label: "Chaos", icon: ShieldWarningIcon, count: null }] },
    ];
  });
</script>

<div class="flex h-svh overflow-hidden bg-[var(--bg-app)] font-sans text-foreground">
  <a href="#main-stage-content" class="sr-only focus:not-sr-only focus:fixed focus:top-2 focus:left-2 focus:z-50 focus:px-3 focus:py-1.5 focus:bg-primary focus:text-primary-foreground focus:rounded-md focus:shadow-lg focus:outline-none focus:ring-2 focus:ring-ring font-medium text-xs">Skip to main content</a>
  {#if !isPopout}
    <AppSidebar {navSections} {activeTab} bind:sidebarCollapsed collapsedSidebarMode={uiSettings.collapsedSidebarMode} pollingIntervalSeconds={uiSettings.pollingIntervalSeconds} activeAccountId={accountSettings.activeAccountId} activeAccountLabel={accountSettings.knownAccounts.find((a) => a.id === accountSettings.activeAccountId)?.label} onSetTab={setTab} onOpenSettings={() => setTab("settings")} onOpenCommandPalette={() => (commandPaletteOpen = true)} hideSearch={activeTab === "home"} />
  {/if}

  {#key `${accountSettings.activeAccountId}:${activeTab}`}
    <main id="main-stage-content" tabindex="-1" class="tab-content-view main-stage min-w-0 flex-1 outline-none {activeTab === 'home' ? 'overflow-y-auto' : activeTab === 'logs' ? 'px-6 py-5 flex flex-col overflow-hidden' : 'px-6 py-5 overflow-y-auto'}" class:sidebar-collapsed={sidebarCollapsed && uiSettings.collapsedSidebarMode === "hidden"}>
      {#if activeTab === "home"}
        <HomeView topologyRequested={homeSection === "topology"} {sidebarCollapsed} onToggleSidebar={toggleSidebar} onNavigate={setTab} onOpenTrace={openTrace} onOpenPalette={() => (commandPaletteOpen = true)} />
      {:else if sectionLoadError}
        <p class="text-sm text-[var(--accent-red)]">Failed to load section: {sectionLoadError}</p>
      {:else if ActiveSection}
        <ActiveSection {...sectionProps} />
      {/if}
    </main>
  {/key}

  <CommandPalette bind:open={commandPaletteOpen} onNavigate={(tab) => setTab(tab)} />
</div>

<style>
  :global(.tab-content-view) { animation: tabFadeIn 140ms cubic-bezier(0.16, 1, 0.3, 1); }
  @keyframes tabFadeIn { from { opacity: 0.85; transform: translateY(2px); } to { opacity: 1; transform: translateY(0); } }
</style>
