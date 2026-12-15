<script lang="ts">
  import { onMount } from "svelte";
  import ResourceSection from "./resource-section.svelte";
  import RcListRow from "#lib/components/rack/rc-list-row.svelte";
  import FunctionDetail from "#lib/components/functions/function-detail.svelte";
  import { matchesResourceFilter } from "#lib/filter-utils";
  import { hashParams, replaceHash } from "#lib/section-helpers";
  import { getDashboard, getDashboardFilters } from "#lib/state.svelte";

  let { sidebarCollapsed = false, onToggleSidebar = () => {} }: { sidebarCollapsed?: boolean; onToggleSidebar?: () => void } = $props();

  const dashboard = getDashboard(), filters = getDashboardFilters(), compact = new Intl.NumberFormat("en-GB", { notation: "compact" });
  const functions = $derived((dashboard.data?.functions ?? []).filter((fn) => matchesResourceFilter("function", filters.tagFilter, fn.tags)));
  let query = $state(""), selectedName = $state<string | null>(null);

  const visible = $derived.by(() => { const q = query.trim().toLowerCase(); return q ? functions.filter((fn) => fn.name.toLowerCase().includes(q) || fn.runtime.toLowerCase().includes(q)) : functions; });
  const selected = $derived(functions.find((fn) => fn.name === selectedName) ?? functions[0] ?? null);
  const activeCount = $derived(functions.filter((fn) => fn.state.toLowerCase() === "active").length);
  const failedCount = $derived(functions.filter((fn) => fn.state.toLowerCase() === "failed").length);
  const totalInvocations = $derived(functions.reduce((n, fn) => n + (fn.invocations ?? 0), 0));
  const select = (name: string) => { selectedName = name; replaceHash("functions", { fn: name }); };

  onMount(() => { const fn = hashParams().get("fn"); if (fn) selectedName = fn; });
</script>

<ResourceSection title="Lambda Functions" description="{functions.length} functions · {activeCount} active · {totalInvocations.toLocaleString('en-GB')} invocations" chipTitle={(fn) => `${fn.name} (${fn.runtime} · ${fn.memoryMB} MB)`} slug="functions" {sidebarCollapsed} {onToggleSidebar} items={visible} totalCount={functions.length} empty={!functions.length} selectedId={selected?.name ?? null} getId={(fn) => fn.name} onSelect={(name) => select(name)} bind:query searchPlaceholder="Filter functions..." listLabel="Function list" overviewLabel="Functions overview" switcherLabel="Function switcher" skeletonCount={6}>
  {#snippet emptyState()}
    <h2>No functions yet</h2>
    <p>Create one with <code>aws lambda create-function</code> or deploy through your IaC, and it appears here.</p>
  {/snippet}
  {#snippet toolbarStats()}
    <span class="toolbar-stat" title="{activeCount} active functions"><span class="status-dot green"></span><span>{activeCount} active</span></span>
    <span class="toolbar-stat" title="{totalInvocations.toLocaleString('en-GB')} invocations"><span class="status-dot blue"></span><span>{totalInvocations.toLocaleString('en-GB')} invocations</span></span>
    {#if failedCount > 0}<span class="toolbar-stat" title="{failedCount} failed functions"><span class="status-dot red"></span><span>{failedCount} failed</span></span>{/if}
  {/snippet}
  {#snippet chip(fn)}
    {@const st = fn.state.toLowerCase()}
    <span class="chip-dot" style:background={st === "active" ? "var(--accent-green, #10b981)" : st === "failed" ? "var(--accent-red, #fb7185)" : "var(--accent-amber, #f59e0b)"}></span>
    <span class="chip-name">{fn.name}</span>
    <span class="chip-badge">{fn.invocations ? `${fn.invocations} calls` : fn.runtime}</span>
  {/snippet}
  {#snippet row(fn, isSelected)}
    {@const st = fn.state.toLowerCase()}
    <RcListRow mono title={fn.name} sub="{fn.runtime} · {fn.memoryMB} MB" selected={isSelected} onclick={() => select(fn.name)}>
      {#snippet trailing()}
        {#if st !== "active"}<span class="text-[10px] px-1.5 py-px rounded-md" style:color={st === "failed" ? "var(--accent-red)" : "var(--accent-amber)"} style:background="color-mix(in srgb, {st === 'failed' ? 'var(--accent-red)' : 'var(--accent-amber)'} 10%, transparent)">{st}</span>
        {:else if fn.invocations}<span class="font-mono text-[10.5px] text-[var(--text-tertiary)] tabular-nums" title="{fn.invocations} invocations">{compact.format(fn.invocations)}</span>{/if}
      {/snippet}
    </RcListRow>
  {/snippet}
  {#snippet detail()}{#if selected}{#key selected.name}<FunctionDetail fn={selected} data={dashboard.data} />{/key}{/if}{/snippet}
</ResourceSection>
