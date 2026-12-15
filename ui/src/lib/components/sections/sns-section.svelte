<script lang="ts">
  import { onMount } from "svelte";
  import { MagnifyingGlassIcon, SidebarSimpleIcon } from "phosphor-svelte";
  import ResourceSection from "./resource-section.svelte";
  import RcListRow from "#lib/components/rack/rc-list-row.svelte";
  import TopicDetail from "#lib/components/sns/topic-detail.svelte";
  import SubscriptionDetail from "#lib/components/sns/subscription-detail.svelte";
  import { matchesResourceFilter } from "#lib/filter-utils";
  import { hashParams, replaceHash } from "#lib/section-helpers";
  import { getDashboard, getDashboardFilters } from "#lib/state.svelte";
  import type { SubscriptionSummary, TopicSummary } from "#lib/types";

  let { sidebarCollapsed = false, onToggleSidebar = () => {} }: { sidebarCollapsed?: boolean; onToggleSidebar?: () => void } = $props();

  const dashboard = getDashboard(), filters = getDashboardFilters();
  const topics = $derived((dashboard.data?.topics ?? []).filter((t) => matchesResourceFilter("topic", filters.tagFilter, t.tags)));
  const topicNames = $derived(new Set(topics.map((t) => t.name)));
  const subscriptions = $derived((dashboard.data?.subscriptions ?? []).filter((s) => !filters.tagFilter.trim() || topicNames.has(s.topicName)));
  const fifoTopics = $derived(topics.filter((t) => t.fifo).length);
  const lambdaSubs = $derived(subscriptions.filter((s) => s.protocol.toLowerCase() === "lambda").length);
  const sqsSubs = $derived(subscriptions.filter((s) => s.protocol.toLowerCase() === "sqs").length);

  let scope = $state<"topics" | "subscriptions">("topics"), selectedTopicName = $state<string | null>(null), selectedSubArn = $state<string | null>(null), query = $state("");
  type SnsEntry = { kind: "topic"; id: string; topic: TopicSummary } | { kind: "sub"; id: string; sub: SubscriptionSummary };

  const items = $derived.by<SnsEntry[]>(() => {
    const q = query.trim().toLowerCase();
    return scope === "topics"
      ? (q ? topics.filter((t) => t.name.toLowerCase().includes(q)) : topics).map((topic) => ({ kind: "topic", id: topic.name, topic }))
      : (q ? subscriptions.filter((s) => `${s.topicName} ${s.protocol} ${s.endpoint}`.toLowerCase().includes(q)) : subscriptions).map((sub) => ({ kind: "sub", id: sub.subscriptionArn, sub }));
  });
  const selectedTopic = $derived(topics.find((t) => t.name === selectedTopicName) ?? topics[0] ?? null);
  const selectedSub = $derived(subscriptions.find((s) => s.subscriptionArn === selectedSubArn) ?? subscriptions[0] ?? null);
  const topicSubs = $derived(selectedTopic ? subscriptions.filter((s) => s.topicName === selectedTopic.name) : []);

  const selectTopic = (name: string) => { selectedTopicName = name; scope = "topics"; replaceHash("sns", { topic: name }); };
  const selectSub = (arn: string) => { selectedSubArn = arn; scope = "subscriptions"; replaceHash("sns", { sub: arn }); };

  onMount(() => {
    const p = hashParams(), sub = p.get("sub"), topic = p.get("topic");
    if (sub) { selectedSubArn = sub; scope = "subscriptions"; } else if (topic) { selectedTopicName = topic; scope = "topics"; }
  });
</script>

<ResourceSection title="SNS Topics" description="{topics.length} topics · {subscriptions.length} subscriptions · {fifoTopics} fifo · {lambdaSubs} lambda targets · {sqsSubs} sqs targets" chipTitle={(e) => e.kind === "topic" ? `${e.topic.name} (${e.topic.fifo ? "FIFO" : "Standard"} · ${e.topic.subscriptions} subscriptions)` : `${e.sub.endpoint} (${e.sub.protocol} · ${e.sub.topicName})`} slug="sns" {sidebarCollapsed} {onToggleSidebar} {items} totalCount={scope === "topics" ? topics.length : subscriptions.length} empty={!topics.length && !subscriptions.length} selectedId={scope === "topics" ? (selectedTopic?.name ?? null) : (selectedSub?.subscriptionArn ?? null)} getId={(e) => e.id} onSelect={(id, e) => (e.kind === "topic" ? selectTopic(id) : selectSub(id))} bind:query searchPlaceholder="Filter {scope}..." listLabel={scope === "topics" ? "Topic list" : "Subscription list"} overviewLabel="SNS overview" switcherLabel="SNS switcher" skeletonCount={6}>
  {#snippet emptyState()}<h2>No topics yet</h2><p>Create one with <code>aws sns create-topic</code> or deploy through your IaC, and it appears here.</p>{/snippet}
  {#snippet toolbarStats()}
    <span class="toolbar-stat" title="{topics.length} topics"><span class="status-dot red"></span><span>{topics.length} topics</span></span>
    <span class="toolbar-stat" title="{subscriptions.length} subscriptions"><span class="status-dot green"></span><span>{subscriptions.length} subs</span></span>
  {/snippet}
  {#snippet chip(e)}
    {#if e.kind === "topic"}<span class="chip-dot" style:background="var(--accent-red, #fb7185)"></span><span class="chip-name">{e.topic.name}</span><span class="chip-badge">{e.topic.subscriptions} sub{e.topic.subscriptions === 1 ? "" : "s"}</span>
    {:else}<span class="chip-dot" style:background="var(--accent-green, #10b981)"></span><span class="chip-name">{e.sub.endpoint}</span><span class="chip-badge">{e.sub.protocol}</span>{/if}
  {/snippet}
  {#snippet list({ onKeydown, toggleListCollapse })}
    <div class="flex gap-1 p-[3px] rounded-lg bg-[var(--bg-element)] border border-[var(--border-subtle)] mb-2" role="group" aria-label="SNS scope">
      {#each [["topics", "Topics", topics.length], ["subscriptions", "Subscriptions", subscriptions.length]] as const as [id, label, count] (id)}
        <button type="button" class="flex-1 inline-flex items-center justify-center gap-1.5 h-[26px] rounded-md text-[11.5px] font-medium cursor-pointer {scope === id ? 'bg-white dark:bg-[var(--bg-surface,#1e1e24)] text-[var(--text-primary)] shadow-xs dark:shadow-none' : 'text-[var(--text-secondary)]'}" onclick={() => (scope = id)}>{label} <span class="text-[10px] tabular-nums opacity-70">{count}</span></button>
      {/each}
    </div>
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div class="sec-list" onkeydown={onKeydown}>
      <div class="search-row">
        <label class="sec-search"><MagnifyingGlassIcon size={12} /><input placeholder="Filter {scope}" bind:value={query} aria-label="Filter {scope}" /><span class="count">{items.length}</span></label>
        <button type="button" class="collapse-list-btn" onclick={toggleListCollapse} title="Collapse {scope.slice(0, -1)} list" aria-label="Collapse {scope.slice(0, -1)} list"><SidebarSimpleIcon size={13} /></button>
      </div>
      <div class="sec-rows">
        {#each items as e (e.id)}
          {#if e.kind === "topic"}
            <RcListRow mono title={e.topic.name} sub="{e.topic.fifo ? 'FIFO' : 'Standard'} · {e.topic.subscriptions} subscription{e.topic.subscriptions === 1 ? '' : 's'}" selected={e.topic.name === selectedTopic?.name} onclick={() => selectTopic(e.topic.name)}>
              {#snippet trailing()}{#if e.topic.fifo}<span class="text-[9.5px] font-semibold px-1.5 py-px rounded bg-[var(--bg-element)] text-[var(--text-secondary)]">FIFO</span>{/if}{/snippet}
            </RcListRow>
          {:else}
            <RcListRow mono title={e.sub.endpoint} sub="{e.sub.protocol} · {e.sub.topicName}" selected={e.sub.subscriptionArn === selectedSub?.subscriptionArn} onclick={() => selectSub(e.sub.subscriptionArn)}>
              {#snippet trailing()}<span class="text-[9.5px] font-semibold px-1.5 py-px rounded bg-[var(--bg-element)] text-[var(--text-secondary)] uppercase">{e.sub.protocol}</span>{/snippet}
            </RcListRow>
          {/if}
        {:else}<p class="sec-none">No match for “{query}”</p>{/each}
      </div>
    </div>
  {/snippet}
  {#snippet detail()}
    {#if scope === "topics" && selectedTopic}{#key selectedTopic.name}<TopicDetail topic={selectedTopic} subscriptions={topicSubs} onselectsubscription={selectSub} />{/key}
    {:else if scope === "subscriptions" && selectedSub}{#key selectedSub.subscriptionArn}<SubscriptionDetail subscription={selectedSub} />{/key}
    {:else}<div class="sec-blank"><h2>Nothing selected</h2><p>Pick an entry from the list to inspect it.</p></div>{/if}
  {/snippet}
</ResourceSection>
