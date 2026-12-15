<script lang="ts">
  import { onMount } from "svelte";
  import { DownloadSimpleIcon } from "phosphor-svelte";
  import ResourceSection from "./resource-section.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import RcListRow from "#lib/components/rack/rc-list-row.svelte";
  import GatewayDetail from "#lib/components/gateways/gateway-detail.svelte";
  import { matchesResourceFilter } from "#lib/filter-utils";
  import { hashParams, replaceHash } from "#lib/section-helpers";
  import { getDashboard, getDashboardFilters } from "#lib/state.svelte";
  import { buildCombinedCollection, downloadJSON } from "#lib/postman";

  let { sidebarCollapsed = false, onToggleSidebar = () => {} }: { sidebarCollapsed?: boolean; onToggleSidebar?: () => void } = $props();

  const dashboard = getDashboard(), filters = getDashboardFilters();
  const gateways = $derived((dashboard.data?.gateways ?? []).filter((g) => matchesResourceFilter("gateway", filters.tagFilter, g.tags)));
  let query = $state(""), selectedGatewayId = $state<string | null>(null);

  const visible = $derived.by(() => { const q = query.trim().toLowerCase(); return q ? gateways.filter((g) => `${g.name} ${g.protocolType} ${g.defaultStage}`.toLowerCase().includes(q)) : gateways; });
  const selected = $derived(gateways.find((g) => g.apiId === selectedGatewayId) ?? gateways[0] ?? null);
  const totalRoutes = $derived(gateways.reduce((s, g) => s + (g.routes ?? 0), 0));
  const totalIntegrations = $derived(gateways.reduce((s, g) => s + (g.integrations ?? 0), 0));
  const select = (apiId: string) => { selectedGatewayId = apiId; replaceHash("gateways", { api: apiId }); };

  onMount(() => { const api = hashParams().get("api"); if (api) selectedGatewayId = api; });
</script>

<ResourceSection title="API Gateways" description="{gateways.length} gateways · {totalRoutes} routes · {totalIntegrations} integrations" chipTitle={(g) => `${g.name} (${g.protocolType} · ${g.routes} routes)`} slug="gateways" {sidebarCollapsed} {onToggleSidebar} items={visible} totalCount={gateways.length} empty={!gateways.length} selectedId={selected?.apiId ?? null} getId={(g) => g.apiId} onSelect={(id) => select(id)} bind:query searchPlaceholder="Filter gateways..." listLabel="Gateway list" overviewLabel="Gateways overview" switcherLabel="Gateway switcher" skeletonCount={6}>
  {#snippet headerActions()}
    {#if gateways.length}<RcButton onclick={() => downloadJSON("tarn-all-gateways.postman_collection.json", buildCombinedCollection(gateways))}><DownloadSimpleIcon size={12} />Export Postman</RcButton>{/if}
  {/snippet}
  {#snippet emptyState()}
    <h2>No gateways yet</h2>
    <p>Create one with <code>aws apigatewayv2 create-api</code> or deploy through your IaC, and it appears here.</p>
  {/snippet}
  {#snippet toolbarStats()}
    <span class="toolbar-stat" title="{totalRoutes} total routes"><span class="status-dot blue"></span><span>{totalRoutes} routes</span></span>
    <span class="toolbar-stat" title="{totalIntegrations} total integrations"><span class="status-dot green"></span><span>{totalIntegrations} integrations</span></span>
  {/snippet}
  {#snippet chip(g)}
    <span class="chip-dot" style:background="var(--accent-blue, #3b82f6)"></span>
    <span class="chip-name">{g.name}</span>
    <span class="chip-badge">{g.protocolType} · {g.routes}r</span>
  {/snippet}
  {#snippet row(g, isSelected)}
    <RcListRow mono title={g.name} sub="{g.protocolType} {g.version} · {g.routes} routes" selected={isSelected} onclick={() => select(g.apiId)}>
      {#snippet trailing()}{#if g.integrations > 0}<span class="font-mono text-[10.5px] text-[var(--text-tertiary)] tabular-nums" title="{g.integrations} integrations">{g.integrations}</span>{/if}{/snippet}
    </RcListRow>
  {/snippet}
  {#snippet detail()}{#if selected}{#key selected.apiId}<GatewayDetail gateway={selected} />{/key}{/if}{/snippet}
</ResourceSection>
