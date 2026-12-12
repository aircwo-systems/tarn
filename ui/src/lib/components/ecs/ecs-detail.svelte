<script lang="ts">
  import { CheckIcon, CopyIcon, ListBulletsIcon, StopIcon } from "phosphor-svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcStat from "#lib/components/rack/rc-stat.svelte";
  import RcKv, { type KvItem } from "#lib/components/rack/rc-kv.svelte";
  import RcListRow from "#lib/components/rack/rc-list-row.svelte";
  import RcTonePill, { type Tone } from "#lib/components/rack/rc-tone-pill.svelte";
  import FunctionLogs from "#lib/components/functions/function-logs.svelte";
  import EcsEnvironment from "#lib/components/ecs/ecs-environment.svelte";
  import { createCopier } from "#lib/clipboard.svelte";
  import { stopECSTask } from "#lib/api";
  import { clusterLabel, findTaskDefinition, isServiceTask, logGroupFor, serviceLabel, statusTone, tail, taskDefinitionLabel, taskLabel, tasksForService, type EcsSelection } from "#lib/ecs";
  import { formatDate, timeAgo } from "#lib/utils";
  import type { ECSOverview, ECSTaskSummary } from "#lib/types";

  let { sel, ecs, onselect, onstopped }: {
    sel: EcsSelection; ecs: ECSOverview; onselect: (sel: EcsSelection) => void; onstopped?: () => void | Promise<void>;
  } = $props();

  let confirmStop = $state(false), stopReason = $state(""), stopping = $state(false), stopError = $state("");
  const canStop = $derived(sel.kind === "task" && sel.resource.lastStatus?.toUpperCase() !== "STOPPED" && sel.resource.desiredStatus?.toUpperCase() !== "STOPPED");
  const allTasks = $derived(ecs.tasks ?? []);
  const title = $derived(sel.kind === "cluster" ? clusterLabel(sel.resource) : sel.kind === "service" ? serviceLabel(sel.resource) : tail(sel.resource.arn));
  const status = $derived(sel.kind === "task" ? sel.resource.lastStatus : sel.resource.status);
  const clusterName = $derived(sel.kind === "cluster" ? null : tail(sel.resource.clusterArn));
  const defArn = $derived(sel.kind === "cluster" ? undefined : sel.resource.taskDefinitionArn);
  const taskDef = $derived(findTaskDefinition(ecs, defArn));
  const logGroup = $derived(logGroupFor(ecs, defArn));
  const logsHref = $derived(logGroup ? `#logs?groups=${encodeURIComponent(logGroup)}` : null);
  const childTasks = $derived<ECSTaskSummary[]>(sel.kind === "cluster" ? allTasks.filter((t) => t.clusterArn === sel.resource.arn) : sel.kind === "service" ? tasksForService(allTasks, sel.resource) : []);
  const clusterServices = $derived(sel.kind === "cluster" ? (ecs.services ?? []).filter((s) => s.clusterArn === sel.resource.arn) : []);
  const parentService = $derived.by(() => {
    if (sel.kind !== "task" || !isServiceTask(sel.resource)) return null;
    const name = sel.resource.group!.slice(8);
    return (ecs.services ?? []).find((s) => s.name === name && s.clusterArn === sel.resource.clusterArn) ?? null;
  });

  const config = $derived.by<KvItem[]>(() => {
    const items: KvItem[] = [];
    if (sel.kind === "service") items.push({ label: "Launch type", value: sel.resource.launchType || "--", mono: true, dim: !sel.resource.launchType });
    if (sel.kind === "task") {
      const t = sel.resource;
      items.push(
        { label: "Desired status", value: t.desiredStatus || "--", mono: true }, { label: "Launch type", value: t.launchType || "--", mono: true, dim: !t.launchType },
        { label: "Group", value: t.group || "--", mono: true, dim: !t.group }, { label: "Started", value: t.startedAt ? formatDate(t.startedAt) : "--" },
        { label: "Stopped", value: t.stoppedAt ? formatDate(t.stoppedAt) : "--", dim: !t.stoppedAt },
      );
    }
    if (sel.kind !== "cluster") items.push({ label: "Cluster ARN", value: sel.resource.clusterArn || "--", mono: true, dim: true });
    items.push({ label: "ARN", value: sel.resource.arn || "--", mono: true, dim: true });
    return items;
  });

  const copier = createCopier();
  const healthTone = (h: string): Tone => (h.toUpperCase() === "HEALTHY" ? "green" : h.toUpperCase() === "UNHEALTHY" ? "red" : "neutral");
  const taskSub = (t: ECSTaskSummary) => `${taskDefinitionLabel(ecs, t.taskDefinitionArn)} · ${t.stoppedAt ? `stopped ${timeAgo(t.stoppedAt)}` : t.startedAt ? `started ${timeAgo(t.startedAt)}` : "not started"}`;

  async function stopTask() {
    if (sel.kind !== "task" || stopping) return;
    stopping = true; stopError = "";
    try { await stopECSTask({ cluster: sel.resource.clusterArn, task: sel.resource.arn, reason: stopReason.trim() || undefined }); confirmStop = false; stopReason = ""; await onstopped?.(); }
    catch (e) { stopError = e instanceof Error ? e.message : String(e); }
    finally { stopping = false; }
  }
</script>

<div class="detail rc-detail">
  <header class="rc-hero">
    <div class="identity">
      <div class="title-row"><h1 title={sel.resource.arn}>{title}</h1><RcTonePill tone={statusTone(status)}>{(status || "unknown").toLowerCase()}</RcTonePill></div>
      <p class="subline">
        <span>ECS {sel.kind}</span>{#if clusterName}<i></i><span>{clusterName}</span>{/if}
        {#if defArn}<i></i><span class="font-mono">{taskDefinitionLabel(ecs, defArn)}</span>{/if}
        {#if sel.kind === "task" && sel.resource.startedAt}<i></i><span>started {timeAgo(sel.resource.startedAt)}</span>{/if}
      </p>
    </div>
    <div class="hero-actions">
      {#if canStop && !confirmStop}<RcButton variant="danger" onclick={() => (confirmStop = true)}><StopIcon size={12} weight="fill" />Stop</RcButton>{/if}
      {#if logsHref}<RcButton href={logsHref}><ListBulletsIcon size={12} />Logs</RcButton>{/if}
      <RcButton onclick={() => copier.copy(sel.resource.arn, "arn")}>{#if copier.copied === "arn"}<CheckIcon size={12} class="rc-ok" />Copied{:else}<CopyIcon size={12} />ARN{/if}</RcButton>
    </div>
  </header>

  {#if sel.kind === "task" && canStop && confirmStop}
    <div class="stop-confirm">
      <div class="flex flex-col gap-0.5 min-w-0">
        <span class="text-[12.5px] font-semibold text-[var(--text-primary)]">Stop this task?</span>
        <span class="text-[11.5px] text-[var(--text-secondary)]">Its containers get SIGTERM, then SIGKILL after their stop timeout.{#if parentService} Service <code class="font-mono text-[11px]">{serviceLabel(parentService)}</code> will launch a replacement.{/if}</span>
      </div>
      <div class="flex items-center gap-1.5">
        <input class="w-56 h-6 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-app)] text-[var(--text-primary)] text-[11.5px] px-2 outline-none" type="text" placeholder="Reason (optional)" aria-label="Stop reason" bind:value={stopReason} disabled={stopping} onkeydown={(e) => { if (e.key === "Enter") void stopTask(); if (e.key === "Escape") confirmStop = false; }} />
        <RcButton variant="ghost" small disabled={stopping} onclick={() => { confirmStop = false; stopError = ""; }}>Keep</RcButton>
        <RcButton variant="danger" small disabled={stopping} onclick={stopTask}><StopIcon size={11} weight="fill" />{stopping ? "Stopping…" : "Stop task"}</RcButton>
      </div>
      {#if stopError}<p class="basis-full text-[11.5px] text-[var(--accent-red)]">{stopError}</p>{/if}
    </div>
  {/if}

  <div class="rc-stats">
    {#if sel.kind === "cluster"}
      <RcStat label="Running" value={sel.resource.runningTasks} sub="tasks" tone={sel.resource.runningTasks ? "green" : undefined} />
      <RcStat label="Pending" value={sel.resource.pendingTasks} sub="tasks" tone={sel.resource.pendingTasks ? "amber" : undefined} />
      <RcStat label="Services" value={sel.resource.activeServices} sub="active" />
      <RcStat label="Tasks" value={childTasks.length} sub="reported" />
    {:else if sel.kind === "service"}
      {@const s = sel.resource}
      <RcStat label="Desired" value={s.desiredCount} sub="replicas" />
      <RcStat label="Running" value={s.runningCount} sub="of {s.desiredCount}" tone={s.runningCount < s.desiredCount ? "amber" : s.runningCount ? "green" : undefined} />
      <RcStat label="Pending" value={s.pendingCount} sub="replicas" tone={s.pendingCount ? "amber" : undefined} />
      <RcStat label="Launch" value={s.launchType || "--"} sub="type" />
    {:else}
      {@const t = sel.resource}
      <RcStat label="Last status" value={t.lastStatus || "--"} tone={statusTone(t.lastStatus)} />
      <RcStat label="Desired" value={t.desiredStatus || "--"} />
      <RcStat label="Started" value={t.startedAt ? timeAgo(t.startedAt) : "--"} sub={t.startedAt ? formatDate(t.startedAt) : ""} />
      <RcStat label="Launch" value={t.launchType || "--"} sub="type" />
    {/if}
  </div>

  {#if sel.kind === "task" && sel.resource.stoppedReason}
    <div class="reason"><span class="text-[10.5px] tracking-wider uppercase text-[var(--accent-amber)]">Stopped reason</span><p class="mt-0.5 text-[12px] text-[var(--text-secondary)]">{sel.resource.stoppedReason}</p></div>
  {/if}

  {#if sel.kind === "task"}
    {@const containers = sel.resource.containers ?? []}
    <RcPanel title="Containers" description="Each container in this task, with its exit code and published ports." index={0}>
      {#if !containers.length}<p class="rc-empty">No containers reported.</p>
      {:else}
        <div class="rc-rows">
          {#each containers as c (c.name)}
            <div class="flex items-start justify-between gap-3 px-2.5 py-2 rounded-lg hover:bg-[var(--bg-element-hover)]">
              <div class="flex flex-col gap-0.5 min-w-0">
                <span class="font-mono text-[12px] text-[var(--text-primary)] truncate" title={c.name}>{c.name}</span>
                <span class="flex items-center flex-wrap gap-x-2.5 gap-y-1 text-[10.5px] text-[var(--text-tertiary)]">
                  {#if c.exitCode != null}<span class="font-mono" class:text-[var(--accent-red)]={c.exitCode !== 0}>exit {c.exitCode}</span>{:else if c.lastStatus?.toUpperCase() === "STOPPED"}<span>no exit code</span>{/if}
                  {#each c.networkBindings ?? [] as nb (`${nb.hostPort}/${nb.protocol ?? "tcp"}`)}
                    <a class="font-mono text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:underline" href="http://127.0.0.1:{nb.hostPort}" target="_blank" rel="noreferrer" title="Container port {nb.containerPort} published on 127.0.0.1:{nb.hostPort}">{nb.containerPort} → 127.0.0.1:{nb.hostPort}</a>
                  {/each}
                </span>
                {#if c.reason && c.reason !== sel.resource.stoppedReason}<p class="mt-0.5 text-[11.5px] text-[var(--text-secondary)] break-words">{c.reason}</p>{/if}
              </div>
              <div class="flex items-center gap-1.5 shrink-0">
                {#if c.healthStatus}<RcTonePill tone={healthTone(c.healthStatus)}>{c.healthStatus.toLowerCase()}</RcTonePill>{/if}
                <RcTonePill tone={statusTone(c.lastStatus)}>{(c.lastStatus || "unknown").toLowerCase()}</RcTonePill>
              </div>
            </div>
          {/each}
        </div>
      {/if}
    </RcPanel>
  {/if}

  {#if sel.kind === "task" && parentService}
    {@const svc = parentService}
    <RcPanel title="Service" description="This task is managed by a service." index={1}>
      <RcListRow mono title={serviceLabel(svc)} sub="{svc.runningCount}/{svc.desiredCount} running · {taskDefinitionLabel(ecs, svc.taskDefinitionArn)}" onclick={() => onselect({ kind: "service", resource: svc })} />
    </RcPanel>
  {/if}

  {#if sel.kind === "cluster"}
    <RcPanel title="Services" description="Services scheduled on this cluster." index={0}>
      {#if !clusterServices.length}<p class="rc-empty">No services on this cluster.</p>
      {:else}
        <div class="rc-rows max-h-[360px] overflow-y-auto">
          {#each clusterServices as s (s.arn)}
            <RcListRow mono title={serviceLabel(s)} sub={taskDefinitionLabel(ecs, s.taskDefinitionArn)} onclick={() => onselect({ kind: "service", resource: s })}>
              {#snippet trailing()}<span class="font-mono text-[10.5px] tabular-nums" class:text-[var(--accent-amber)]={s.runningCount < s.desiredCount} class:text-[var(--text-tertiary)]={s.runningCount >= s.desiredCount}>{s.runningCount}/{s.desiredCount}</span>{/snippet}
            </RcListRow>
          {/each}
        </div>
      {/if}
    </RcPanel>
  {/if}

  {#if sel.kind !== "task"}
    <RcPanel title="Tasks" description={sel.kind === "service" ? "Tasks launched by this service." : "Every task on this cluster."} index={1}>
      {#if !childTasks.length}<p class="rc-empty">No tasks reported.</p>
      {:else}
        <div class="rc-rows max-h-[360px] overflow-y-auto">
          {#each childTasks as t (t.arn)}
            <RcListRow mono title={taskLabel(t)} sub={taskSub(t)} onclick={() => onselect({ kind: "task", resource: t })}>
              {#snippet trailing()}<RcTonePill tone={statusTone(t.lastStatus)}>{t.lastStatus.toLowerCase()}</RcTonePill>{/snippet}
            </RcListRow>
          {/each}
        </div>
      {/if}
    </RcPanel>
  {/if}

  {#if sel.kind === "task"}<EcsEnvironment kind="task" target={{ task: sel.resource.arn }} index={2} />
  {:else if sel.kind === "service" && defArn}<EcsEnvironment kind="service" target={{ taskDefinition: defArn }} index={2} />{/if}

  {#if logGroup}
    <RcPanel title="Latest logs" index={3}>
      {#snippet actions()}<RcButton small variant="ghost" href={logsHref ?? undefined}>Open in Logs</RcButton>{/snippet}
      <FunctionLogs {logGroup} revision={allTasks.length} />
    </RcPanel>
  {/if}

  <div class="rc-split" class:single={!defArn}>
    {#if defArn}<RcPanel title="Task definition" index={3}><RcKv items={[{ label: "Revision", value: taskDefinitionLabel(ecs, defArn), mono: true }, { label: "Status", value: taskDef?.status || "--", mono: true, dim: !taskDef }, { label: "Log group", value: logGroup ?? "--", mono: true }, { label: "ARN", value: defArn || "--", mono: true, dim: true }]} /></RcPanel>{/if}
    <RcPanel title="Configuration" index={4}><RcKv items={config} /></RcPanel>
  </div>
</div>

<style>
  .stop-confirm { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 10px 16px; padding: 10px 12px 10px 18px; position: relative; border-radius: 12px; border: 1px solid color-mix(in srgb, var(--accent-red) 35%, transparent); background: color-mix(in srgb, var(--accent-red) 6%, transparent); }
  .stop-confirm::before { content: ""; position: absolute; left: 6px; top: 10px; bottom: 10px; width: 2.5px; border-radius: 2px; background: var(--accent-red); }
  .reason { position: relative; padding: 10px 14px 10px 18px; border-radius: 8px; background: color-mix(in srgb, var(--accent-amber) 6%, transparent); }
  .reason::before { content: ""; position: absolute; left: 6px; top: 9px; bottom: 9px; width: 2.5px; border-radius: 2px; background: var(--accent-amber); }
</style>
