<script lang="ts">
  import { matchesInfrastructureFilter } from "#lib/filter-utils";
  import { onMount } from "svelte";
  import { replaceState } from "$app/navigation";
  import { MagnifyingGlassIcon, PlusIcon, SidebarSimpleIcon, DatabaseIcon } from "phosphor-svelte";
  import SectionHeader from "./section-header.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import RcListRow from "#lib/components/rack/rc-list-row.svelte";
  import RcResizableAside from "#lib/components/rack/rc-resizable-aside.svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcKv from "#lib/components/rack/rc-kv.svelte";
  import RcStat from "#lib/components/rack/rc-stat.svelte";
  import RcTonePill, { type Tone } from "#lib/components/rack/rc-tone-pill.svelte";
  import { isRedisProbeKind } from "#lib/redis";
  import { getDashboard, getDashboardFilters, getVisibleInfra } from "#lib/state.svelte";
  import { infraKindCssVar, normalizeTopologyInfraKind } from "#lib/components/topology/topology-canvas-theme";
  import type { InfraConnection, InfraProbe } from "#lib/types";
  import { formatDate, timeAgo } from "#lib/utils";

  let { sidebarCollapsed = false, onToggleSidebar = () => {}, onNavigate = (_tab: string) => {} }: {
    sidebarCollapsed?: boolean; onToggleSidebar?: () => void; onNavigate?: (tab: string) => void;
  } = $props();

  const dashboard = getDashboard(), filters = getDashboardFilters();
  const redisViewerEnabled = $derived(dashboard.data?.config?.redisViewerEnabled ?? false);
  const KIND_LABELS: Record<string, string> = { docker: "Docker", postgresql: "PostgreSQL", redis: "Redis", mysql: "MySQL", mongodb: "MongoDB", http: "HTTP service", tcp: "TCP service" };
  const EVIDENCE_LABELS: Record<string, string> = { env: "env var", secret: "secret value" };
  type Service = InfraProbe & { id: string; userAdded: boolean; usedBy: InfraConnection[] };

  const services = $derived.by<Service[]>(() => {
    const connections = dashboard.data?.connections ?? [];
    return getVisibleInfra(dashboard.data?.infrastructure ?? [])
      .filter((p) => matchesInfrastructureFilter(normalizeTopologyInfraKind(p.kind), filters.tagFilter))
      .map((p) => { const id = `${p.kind}-${p.host}-${p.port}`; return { ...p, id, userAdded: p.source === "user", usedBy: connections.filter((c) => c.targetId === id) }; })
      .sort((a, b) => Number(b.status === "connected") - Number(a.status === "connected") || Number(b.userAdded) - Number(a.userAdded) || a.name.localeCompare(b.name));
  });

  const userAddedCount = $derived(services.filter((s) => s.userAdded).length);
  const connectedCount = $derived(services.filter((s) => s.status === "connected").length);

  let selectedId = $state<string | null>(null), listCollapsed = $state(false), query = $state("");
  const selected = $derived(services.find((s) => s.id === selectedId) ?? services[0] ?? null);

  function address(s: InfraProbe): string {
    if (s.url) return s.url.replace(/^https?:\/\//, "");
    return s.port > 0 ? `${s.host}:${s.port}` : normalizeTopologyInfraKind(s.kind) === "docker" ? "daemon socket" : s.host;
  }
  const kindLabel = (kind: string) => { const k = kind.toLowerCase(); return KIND_LABELS[k === "https" ? "http" : k] ?? KIND_LABELS[normalizeTopologyInfraKind(kind)] ?? kind; };
  const statusTone = (status: string): Exclude<Tone, "neutral"> => status === "connected" ? "green" : status === "refused" ? "amber" : "red";
  const openAddService = () => onNavigate("settings?section=infra&add=service");
  const select = (id: string) => { selectedId = id; replaceState(`#services?${new URLSearchParams({ id })}`, {}); };
  const toggleListCollapse = () => { listCollapsed = !listCollapsed; try { localStorage.setItem("tarn-services-list-collapsed", String(listCollapsed)); } catch {} };

  const visible = $derived.by(() => {
    const q = query.trim().toLowerCase();
    return q ? services.filter((s) => s.name.toLowerCase().includes(q) || s.kind.toLowerCase().includes(q) || address(s).includes(q)) : services;
  });

  function onKeydown(e: KeyboardEvent) {
    if (!["ArrowDown", "ArrowUp", "ArrowLeft", "ArrowRight"].includes(e.key) || !visible.length) return;
    e.preventDefault();
    const idx = visible.findIndex((s) => s.id === selected?.id);
    const forward = e.key === "ArrowDown" || e.key === "ArrowRight";
    select(visible[forward ? Math.min(visible.length - 1, idx + 1) : Math.max(0, idx - 1)].id);
  }

  onMount(() => {
    selectedId = new URLSearchParams(window.location.hash.split("?")[1] ?? "").get("id");
    try { const saved = localStorage.getItem("tarn-services-list-collapsed"); if (saved !== null) listCollapsed = saved === "true"; } catch {}
  });

  const details = $derived(selected ? [
    { label: "Name", value: selected.name },
    { label: "Kind", value: kindLabel(selected.kind) },
    { label: "Address", value: selected.url || address(selected), mono: true },
    { label: "Host", value: `${selected.host}:${selected.port}`, mono: true, dim: true },
    { label: "Source", value: selected.userAdded ? "Added in settings" : "Backend probe" },
    { label: "Version", value: selected.version || "--", mono: true, dim: true },
    { label: "Last probed", value: formatDate(selected.probedAt) },
  ] : []);
</script>

<div class="sec-shell">
  <SectionHeader title="Services" description="{services.length} service{services.length === 1 ? '' : 's'} · {userAddedCount} added by you · {connectedCount} reachable" {sidebarCollapsed} {onToggleSidebar}>
    {#snippet actions()}
      <div class="header-filter">
        <MagnifyingGlassIcon size={12} />
        <input placeholder="Filter services..." bind:value={query} aria-label="Filter services" />
        {#if query}<button type="button" class="clear-query-btn" onclick={() => (query = "")} aria-label="Clear filter">&times;</button>{/if}
      </div>
      <button type="button" class="add-service" onclick={openAddService}><PlusIcon size={12} weight="bold" /> Add service</button>
    {/snippet}
  </SectionHeader>

  {#if dashboard.loading && !dashboard.data}
    <div class="layout"><div class="sec-skeleton">{#each Array(5) as _, i (i)}<span style:--i={i}></span>{/each}</div></div>
  {:else if services.length === 0}
    <div class="sec-blank">
      <h2>No services yet</h2>
      <p>Enable probes or add your own services (APIs, local apps) in settings and they show up here.</p>
      <button type="button" class="link" onclick={openAddService}>Add a service</button>
    </div>
  {:else}
    <div class="layout" class:list-collapsed={listCollapsed}>
      {#if listCollapsed}
        <div class="services-toolbar" role="toolbar" aria-label="Services overview">
          <div class="toolbar-leading">
            <button type="button" class="expand-list-btn" onclick={toggleListCollapse} title="Expand service list" aria-label="Expand service list">
              <SidebarSimpleIcon size={13} weight="fill" /><span class="expand-label">Service list</span><span class="count-badge">{services.length}</span>
            </button>
            {#if sidebarCollapsed}
              <span class="toolbar-divider" aria-hidden="true"></span>
              <div class="toolbar-stats">
                <span class="toolbar-stat connected" title="{connectedCount} of {services.length} services reachable"><span class="status-dot green"></span><span>{connectedCount} reachable</span></span>
                {#if services.length - connectedCount > 0}<span class="toolbar-stat offline" title="{services.length - connectedCount} services offline or refused"><span class="status-dot amber"></span><span>{services.length - connectedCount} offline</span></span>{/if}
                {#if userAddedCount > 0}<span class="toolbar-stat user-added" title="{userAddedCount} services added in settings"><span>{userAddedCount} custom</span></span>{/if}
              </div>
            {/if}
          </div>
          <div class="toolbar-trailing">
            <!-- svelte-ignore a11y_no_static_element_interactions -->
            <div class="service-chips-row" role="tablist" tabindex="0" aria-label="Service switcher" onkeydown={onKeydown}>
              {#each visible as s (s.id)}
                <button type="button" role="tab" class="service-chip" class:selected={s.id === selected?.id} aria-selected={s.id === selected?.id} onclick={() => select(s.id)} title="{s.name} ({kindLabel(s.kind)} · {address(s)})">
                  <span class="chip-dot" style:background={s.status === "connected" ? "var(--accent-green, #10b981)" : s.status === "refused" ? "var(--accent-amber, #f59e0b)" : "var(--accent-red, #fb7185)"}></span>
                  <span class="chip-name">{s.name}</span>
                  {#if s.status === "connected" && s.latencyMs > 0}<span class="chip-latency">{Math.round(s.latencyMs)}ms</span>{/if}
                </button>
              {:else}
                <span class="chips-none">No match for "{query}"</span>
              {/each}
            </div>
          </div>
        </div>
      {:else}
        <RcResizableAside storageKey="tarn-services-list-width" collapsible={true} onToggleCollapse={toggleListCollapse}>
          <!-- svelte-ignore a11y_no_static_element_interactions -->
          <div class="sec-list" onkeydown={onKeydown}>
            <div class="search-row">
              <label class="sec-search">
                <MagnifyingGlassIcon size={12} />
                <input placeholder="Filter services" bind:value={query} aria-label="Filter services" />
                <span class="count">{visible.length}</span>
              </label>
              <button type="button" class="collapse-list-btn" onclick={toggleListCollapse} title="Collapse service list" aria-label="Collapse service list"><SidebarSimpleIcon size={13} /></button>
            </div>
            <div class="sec-rows">
              {#each visible as s (s.id)}
                <RcListRow title={s.name} sub="{kindLabel(s.kind)} · {address(s)}" selected={s.id === selected?.id} onclick={() => select(s.id)}>
                  {#snippet trailing()}
                    <span class="trail">
                      {#if s.userAdded}<span class="added">added</span>{/if}
                      <span class="kind-bar" style:background={infraKindCssVar(s.kind)}></span>
                    </span>
                  {/snippet}
                </RcListRow>
              {:else}
                <p class="sec-none">No match for “{query}”</p>
              {/each}
            </div>
          </div>
        </RcResizableAside>
      {/if}

      {#if selected}
        {#key selected.id}
          <div class="detail">
            <header class="hero">
              <div class="identity">
                <h1 title={selected.name}>{selected.name}</h1>
                <div class="subline"><span>{kindLabel(selected.kind)}</span><i></i><span class="mono">{address(selected)}</span></div>
              </div>
              <div class="hero-right">
                {#if isRedisProbeKind(selected.kind)}
                  {#if redisViewerEnabled}
                    <RcButton small onclick={() => onNavigate(`redis?target=${encodeURIComponent(selected.id)}`)}><DatabaseIcon size={12} /> Open Redis Viewer</RcButton>
                  {:else}
                    <RcButton small variant="ghost" onclick={() => onNavigate("settings?section=infra")} title="Enable Redis Viewer in Settings or pass --redis-viewer / --rv"><DatabaseIcon size={12} /> Enable Redis Viewer</RcButton>
                  {/if}
                {/if}
                <RcTonePill tone={statusTone(selected.status)}>{selected.status}</RcTonePill>
              </div>
            </header>

            <div class="stats">
              <RcStat label="Status" value={selected.status} tone={statusTone(selected.status)} sub={selected.error || "last probe"} />
              <RcStat label="Latency" value={selected.status === "connected" ? `${Math.round(selected.latencyMs)}ms` : "--"} sub="probe round-trip" />
              <RcStat label="Used by" value={selected.usedBy.length} sub="inferred links" />
              <RcStat label="Probed" value={timeAgo(selected.probedAt)} sub={formatDate(selected.probedAt)} />
            </div>

            <RcPanel title="Details" index={0}><RcKv items={details} labelWidth="7rem" /></RcPanel>

            <RcPanel title="Used by" description="Resources linked to this service on the canvas" index={1}>
              {#if selected.usedBy.length}
                <ul class="links">
                  {#each selected.usedBy as c (c.sourceFunction + c.source)}
                    <li>
                      <button type="button" class="link-row" onclick={() => onNavigate("functions")}>
                        <span class="mono">{c.sourceFunction}</span>
                        <span class="evidence">{EVIDENCE_LABELS[c.evidence] ?? c.evidence}{c.source ? ` · ${c.source.replace(/^secret:/, "")}` : ""}</span>
                      </button>
                    </li>
                  {/each}
                </ul>
              {:else}
                <p class="note">No links detected yet. A function links here when an env var, or a secret it references by name or ARN, contains this host and port. Hosts must match as written (an IP won't match a hostname for the same machine).</p>
              {/if}
            </RcPanel>

            {#if selected.error}<RcPanel title="Last error" index={2}><pre>{selected.error}</pre></RcPanel>{/if}
          </div>
        {/key}
      {/if}
    </div>
  {/if}
</div>

<style>
  .hero-right { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .mono { font-family: var(--font-mono, ui-monospace, monospace); }
  .toolbar-stat.user-added { font-size: 10.5px; padding: 2px 7px; border-radius: 6px; border: 1px solid var(--border-subtle); color: var(--text-tertiary); }
  .trail { display: inline-flex; align-items: center; gap: 8px; }
  .added { height: 18px; padding: 0 6px; border-radius: 6px; font-size: 10px; line-height: 16px; border: 1px solid var(--border-subtle); color: var(--text-tertiary); }
  .kind-bar { width: 3px; height: 14px; border-radius: 2px; }
  .add-service { display: inline-flex; align-items: center; gap: 6px; height: 28px; padding: 0 10px; border-radius: 8px; border: 1px solid var(--border-subtle); font-size: 12px; background: #ffffff; color: var(--text-primary); transition: border-color 120ms ease, transform 120ms ease, box-shadow 120ms ease; box-shadow: 0 1px 2px rgba(0, 0, 0, 0.03); }
  :global(.dark) .add-service { background: var(--bg-element); box-shadow: none; }
  .add-service:hover { border-color: var(--border-default); box-shadow: 0 1px 3px rgba(0, 0, 0, 0.06); }
  .add-service:active, .link:active { transform: scale(0.96); }
  .detail { display: flex; flex-direction: column; gap: 14px; min-width: 0; }
  .hero { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; padding: 4px 2px 2px; }
  .identity { min-width: 0; }
  h1 { font: 600 19px var(--font-mono, ui-monospace, monospace); letter-spacing: -0.02em; color: var(--text-primary); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .subline { display: flex; align-items: center; gap: 8px; margin-top: 4px; font-size: 11.5px; color: var(--text-tertiary); }
  .subline i { width: 3px; height: 3px; border-radius: 1px; background: var(--border-default); }
  .stats { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 16px; padding: 14px 2px 10px; animation: statsIn 320ms var(--ease-snappy) both; }
  @keyframes statsIn { from { opacity: 0; transform: translateY(4px); } }
  @media (max-width: 1100px) { .stats { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
  .links { display: flex; flex-direction: column; gap: 2px; }
  .link-row { display: flex; align-items: center; justify-content: space-between; gap: 12px; width: 100%; height: 32px; padding: 0 10px; border-radius: 8px; text-align: left; font-size: 12px; color: var(--text-primary); transition: background 120ms ease; }
  .link-row:hover { background: var(--bg-element-hover); }
  .evidence { font-size: 11px; color: var(--text-tertiary); }
  .note { padding: 14px 12px; border-radius: 8px; background: var(--bg-app); font-size: 11.5px; color: var(--text-tertiary); }
  pre { padding: 10px 12px; border-radius: 8px; background: var(--bg-app); font: 11.5px/1.6 var(--font-mono, ui-monospace, monospace); color: var(--accent-red); white-space: pre-wrap; word-break: break-word; }
  .link { margin-top: 12px; height: 28px; padding: 0 12px; border-radius: 8px; font-size: 12px; border: 1px solid var(--border-subtle); color: var(--text-primary); transition: border-color 120ms ease; }
  .link:hover { border-color: var(--border-default); }
  @media (prefers-reduced-motion: reduce) { .stats { animation: none; } }
</style>
