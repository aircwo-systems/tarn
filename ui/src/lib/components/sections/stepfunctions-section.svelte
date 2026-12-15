<script lang="ts">
  import { onMount } from "svelte";
  import ResourceSection from "./resource-section.svelte";
  import RcListRow from "#lib/components/rack/rc-list-row.svelte";
  import RcTonePill, { type Tone } from "#lib/components/rack/rc-tone-pill.svelte";
  import StateMachineDetail from "#lib/components/stepfunctions/state-machine-detail.svelte";
  import { matchesResourceType } from "#lib/filter-utils";
  import { hashParams, replaceHash } from "#lib/section-helpers";
  import { getDashboard, getDashboardFilters } from "#lib/state.svelte";

  let { sidebarCollapsed = false, onToggleSidebar = () => {} }: { sidebarCollapsed?: boolean; onToggleSidebar?: () => void } = $props();

  const dashboard = getDashboard(), filters = getDashboardFilters();
  const machines = $derived(matchesResourceType("stepfunctions", filters.tagFilter) ? (dashboard.data?.stateMachines ?? []) : []);
  const totalExecutions = $derived(machines.reduce((s, m) => s + (m.executions?.length ?? 0), 0));
  let query = $state(""), selectedArn = $state<string | null>(null);

  const visible = $derived.by(() => { const q = query.trim().toLowerCase(); return q ? machines.filter((m) => `${m.name} ${m.type} ${m.status}`.toLowerCase().includes(q)) : machines; });
  const selected = $derived(machines.find((m) => m.arn === selectedArn) ?? machines[0] ?? null);
  const statusTone = (s: string): Tone => (s === "ACTIVE" ? "green" : s === "DELETING" ? "amber" : "neutral");
  const select = (arn: string) => { selectedArn = arn; replaceHash("stepfunctions", { machine: arn }); };

  onMount(() => { const m = hashParams().get("machine"); if (m) selectedArn = m; });
</script>

<ResourceSection title="Step Functions" description="{machines.length} state machine{machines.length === 1 ? '' : 's'} · {totalExecutions} executions" chipTitle={(m) => `${m.name} (${m.type} · ${m.status})`} slug="stepfunctions" {sidebarCollapsed} {onToggleSidebar} showTagFilter={false} items={visible} totalCount={machines.length} empty={!machines.length} selectedId={selected?.arn ?? null} getId={(m) => m.arn} onSelect={(arn) => select(arn)} bind:query searchPlaceholder="Filter state machines..." listLabel="State machine list" overviewLabel="State machines overview" switcherLabel="State machine switcher" skeletonCount={6}>
  {#snippet emptyState()}<h2>No state machines yet</h2><p>Create one with the AWS CLI, SDK, or Terraform.</p>{/snippet}
  {#snippet toolbarStats()}<span class="toolbar-stat" title="{totalExecutions} executions"><span class="status-dot green"></span><span>{totalExecutions} executions</span></span>{/snippet}
  {#snippet chip(m)}
    <span class="chip-dot" style:background={m.status === "ACTIVE" ? "var(--accent-green, #10b981)" : m.status === "DELETING" ? "var(--accent-amber, #f59e0b)" : "var(--accent-blue, #3b82f6)"}></span>
    <span class="chip-name">{m.name}</span><span class="chip-badge">{m.executions?.length ?? 0} exec</span>
  {/snippet}
  {#snippet row(m, isSelected)}
    <RcListRow mono title={m.name} sub="{m.type} · {m.executions?.length ?? 0} executions" selected={isSelected} onclick={() => select(m.arn)}>
      {#snippet trailing()}<RcTonePill tone={statusTone(m.status)}>{m.status.toLowerCase()}</RcTonePill>{/snippet}
    </RcListRow>
  {/snippet}
  {#snippet detail()}{#if selected}{#key selected.arn}<StateMachineDetail machine={selected} />{/key}{/if}{/snippet}
</ResourceSection>
