<script lang="ts">
  import { onMount } from "svelte";
  import { PlayIcon } from "phosphor-svelte";
  import ResourceSection from "./resource-section.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import EcsList from "#lib/components/ecs/ecs-list.svelte";
  import EcsDetail from "#lib/components/ecs/ecs-detail.svelte";
  import EcsRunTaskDialog from "#lib/components/ecs/ecs-run-task-dialog.svelte";
  import { matchesResourceType } from "#lib/filter-utils";
  import { hashParams, replaceHash } from "#lib/section-helpers";
  import { getDashboard, getDashboardFilters, refresh } from "#lib/state.svelte";
  import { countRunningECSTasks, ecsKey, type EcsSelection } from "#lib/ecs";

  let { sidebarCollapsed = false, onToggleSidebar = () => {} }: { sidebarCollapsed?: boolean; onToggleSidebar?: () => void } = $props();

  const dashboard = getDashboard(), filters = getDashboardFilters();
  const ecs = $derived(matchesResourceType("ecs", filters.tagFilter) ? dashboard.data?.ecs : undefined);
  const clusters = $derived(ecs?.clusters ?? []), services = $derived(ecs?.services ?? []), tasks = $derived(ecs?.tasks ?? []), taskDefinitions = $derived(ecs?.taskDefinitions ?? []);
  let selectedKey = $state<string | null>(null), runOpen = $state(false);

  const selected = $derived.by<EcsSelection | null>(() => {
    const match = (k: EcsSelection["kind"], arn: string) => ecsKey(k, arn) === selectedKey;
    const c = clusters.find((x) => match("cluster", x.arn)); if (c) return { kind: "cluster", resource: c };
    const s = services.find((x) => match("service", x.arn)); if (s) return { kind: "service", resource: s };
    const t = tasks.find((x) => match("task", x.arn)); if (t) return { kind: "task", resource: t };
    return clusters[0] ? { kind: "cluster", resource: clusters[0] } : null;
  });

  const runningTasks = $derived(countRunningECSTasks(ecs));
  const runClusterArn = $derived(!selected ? null : selected.kind === "cluster" ? selected.resource.arn : (selected.resource.clusterArn ?? null));
  const runTaskDefArn = $derived(!selected || selected.kind === "cluster" ? null : (selected.resource.taskDefinitionArn ?? null));

  const select = (sel: EcsSelection) => { selectedKey = ecsKey(sel.kind, sel.resource.arn); replaceHash("ecs", { sel: selectedKey }); };
  async function handleLaunched(taskArns: string[]) {
    runOpen = false;
    await refresh();
    const launched = (dashboard.data?.ecs?.tasks ?? []).find((t) => taskArns.includes(t.arn));
    if (launched) select({ kind: "task", resource: launched });
  }
  onMount(() => { const sel = hashParams().get("sel"); if (sel) selectedKey = sel; });
</script>

<ResourceSection title="ECS" description="{clusters.length} clusters · {services.length} services · {runningTasks} running tasks" slug="ecs" {sidebarCollapsed} {onToggleSidebar} showHeaderFilter={false} showTagFilter={false} collapsible={false} items={clusters} empty={!ecs || !clusters.length} selectedId={selected ? ecsKey(selected.kind, selected.resource.arn) : null} getId={(c) => ecsKey("cluster", c.arn)} onSelect={(_id, c) => select({ kind: "cluster", resource: c })} skeletonCount={6}>
  {#snippet headerActions()}{#if clusters.length && taskDefinitions.length}<RcButton variant="primary" onclick={() => (runOpen = true)}><PlayIcon size={12} weight="fill" />Run task</RcButton>{/if}{/snippet}
  {#snippet emptyState()}<h2>No ECS clusters yet</h2><p>Create one with <code>aws ecs create-cluster</code> or deploy through your IaC, and it appears here.</p>{/snippet}
  {#snippet list()}{#if ecs}<EcsList {ecs} selectedKey={selected ? ecsKey(selected.kind, selected.resource.arn) : null} onselect={select} />{/if}{/snippet}
  {#snippet detail()}{#if selected && ecs}{#key ecsKey(selected.kind, selected.resource.arn)}<EcsDetail sel={selected} {ecs} onselect={select} onstopped={refresh} />{/key}{/if}{/snippet}
  {#snippet extra()}{#if runOpen}<EcsRunTaskDialog {clusters} {taskDefinitions} initialClusterArn={runClusterArn} initialTaskDefinitionArn={runTaskDefArn} onclose={() => (runOpen = false)} onlaunched={(arns) => void handleLaunched(arns)} />{/if}{/snippet}
</ResourceSection>
