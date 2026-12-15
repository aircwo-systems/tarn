<script lang="ts">
  import { onMount } from "svelte";
  import { MagnifyingGlassIcon, SidebarSimpleIcon } from "phosphor-svelte";
  import ResourceSection from "./resource-section.svelte";
  import RcListRow from "#lib/components/rack/rc-list-row.svelte";
  import RcTonePill from "#lib/components/rack/rc-tone-pill.svelte";
  import KeyDetail from "#lib/components/kms/key-detail.svelte";
  import { matchesResourceFilter } from "#lib/filter-utils";
  import { hashParams, replaceHash } from "#lib/section-helpers";
  import { getDashboard, getDashboardFilters } from "#lib/state.svelte";
  import { kmsKeyIsNamed, kmsKeyMatches, kmsKeyName, kmsOperationCount, kmsStateLabel, kmsStateTone } from "#lib/kms";

  let { sidebarCollapsed = false, onToggleSidebar = () => {}, onNavigate = () => {} }: {
    sidebarCollapsed?: boolean; onToggleSidebar?: () => void; onNavigate?: (target: string) => void;
  } = $props();

  const dashboard = getDashboard(), filters = getDashboardFilters();
  const keys = $derived((dashboard.data?.kmsKeys ?? []).filter((k) => matchesResourceFilter("kmskey", filters.tagFilter, k.tags)));
  const aliasCount = $derived(keys.reduce((n, k) => n + k.aliases.length, 0));
  let selectedRef = $state<string | null>(null), query = $state("");

  const selected = $derived((selectedRef && keys.find((k) => kmsKeyIsNamed(k, selectedRef!))) || keys[0] || null);
  const visible = $derived(keys.filter((k) => kmsKeyMatches(k, query)));
  const groups = $derived([
    { label: "Customer managed", keys: visible.filter((k) => k.manager !== "AWS") },
    { label: "AWS managed", keys: visible.filter((k) => k.manager === "AWS") },
  ].filter((g) => g.keys.length > 0));
  const ordered = $derived(groups.flatMap((g) => g.keys));
  const endpoint = $derived(dashboard.data?.config?.endpoint ?? "http://localhost:4566");

  const select = (id: string) => { selectedRef = id; replaceHash("kms", { key: id }); };
  const readHash = () => { const ref = hashParams().get("key"); if (ref) selectedRef = ref; };

  onMount(() => {
    readHash();
    window.addEventListener("hashchange", readHash);
    return () => window.removeEventListener("hashchange", readHash);
  });
</script>

<ResourceSection title="KMS" description="{keys.length} key{keys.length === 1 ? '' : 's'} · {aliasCount} alias{aliasCount === 1 ? '' : 'es'} · usage counted since Tarn started" chipTitle={(k) => `${kmsKeyName(k)} (${kmsStateLabel(k.state)})`} slug="kms" {sidebarCollapsed} {onToggleSidebar} items={ordered} totalCount={keys.length} empty={!keys.length} selectedId={selected?.id ?? null} getId={(k) => k.id} onSelect={(id) => select(id)} bind:query searchPlaceholder="Filter keys..." listLabel="Key list" overviewLabel="Keys overview" switcherLabel="Key switcher" skeletonCount={4}>
  {#snippet emptyState()}
    <h2>{filters.tagFilter ? "No keys match this filter" : "No KMS keys yet"}</h2>
    <p>Create one with the AWS CLI or Terraform, or point a Cognito pool's <code>KMSKeyID</code> at one, and it shows up here.</p>
    <pre>aws --endpoint-url {endpoint} kms create-key --description app</pre>
  {/snippet}
  {#snippet chip(k)}
    <span class="chip-name">{kmsKeyName(k)}</span>
    {#if k.state !== "Enabled"}<span class="chip-badge">{kmsStateLabel(k.state)}</span>{/if}
  {/snippet}
  {#snippet list({ onKeydown, toggleListCollapse })}
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div class="sec-list" onkeydown={onKeydown}>
      <div class="search-row">
        <label class="sec-search"><MagnifyingGlassIcon size={12} /><input placeholder="Filter keys" bind:value={query} aria-label="Filter keys" /><span class="count">{visible.length}</span></label>
        <button type="button" class="collapse-list-btn" onclick={toggleListCollapse} title="Collapse key list" aria-label="Collapse key list"><SidebarSimpleIcon size={13} /></button>
      </div>
      {#each groups as group (group.label)}
        <div class="sec-group">
          {#if groups.length > 1 || group.label !== "Customer managed"}<h3 class="sec-group-title">{group.label}</h3>{/if}
          <div class="sec-rows">
            {#each group.keys as k (k.id)}
              <RcListRow mono title={kmsKeyName(k)} sub={k.description || (k.aliases.length ? k.id : "No alias")} selected={k.id === selected?.id} onclick={() => select(k.id)}>
                {#snippet trailing()}
                  {#if k.state !== "Enabled"}<RcTonePill tone={kmsStateTone(k.state)}>{kmsStateLabel(k.state)}</RcTonePill>
                  {:else if k.usage.failures}<span class="text-[10.5px] whitespace-nowrap tabular-nums text-[var(--accent-red)]">{k.usage.failures} failed</span>
                  {:else}<span class="text-[10.5px] whitespace-nowrap tabular-nums text-[var(--text-tertiary)]">{kmsOperationCount(k)} ops</span>{/if}
                {/snippet}
              </RcListRow>
            {/each}
          </div>
        </div>
      {:else}<p class="sec-none">No match for “{query}”</p>{/each}
    </div>
  {/snippet}
  {#snippet detail()}{#if selected}{#key selected.id}<KeyDetail key={selected} {onNavigate} />{/key}{/if}{/snippet}
</ResourceSection>
