<script lang="ts">
  import { onMount } from "svelte";
  import ResourceSection from "./resource-section.svelte";
  import RcListRow from "#lib/components/rack/rc-list-row.svelte";
  import PoolDetail from "#lib/components/cognito/pool-detail.svelte";
  import { matchesResourceFilter } from "#lib/filter-utils";
  import { hashParams, replaceHash } from "#lib/section-helpers";
  import { getDashboard, getDashboardFilters } from "#lib/state.svelte";

  let { sidebarCollapsed = false, onToggleSidebar = () => {} }: { sidebarCollapsed?: boolean; onToggleSidebar?: () => void } = $props();

  const dashboard = getDashboard(), filters = getDashboardFilters();
  const pools = $derived((dashboard.data?.cognitoPools ?? []).filter((p) => matchesResourceFilter("userpool", filters.tagFilter, p.tags)));
  const totalCodes = $derived(pools.reduce((n, p) => n + p.pendingCodes, 0));
  let selectedId = $state<string | null>(null), query = $state("");

  const selected = $derived(pools.find((p) => p.id === selectedId) ?? pools[0] ?? null);
  const visible = $derived.by(() => { const q = query.trim().toLowerCase(); return q ? pools.filter((p) => p.name.toLowerCase().includes(q) || p.id.toLowerCase().includes(q)) : pools; });
  const select = (id: string) => { selectedId = id; replaceHash("cognito", { pool: id }); };
  const readHash = () => { const pool = hashParams().get("pool"); if (pool) selectedId = pool; };

  onMount(() => {
    readHash();
    window.addEventListener("hashchange", readHash);
    return () => window.removeEventListener("hashchange", readHash);
  });
</script>

<ResourceSection title="Cognito" description="{pools.length} user pool{pools.length === 1 ? '' : 's'}{totalCodes ? ` · ${totalCodes} code${totalCodes === 1 ? '' : 's'} waiting` : ''} · email and SMS are never sent" chipTitle={(p) => `${p.name} (${p.users} users · ${p.id})`} slug="cognito" {sidebarCollapsed} {onToggleSidebar} showHeaderFilter={false} items={visible} totalCount={pools.length} empty={!pools.length} selectedId={selected?.id ?? null} getId={(p) => p.id} onSelect={(id) => select(id)} bind:query searchPlaceholder="Filter pools..." listLabel="User pool list" overviewLabel="User pools overview" switcherLabel="User pool switcher" skeletonCount={4}>
  {#snippet emptyState()}
    <h2>{filters.tagFilter ? "No user pools match this filter" : "No user pools yet"}</h2>
    <p>Create one with the AWS CLI, an SDK or Terraform (endpoint key <code>cognitoidp</code>) and it shows up here.</p>
    <pre>aws cognito-idp create-user-pool --pool-name my-app --endpoint-url {dashboard.data?.config.endpoint ?? "http://localhost:4566"}</pre>
  {/snippet}
  {#snippet chip(p)}
    <span class="chip-name">{p.name}</span>
    <span class="chip-badge">{p.users} user{p.users === 1 ? "" : "s"}</span>
    {#if p.pendingCodes}<span class="codes" title="Pending codes">{p.pendingCodes}</span>{/if}
  {/snippet}
  {#snippet row(p, isSelected)}
    <RcListRow title={p.name} sub="{p.users} user{p.users === 1 ? '' : 's'} · {p.id}" selected={isSelected} onclick={() => select(p.id)}>
      {#snippet trailing()}{#if p.pendingCodes}<span class="codes" title="Pending codes">{p.pendingCodes}</span>{/if}{/snippet}
    </RcListRow>
  {/snippet}
  {#snippet detail()}{#if selected}{#key selected.id}<PoolDetail summary={selected} refreshKey={dashboard.data?.timestamp} />{/key}{/if}{/snippet}
</ResourceSection>

<style>
  .codes { min-width: 20px; height: 20px; padding: 0 6px; border-radius: 6px; font-size: 10.5px; line-height: 18px; text-align: center; font-variant-numeric: tabular-nums; color: var(--accent-amber); border: 1px solid color-mix(in srgb, var(--accent-amber) 45%, transparent); background: color-mix(in srgb, var(--accent-amber) 10%, transparent); }
</style>
