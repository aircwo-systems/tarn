<script lang="ts">
  import { onMount } from "svelte";
  import ResourceSection from "./resource-section.svelte";
  import RcListRow from "#lib/components/rack/rc-list-row.svelte";
  import SecretDetail from "#lib/components/secrets/secret-detail.svelte";
  import { matchesResourceFilter } from "#lib/filter-utils";
  import { hashParams, replaceHash } from "#lib/section-helpers";
  import { getDashboard, getDashboardFilters } from "#lib/state.svelte";
  import { timeAgo } from "#lib/utils";

  let { sidebarCollapsed = false, onToggleSidebar = () => {} }: { sidebarCollapsed?: boolean; onToggleSidebar?: () => void } = $props();

  const dashboard = getDashboard(), filters = getDashboardFilters();
  const secrets = $derived((dashboard.data?.secrets ?? []).filter((s) => matchesResourceFilter("secret", filters.tagFilter, s.tags)));
  let selectedName = $state<string | null>(null), query = $state("");

  const selected = $derived(secrets.find((s) => s.name === selectedName) ?? secrets[0] ?? null);
  const visible = $derived.by(() => { const q = query.trim().toLowerCase(); return q ? secrets.filter((s) => s.name.toLowerCase().includes(q) || (s.description ?? "").toLowerCase().includes(q)) : secrets; });
  const select = (name: string) => { selectedName = name; replaceHash("secrets", { name }); };

  onMount(() => { selectedName = hashParams().get("name"); });
</script>

<ResourceSection title="Secrets Manager" description="{secrets.length} secret{secrets.length === 1 ? '' : 's'} · values stay hidden until revealed" chipTitle={(s) => `${s.name} (${s.description || "Secret"})`} slug="secrets" {sidebarCollapsed} {onToggleSidebar} items={visible} totalCount={secrets.length} empty={!secrets.length} selectedId={selected?.name ?? null} getId={(s) => s.name} onSelect={(name) => select(name)} bind:query searchPlaceholder="Filter secrets..." listLabel="Secret list" overviewLabel="Secrets overview" switcherLabel="Secret switcher">
  {#snippet emptyState()}
    <h2>{filters.tagFilter ? "No secrets match this filter" : "No secrets yet"}</h2>
    <p>Create one from your terminal, or deploy through your IaC, and it shows up here.</p>
    <pre>tarn secrets create --name my-secret --value '&#123;"password":"hunter2"&#125;'</pre>
  {/snippet}
  {#snippet chip(s)}
    <span class="chip-dot" style:background="var(--accent-amber, #f59e0b)"></span>
    <span class="chip-name">{s.name}</span>
    <span class="chip-badge">{timeAgo(s.lastChangedDate)}</span>
  {/snippet}
  {#snippet row(s, isSelected)}
    <RcListRow mono title={s.name} sub={s.description || `${s.tagCount} tag${s.tagCount === 1 ? "" : "s"}`} selected={isSelected} onclick={() => select(s.name)}>
      {#snippet trailing()}<span class="text-[10.5px] whitespace-nowrap text-[var(--text-tertiary)]">{timeAgo(s.lastChangedDate)}</span>{/snippet}
    </RcListRow>
  {/snippet}
  {#snippet detail()}{#if selected}{#key selected.name}<SecretDetail secret={selected} />{/key}{/if}{/snippet}
</ResourceSection>
