<script lang="ts">
  import { onMount } from "svelte";
  import { matchesInfrastructureFilter } from "#lib/filter-utils";
  import { ArrowSquareOutIcon, DatabaseIcon, MagnifyingGlassIcon, PlusIcon, SidebarSimpleIcon } from "phosphor-svelte";
  import ResourceSection from "./resource-section.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import RcListRow from "#lib/components/rack/rc-list-row.svelte";
  import RedisTargetDetail, { type RedisSubTab } from "#lib/components/redis/redis-target-detail.svelte";
  import { isRedisProbeKind, redisProbeId } from "#lib/redis";
  import { hashParams, replaceHash } from "#lib/section-helpers";
  import { getAccountSettings, getDashboard, getDashboardFilters, getVisibleInfra } from "#lib/state.svelte";

  let { sidebarCollapsed = false, popout = false, onToggleSidebar = () => {}, onNavigate = (_tab: string) => {} }: {
    sidebarCollapsed?: boolean;
    popout?: boolean;
    onToggleSidebar?: () => void;
    onNavigate?: (tab: string) => void;
  } = $props();

  const dashboard = getDashboard();
  const filters = getDashboardFilters();
  const accountSettings = getAccountSettings();

  const viewerEnabled = $derived(dashboard.data?.config?.redisViewerEnabled ?? false);
  const targets = $derived(
    getVisibleInfra(dashboard.data?.infrastructure ?? [])
      .filter((p) => isRedisProbeKind(p.kind) && matchesInfrastructureFilter("redis", filters.tagFilter))
      .map((probe) => ({ id: redisProbeId(probe), probe })),
  );
  const connectedCount = $derived(targets.filter((t) => t.probe.status === "connected").length);

  let selectedTargetId = $state<string | null>(null);
  let selectedDb = $state(0);
  let activeSubTab = $state<RedisSubTab>("overview");
  let query = $state("");

  const selected = $derived(targets.find((t) => t.id === selectedTargetId) ?? targets[0] ?? null);
  const visible = $derived.by(() => {
    const q = query.trim().toLowerCase();
    return q ? targets.filter((t) => [t.probe.name, t.probe.host, String(t.probe.port), t.probe.status, t.probe.version ?? ""].join(" ").toLowerCase().includes(q)) : targets;
  });

  const normalizeSubTab = (raw: string | null): RedisSubTab => (raw === "keys" || raw === "cli" || raw === "integrations" ? raw : "overview");

  function routeParams(targetId: string | null, db: number, tab: RedisSubTab) {
    return { target: targetId, db: db > 0 ? String(db) : null, tab: tab !== "overview" ? tab : null };
  }

  function hashSuffix(): string {
    const sp = new URLSearchParams();
    for (const [k, v] of Object.entries(routeParams(selected?.id ?? selectedTargetId, selectedDb, activeSubTab))) {
      if (v) sp.set(k, v);
    }
    return sp.toString() ? `?${sp.toString()}` : "";
  }

  function syncHash(targetId: string | null, db: number, tab: RedisSubTab) {
    if (targetId) replaceHash("redis", routeParams(targetId, db, tab));
  }

  function select(id: string) {
    selectedTargetId = id;
    selectedDb = 0;
    syncHash(id, 0, activeSubTab);
  }

  function selectDb(db: number) {
    selectedDb = db;
    syncHash(selected?.id ?? selectedTargetId, db, activeSubTab);
  }

  function selectSubTab(tab: RedisSubTab) {
    activeSubTab = tab;
    syncHash(selected?.id ?? selectedTargetId, selectedDb, tab);
  }

  function openPopout() {
    const params = new URLSearchParams({ popout: "redis", account: accountSettings.activeAccountId });
    const url = `${window.location.pathname}?${params.toString()}#redis${hashSuffix()}`;
    window.open(url, `tarn-redis-${accountSettings.activeAccountId}`, "popup=yes,width=1280,height=860,menubar=no,toolbar=no,location=yes,resizable=yes,scrollbars=yes")?.focus();
  }

  function readRouteFromHash() {
    const qs = hashParams();
    const target = qs.get("target");
    if (target) selectedTargetId = target;
    const db = Number(qs.get("db") ?? "0");
    if (Number.isInteger(db) && db >= 0 && db <= 15) selectedDb = db;
    activeSubTab = normalizeSubTab(qs.get("tab"));
  }

  onMount(() => {
    readRouteFromHash();
    window.addEventListener("hashchange", readRouteFromHash);
    return () => window.removeEventListener("hashchange", readRouteFromHash);
  });
</script>

{#snippet emptyContent()}
  {#if !viewerEnabled}
    <h2>Redis viewer is disabled</h2>
    <p>Start Tarn with <code>--redis-viewer</code> (or <code>--rv</code>), or enable it in Settings.</p>
    <div class="blank-actions"><RcButton small onclick={() => onNavigate("settings?section=infra")}>Open Settings</RcButton></div>
  {:else}
    <h2>No Redis instances probed</h2>
    <p>Enable the Redis probe or register a <code>redis://host:port</code> service in Settings → Infrastructure.</p>
    <div class="blank-actions"><RcButton small onclick={() => onNavigate("settings?section=infra&add=service")}>Configure Infrastructure</RcButton></div>
  {/if}
{/snippet}

{#snippet detailView()}
  {#if selected}
    {#key selected.id}
      <RedisTargetDetail probe={selected.probe} {selectedDb} {activeSubTab} {popout} onSelectDb={selectDb} onSelectSubTab={selectSubTab} onPopout={openPopout} {onNavigate} />
    {/key}
  {/if}
{/snippet}

{#if popout}
  <div class="sec-shell popout">
    <header class="popout-bar">
      <div class="popout-brand">
        <DatabaseIcon size={15} />
        <span class="popout-title">Redis Viewer</span>
        <span class="scope-badge" title="Redis sits outside Tarn and is shared across all Tarn accounts">shared across accounts</span>
      </div>
      <div class="popout-controls">
        {#if targets.length > 0}
          <label class="popout-select">
            <span>Instance</span>
            <select value={selected?.id ?? ""} onchange={(e) => select((e.currentTarget as HTMLSelectElement).value)}>
              {#each targets as t (t.id)}<option value={t.id}>{t.probe.name} ({t.probe.host}:{t.probe.port})</option>{/each}
            </select>
          </label>
        {/if}
        <RcButton small variant="ghost" onclick={() => onNavigate(`redis${hashSuffix()}`)}><ArrowSquareOutIcon size={12} /> Full dashboard</RcButton>
      </div>
    </header>
    {#if dashboard.loading && !dashboard.data}
      <div class="layout popout-layout"><div class="sec-skeleton">{#each Array(4) as _, i (i)}<span style:--i={i}></span>{/each}</div></div>
    {:else if !viewerEnabled || targets.length === 0}
      <div class="sec-blank">{@render emptyContent()}</div>
    {:else}
      <div class="layout popout-layout">{@render detailView()}</div>
    {/if}
  </div>
{:else}
  <ResourceSection
    class="redis-sec"
    title="Redis"
    description="{targets.length} instance{targets.length === 1 ? '' : 's'} · {connectedCount} reachable · external service shared across account IDs"
    slug="redis"
    {sidebarCollapsed}
    {onToggleSidebar}
    items={visible}
    totalCount={targets.length}
    empty={!viewerEnabled || targets.length === 0}
    selectedId={selected?.id ?? null}
    getId={(t) => t.id}
    onSelect={(id) => select(id)}
    bind:query
    searchPlaceholder="Filter instances..."
    showTagFilter={false}
    listLabel="Instances"
    overviewLabel="Redis instances overview"
    switcherLabel="Redis instance switcher"
    skeletonCount={4}
  >
    {#snippet headerActions()}
      <RcButton small variant="ghost" onclick={() => onNavigate("settings?section=infra&add=service")} title="Register another Redis endpoint"><PlusIcon size={12} /> Add</RcButton>
      {#if viewerEnabled}
        <RcButton small onclick={openPopout} title="Open Redis viewer in a pop-out window"><ArrowSquareOutIcon size={12} /> Pop out</RcButton>
      {/if}
    {/snippet}

    {#snippet chip(t)}
      <span class="chip-dot" style:background={t.probe.status === "connected" ? "var(--accent-green, #10b981)" : t.probe.status === "refused" ? "var(--accent-amber, #f59e0b)" : "var(--accent-red, #fb7185)"}></span>
      <span class="chip-name">{t.probe.name}</span>
      <span class="chip-badge">{t.probe.host}:{t.probe.port}</span>
    {/snippet}

    {#snippet list({ onKeydown, toggleListCollapse })}
      <!-- svelte-ignore a11y_no_static_element_interactions -->
      <div class="sec-list" onkeydown={onKeydown}>
        <div class="list-intro">
          <div><span class="eyebrow">Instances</span><p>External Redis · shared across accounts.</p></div>
          <span class="list-count">{targets.length}</span>
        </div>
        <div class="search-row">
          <label class="sec-search">
            <MagnifyingGlassIcon size={12} />
            <input placeholder="Filter instances" bind:value={query} aria-label="Filter Redis instances" />
            <span class="count">{visible.length}</span>
          </label>
          <button type="button" class="collapse-list-btn" onclick={toggleListCollapse} title="Collapse instance list" aria-label="Collapse instance list">
            <SidebarSimpleIcon size={13} />
          </button>
        </div>
        <div class="sec-rows">
          {#each visible as t (t.id)}
            <RcListRow mono title={t.probe.name} sub={`${t.probe.host}:${t.probe.port}${t.probe.version ? ` · v${t.probe.version}` : ""}`} selected={t.id === selected?.id} onclick={() => select(t.id)}>
              {#snippet trailing()}
                <span class="row-meta">
                  <span class="status" data-state={t.probe.status.toLowerCase()}>{t.probe.status.toLowerCase()}</span>
                  {#if t.probe.status === "connected" && t.probe.latencyMs > 0}<span class="latency">{Math.round(t.probe.latencyMs)}ms</span>{/if}
                </span>
              {/snippet}
            </RcListRow>
          {:else}
            <p class="sec-none">No match for “{query}”</p>
          {/each}
        </div>
      </div>
    {/snippet}

    {#snippet emptyState()}{@render emptyContent()}{/snippet}
    {#snippet detail()}{@render detailView()}{/snippet}
  </ResourceSection>
{/if}

<style>
  :global(.redis-sec > .layout) { max-width: 1380px; }
  .popout-bar { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; padding: 0 0 12px; border-bottom: 1px solid var(--border-subtle); }
  .popout-brand { display: flex; align-items: center; gap: 8px; color: var(--text-primary); }
  .popout-title { font-size: 13.5px; font-weight: 600; }
  .scope-badge { padding: 2px 7px; border-radius: 5px; background: var(--bg-element); border: 1px solid var(--border-subtle); font-size: 10.5px; color: var(--text-tertiary); }
  .popout-controls { display: flex; align-items: center; gap: 10px; }
  .popout-select { display: inline-flex; align-items: center; gap: 6px; font-size: 11px; color: var(--text-tertiary); }
  .popout-select select { height: 28px; padding: 0 8px; border-radius: 6px; border: 1px solid var(--border-subtle); background: var(--bg-element); font: 11.5px var(--font-mono, ui-monospace, monospace); color: var(--text-primary); }
  .popout-layout { grid-template-columns: minmax(0, 1fr); max-width: none; padding-top: 14px; }
  .list-intro { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; padding: 1px 10px 3px; }
  .eyebrow { display: block; font-size: 10px; letter-spacing: 0.08em; text-transform: uppercase; color: var(--text-tertiary); }
  .list-intro p { margin-top: 3px; font-size: 11px; color: var(--text-secondary); }
  .list-count { font: 12px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); }
  .row-meta { display: flex; align-items: center; gap: 7px; }
  .status { font-size: 10px; color: var(--text-tertiary); text-transform: lowercase; }
  .status[data-state="connected"] { color: var(--accent-green); }
  .status[data-state="refused"] { color: var(--accent-amber); }
  .status[data-state="unreachable"], .status[data-state="error"] { color: var(--accent-red); }
  .latency { font: 10.5px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); }
  .blank-actions { margin-top: 14px; display: flex; justify-content: center; }
</style>
