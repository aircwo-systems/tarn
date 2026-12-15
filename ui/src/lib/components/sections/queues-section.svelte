<script lang="ts">
  import { onMount } from "svelte";
  import { matchesResourceFilter } from "#lib/filter-utils";
  import ResourceSection from "./resource-section.svelte";
  import QueueList from "#lib/components/queues/queue-list.svelte";
  import QueueDetail from "#lib/components/queues/queue-detail.svelte";
  import QueueDisruptor from "#lib/components/queues/queue-disruptor.svelte";
  import { fetchQueueMessages } from "#lib/api";
  import { hashParams, replaceHash } from "#lib/section-helpers";
  import { getDashboard, getDashboardFilters } from "#lib/state.svelte";
  import type { QueueMessageSummary } from "#lib/types";

  let { sidebarCollapsed = false, onToggleSidebar = () => {} }: {
    sidebarCollapsed?: boolean;
    onToggleSidebar?: () => void;
  } = $props();

  const dashboard = getDashboard();
  const filters = getDashboardFilters();
  const queues = $derived((dashboard.data?.queues ?? []).filter((q) => matchesResourceFilter("queue", filters.tagFilter, q.tags)));

  const totalVisible = $derived(queues.reduce((sum, q) => sum + q.approxVisible, 0));
  const totalInFlight = $derived(queues.reduce((sum, q) => sum + q.approxInFlight, 0));
  const totalProcessed = $derived(queues.reduce((sum, q) => sum + (q.processedCount ?? 0), 0));
  const disruptedCount = $derived(queues.filter((q) => q.disruptEnabled).length);

  let query = $state("");
  const visible = $derived.by(() => {
    const q = query.trim().toLowerCase();
    return q ? queues.filter((queue) => queue.name.toLowerCase().includes(q)) : queues;
  });

  let selectedName = $state<string | null>(null);
  const selected = $derived(queues.find((q) => q.name === selectedName) ?? queues[0] ?? null);

  let disruptTargets = $state<Set<string>>(new Set());
  const disruptQueues = $derived(queues.filter((q) => disruptTargets.has(q.name)));

  function toggleDisruptTarget(name: string) {
    const next = new Set(disruptTargets);
    next.has(name) ? next.delete(name) : next.add(name);
    disruptTargets = next;
  }

  let selectedMessages = $state<QueueMessageSummary[]>([]);
  let selectedLoading = $state(false);
  let selectedError = $state("");
  let requestToken = 0;
  let loadedFor = $state("");

  $effect(() => {
    if (selectedName && !queues.some((q) => q.name === selectedName)) {
      selectedName = null;
      selectedMessages = [];
      selectedError = "";
      loadedFor = "";
    }
    if (disruptTargets.size > 0) {
      const alive = new Set(queues.map((q) => q.name));
      const next = new Set([...disruptTargets].filter((n) => alive.has(n)));
      if (next.size !== disruptTargets.size) disruptTargets = next;
    }
  });

  $effect(() => {
    const name = selected?.name ?? "";
    if (name && name !== loadedFor) {
      loadedFor = name;
      void loadQueueMessages(name);
    }
  });

  function select(name: string) {
    selectedName = name;
    replaceHash("queues", { queue: name });
  }

  onMount(() => {
    const queue = hashParams().get("queue");
    if (queue) selectedName = queue;
  });

  async function refreshSelectedQueueMessages() {
    if (!selected) return;
    loadedFor = "";
    await loadQueueMessages(selected.name);
  }

  async function loadQueueMessages(name: string) {
    const token = ++requestToken;
    selectedLoading = true;
    selectedError = "";
    try {
      const messages = await fetchQueueMessages(name);
      if (token === requestToken) selectedMessages = messages;
    } catch (err) {
      if (token === requestToken) selectedError = err instanceof Error ? err.message : "Failed to load messages";
    } finally {
      if (token === requestToken) selectedLoading = false;
    }
  }
</script>

<ResourceSection
  class="queues-sec"
  title="SQS Queues"
  description="{queues.length} queues · {totalVisible} visible · {totalInFlight} in flight · {totalProcessed.toLocaleString('en-GB')} processed"
  chipTitle={(q) => `${q.name} (${q.fifo ? "FIFO" : "Standard"} · ${q.approxVisible} visible)`} slug="queues"
  {sidebarCollapsed}
  {onToggleSidebar}
  items={visible}
  totalCount={queues.length}
  empty={queues.length === 0}
  selectedId={selected?.name ?? null}
  getId={(q) => q.name}
  onSelect={(name) => select(name)}
  bind:query
  searchPlaceholder="Filter queues..."
  listLabel="Queue list"
  overviewLabel="Queues overview"
  switcherLabel="Queue switcher"
  skeletonCount={6}
>
  {#snippet toolbarStats()}
    <span class="toolbar-stat" title="{totalVisible} visible messages"><span class="status-dot green"></span><span>{totalVisible} visible</span></span>
    {#if totalInFlight > 0}
      <span class="toolbar-stat" title="{totalInFlight} in flight"><span class="status-dot amber"></span><span>{totalInFlight} in flight</span></span>
    {/if}
    {#if disruptedCount > 0}
      <span class="toolbar-stat" title="{disruptedCount} queues disrupted"><span class="status-dot red"></span><span>{disruptedCount} disrupted</span></span>
    {/if}
  {/snippet}

  {#snippet chip(q)}
    <span class="chip-dot" style:background={q.disruptEnabled ? "var(--accent-red, #fb7185)" : (q.approxStale ?? 0) > 0 ? "var(--accent-amber, #f59e0b)" : q.approxVisible > 0 ? "var(--accent-green, #10b981)" : "var(--text-tertiary)"}></span>
    <span class="chip-name">{q.name}</span>
    {#if q.approxVisible > 0}<span class="chip-badge">{q.approxVisible}</span>{:else if q.fifo}<span class="chip-badge">FIFO</span>{/if}
  {/snippet}

  {#snippet list({ toggleListCollapse })}
    <QueueList {queues} selectedName={selected?.name ?? null} onselect={select} selection={disruptTargets} ontoggleselect={toggleDisruptTarget} bind:query onToggleCollapse={toggleListCollapse} />
    {#if disruptTargets.size === 0}
      <p class="bulk-hint">Tick queues to target several at once with the disruptor.</p>
    {/if}
  {/snippet}

  {#snippet emptyState()}
    <h2>No queues yet</h2>
    <p>Create one with <code>aws sqs create-queue</code> or deploy through your IaC, and it appears here.</p>
  {/snippet}

  {#snippet detail()}
    {#if selected}
      {#key selected.name}
        <QueueDetail queue={selected} messages={selectedMessages} loading={selectedLoading} error={selectedError} allQueues={queues} functions={dashboard.data?.functions ?? []} onrefresh={() => void refreshSelectedQueueMessages()} />
      {/key}
    {/if}
  {/snippet}

  {#snippet extra()}
    {#if disruptQueues.length > 0}
      <div class="bulk">
        <QueueDisruptor targets={disruptQueues} />
        <button type="button" class="clear-targets" onclick={() => (disruptTargets = new Set())}>Clear selection ({disruptQueues.length})</button>
      </div>
    {/if}
  {/snippet}
</ResourceSection>

<style>
  :global(.queues-sec > .layout) { order: 2; }
  .bulk { order: 1; display: flex; align-items: center; justify-content: space-between; gap: 12px; padding: 10px 14px; margin-bottom: 8px; border-radius: 8px; background: color-mix(in srgb, var(--accent-red) 6%, var(--bg-element)); border: 1px solid color-mix(in srgb, var(--accent-red) 22%, transparent); animation: tarnFadeUp 180ms var(--ease-snappy) both; }
  .clear-targets { font-size: 11px; color: var(--text-tertiary); background: transparent; border: 0; cursor: pointer; padding: 2px 6px; border-radius: 4px; transition: color 100ms ease, background 100ms ease; }
  .clear-targets:hover { color: var(--text-primary); background: var(--bg-element); }
  .bulk-hint { margin: 8px 4px 0; font-size: 11px; color: var(--text-tertiary); line-height: 1.4; }
  @media (prefers-reduced-motion: reduce) { .bulk { animation: none; } }
</style>
