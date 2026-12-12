<script lang="ts">
  import { MagnifyingGlassIcon, SidebarSimpleIcon } from "phosphor-svelte";
  import RcListRow from "#lib/components/rack/rc-list-row.svelte";
  import type { QueueSummary } from "#lib/types";

  let { queues, selectedName, onselect, selection = null, ontoggleselect = null, query = $bindable(""), onToggleCollapse }: {
    queues: QueueSummary[];
    selectedName: string | null;
    onselect: (name: string) => void;
    selection?: Set<string> | null;
    ontoggleselect?: ((name: string) => void) | null;
    query?: string;
    onToggleCollapse?: () => void;
  } = $props();

  const fmt = new Intl.NumberFormat("en-GB", { notation: "compact" });
  const visible = $derived.by(() => {
    const q = query.trim().toLowerCase();
    return q ? queues.filter((queue) => queue.name.toLowerCase().includes(q)) : queues;
  });

  function onKeydown(e: KeyboardEvent) {
    if ((e.key !== "ArrowDown" && e.key !== "ArrowUp") || visible.length === 0) return;
    e.preventDefault();
    const idx = visible.findIndex((q) => q.name === selectedName);
    const next = e.key === "ArrowDown" ? Math.min(visible.length - 1, idx + 1) : Math.max(0, idx - 1);
    onselect(visible[next].name);
  }
</script>

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div class="sec-list" onkeydown={onKeydown}>
  <div class="search-row">
    <label class="sec-search">
      <MagnifyingGlassIcon size={12} />
      <input placeholder="Filter queues" bind:value={query} aria-label="Filter queues" />
      <span class="count">{visible.length}</span>
    </label>
    {#if onToggleCollapse}
      <button type="button" class="collapse-list-btn" onclick={onToggleCollapse} title="Collapse queue list" aria-label="Collapse queue list">
        <SidebarSimpleIcon size={13} />
      </button>
    {/if}
  </div>

  <div class="sec-rows">
    {#each visible as queue (queue.name)}
      <div class="row" class:selected={queue.name === selectedName}>
        {#if selection && ontoggleselect}
          {@const toggle = ontoggleselect}
          <input type="checkbox" class="pick" checked={selection.has(queue.name)} onchange={() => toggle(queue.name)} onclick={(e) => e.stopPropagation()} aria-label={`Target ${queue.name} for disruptor`} title="Target for disruptor" />
        {/if}
        <RcListRow mono title={queue.name} sub="{queue.fifo ? 'FIFO' : 'Standard'} · {queue.approxVisible} visible" selected={queue.name === selectedName} onclick={() => onselect(queue.name)}>
          {#snippet trailing()}
            {#if queue.disruptEnabled}
              <span class="state disrupted" title="Disruptor armed: ~{queue.disruptFailureRate ?? '?'}% sends fail ({queue.disruptCode ?? 'ServiceUnavailable'})">disrupt</span>
            {/if}
            {#if (queue.approxStale ?? 0) > 0}
              <span class="state failed">{fmt.format(queue.approxStale ?? 0)} stale</span>
            {:else if queue.approxVisible > 0}
              <span class="calls" title="{queue.approxVisible} visible messages">{fmt.format(queue.approxVisible)}</span>
            {:else if queue.approxInFlight > 0}
              <span class="calls" title="{queue.approxInFlight} in flight">{fmt.format(queue.approxInFlight)}</span>
            {/if}
          {/snippet}
        </RcListRow>
      </div>
    {:else}
      <p class="sec-none">No match for “{query}”</p>
    {/each}
  </div>
</div>

<style>
  .row { display: flex; align-items: center; gap: 6px; min-width: 0; }
  .row > :global(.rc-list-row) { flex: 1; min-width: 0; }
  .pick { flex-shrink: 0; width: 14px; height: 14px; accent-color: var(--accent-red); cursor: pointer; }
  .calls { font: 10.5px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); font-variant-numeric: tabular-nums; }
  .state { font-size: 10px; padding: 1px 6px; border-radius: 6px; color: var(--accent-amber); background: color-mix(in srgb, var(--accent-amber) 10%, transparent); }
  .state.failed { color: var(--accent-red); background: color-mix(in srgb, var(--accent-red) 10%, transparent); }
  .state.disrupted { color: var(--accent-red); background: color-mix(in srgb, var(--accent-red) 12%, transparent); }
</style>
