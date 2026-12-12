<script lang="ts">
  import { onMount } from "svelte";
  import { PlayIcon, XIcon } from "phosphor-svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import { describeECSTaskDefinition, runECSTask } from "#lib/api";
  import { parseCommandOverride } from "#lib/ecs-command";
  import type { ECSClusterSummary, ECSRunTaskResult, ECSTaskDefinitionDetail, ECSTaskDefinitionSummary } from "#lib/types";

  let { clusters, taskDefinitions, initialClusterArn = null, initialTaskDefinitionArn = null, onclose, onlaunched }: {
    clusters: ECSClusterSummary[]; taskDefinitions: ECSTaskDefinitionSummary[];
    initialClusterArn?: string | null; initialTaskDefinitionArn?: string | null;
    onclose: () => void; onlaunched: (taskArns: string[]) => void;
  } = $props();

  let clusterArn = $state(""), taskDefArn = $state(""), count = $state(1), launchType = $state("FARGATE"), containerName = $state(""), envText = $state(""), commandText = $state("");
  let detail = $state<ECSTaskDefinitionDetail | null>(null), detailLoading = $state(false), detailError = $state(""), detailToken = 0;
  let busy = $state(false), status = $state(""), statusTone = $state<"ok" | "err">("ok"), result = $state<ECSRunTaskResult | null>(null);

  onMount(() => {
    clusterArn = initialClusterArn ?? clusters[0]?.arn ?? "";
    taskDefArn = initialTaskDefinitionArn ?? taskDefinitions.at(-1)?.taskDefinitionArn ?? "";
  });

  const failedToStart = (r: ECSRunTaskResult) => r.tasks.filter((t) => t.stopCode === "TaskFailedToStart");
  const startedTasks = (r: ECSRunTaskResult) => r.tasks.filter((t) => t.stopCode !== "TaskFailedToStart");
  const selectedDef = $derived(taskDefinitions.find((d) => d.taskDefinitionArn === taskDefArn) ?? null);
  const definitionRef = $derived(selectedDef ? `${selectedDef.family}:${selectedDef.revision}` : "");
  const overrideReady = $derived(!detailLoading && detail?.taskDefinitionArn === taskDefArn && detail?.containers.some((c) => c.name === containerName));
  const canRun = $derived(!busy && !!clusterArn && !!taskDefArn && ((!envText.trim() && !commandText.trim()) || overrideReady));

  $effect(() => {
    const ref = definitionRef, token = ++detailToken;
    detail = null; containerName = ""; detailError = ""; detailLoading = false;
    if (!ref) return;
    const ctrl = new AbortController();
    detailLoading = true;
    describeECSTaskDefinition(ref, ctrl.signal)
      .then((d) => { if (token !== detailToken) return; detail = d; containerName = (d.containers.find((c) => c.essential) ?? d.containers[0])?.name ?? ""; })
      .catch((err) => { if (token !== detailToken) return; detail = null; containerName = ""; detailError = err instanceof Error ? err.message : "Could not load task definition containers"; })
      .finally(() => { if (token === detailToken) detailLoading = false; });
    return () => { if (token === detailToken) detailToken++; ctrl.abort(); };
  });

  function parseEnv(text: string): { name: string; value: string }[] {
    const out: { name: string; value: string }[] = [];
    for (const raw of text.split("\n")) {
      const line = raw.trim();
      if (!line || line.startsWith("#")) continue;
      const idx = line.indexOf("="), name = idx > 0 ? line.slice(0, idx).trim() : "";
      if (!name) throw new Error(`Bad environment line (want KEY=value): ${line}`);
      out.push({ name, value: line.slice(idx + 1) });
    }
    return out;
  }

  async function run() {
    if (busy || !taskDefArn || !clusterArn) return;
    busy = true; status = ""; result = null;
    try {
      const environment = parseEnv(envText), command = parseCommandOverride(commandText), hasOverrides = environment.length > 0 || !!command;
      if (hasOverrides && !overrideReady) throw new Error("Container overrides require loaded details for the selected task definition");
      const payload = await runECSTask({ cluster: clusterArn, taskDefinition: taskDefArn, count, launchType, overrides: hasOverrides ? { containerOverrides: [{ name: containerName, command, environment }] } : undefined });
      result = payload;
      const arns = startedTasks(payload).map((t) => t.taskArn), failures = failedToStart(payload).length + (payload.failures?.length ?? 0);
      if (arns.length) { statusTone = "ok"; status = `Launched ${arns.length} task${arns.length === 1 ? "" : "s"}${failures ? ` with ${failures} failure${failures === 1 ? "" : "s"}` : ""}.`; onlaunched(arns); }
      else { statusTone = "err"; status = "No tasks launched — see failures below."; }
    } catch (err) { statusTone = "err"; status = err instanceof Error ? err.message : "Failed to run task"; }
    finally { busy = false; }
  }
  const inputCls = "w-full rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-app)] text-[var(--text-primary)] text-[12px] px-2.5 py-1.5 outline-none focus-visible:outline focus-visible:outline-[var(--border-focus)]";
</script>

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div class="fixed inset-0 z-[70] bg-black/45" onclick={onclose} aria-hidden="true"></div>
<div role="dialog" aria-modal="true" aria-label="Run ECS task" class="fixed z-[75] left-1/2 top-1/2 -translate-x-1/2 -translate-y-1/2 w-[min(34rem,92vw)] max-h-[86vh] flex flex-col rounded-xl border border-[var(--border-default)] bg-[var(--bg-app)] shadow-2xl" tabindex="-1" onkeydown={(e) => { if (e.key === "Escape") onclose(); }}>
  <div class="flex items-center justify-between px-4 py-3 border-b border-[var(--border-subtle)]">
    <h2 class="text-[14px] font-semibold text-[var(--text-primary)]">Run ECS task</h2>
    <button type="button" onclick={onclose} class="inline-flex items-center justify-center h-7 w-7 rounded-lg text-[var(--text-tertiary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-element-hover)]" aria-label="Close run task dialog"><XIcon size={14} /></button>
  </div>

  <div class="flex flex-col gap-3 p-4 overflow-y-auto">
    {#if !clusters.length || !taskDefinitions.length}
      <p class="text-[12px] text-[var(--text-tertiary)]">Need at least one cluster and one active task definition to launch a task.</p>
    {:else}
      <label class="flex flex-col gap-1.5 min-w-0">
        <span class="text-[11.5px] text-[var(--text-secondary)]">Cluster</span>
        <select class={inputCls} bind:value={clusterArn} disabled={busy}>{#each clusters as c (c.arn)}<option value={c.arn}>{c.name}</option>{/each}</select>
      </label>
      <label class="flex flex-col gap-1.5 min-w-0">
        <span class="text-[11.5px] text-[var(--text-secondary)]">Task definition</span>
        <select class={inputCls} bind:value={taskDefArn} disabled={busy}>{#each taskDefinitions as d (d.taskDefinitionArn)}<option value={d.taskDefinitionArn}>{d.family}:{d.revision}{d.status !== "ACTIVE" ? ` (${d.status})` : ""}</option>{/each}</select>
      </label>
      <div class="flex gap-3">
        <label class="flex-1 flex flex-col gap-1.5 min-w-0"><span class="text-[11.5px] text-[var(--text-secondary)]">Count</span><input class={inputCls} type="number" min="1" max="10" step="1" bind:value={count} disabled={busy} /></label>
        <label class="flex-1 flex flex-col gap-1.5 min-w-0"><span class="text-[11.5px] text-[var(--text-secondary)]">Launch type</span><select class={inputCls} bind:value={launchType} disabled={busy}><option value="FARGATE">FARGATE</option><option value="EC2">EC2</option></select></label>
      </div>
      <label class="flex flex-col gap-1.5 min-w-0">
        <span class="text-[11.5px] text-[var(--text-secondary)]">Container for overrides{detailLoading ? " (loading…)" : ""}</span>
        <select class={inputCls} bind:value={containerName} disabled={busy || detailLoading || !detail}>
          {#if detail}{#each detail.containers as c (c.name)}<option value={c.name}>{c.name} — {c.image}</option>{/each}{:else}<option value="">Select a task definition first</option>{/if}
        </select>
      </label>
      {#if detailError}<p class="text-[11.5px] text-[var(--accent-red)]" role="alert">Could not load containers: {detailError}. Select another task definition and try again.</p>{/if}
      <label class="flex flex-col gap-1.5 min-w-0">
        <span class="text-[11.5px] text-[var(--text-secondary)]">Environment overrides <span class="text-[var(--text-tertiary)]">one KEY=value per line, optional</span></span>
        <textarea class="{inputCls} font-mono text-[11.5px] resize-y" rows="3" spellcheck={false} placeholder={"RUN_TAG=demo\nLOG_LEVEL=debug"} bind:value={envText} disabled={busy}></textarea>
      </label>
      <label class="flex flex-col gap-1.5 min-w-0">
        <span class="text-[11.5px] text-[var(--text-secondary)]">Command override <span class="text-[var(--text-tertiary)]">optional, quotes group arguments</span></span>
        <input class={inputCls} type="text" spellcheck={false} placeholder="sh -c 'echo hello'" bind:value={commandText} disabled={busy} />
      </label>
    {/if}

    {#if status}<p class="text-[11.5px]" class:text-[var(--accent-red)]={statusTone === "err"} class:text-[var(--text-secondary)]={statusTone !== "err"} role={statusTone === "err" ? "alert" : "status"}>{status}</p>{/if}
    {#if result && (failedToStart(result).length || (result.failures?.length ?? 0))}
      <div class="flex flex-col gap-1.5">
        {#each failedToStart(result) as t (t.taskArn)}<p class="flex flex-col gap-0.5 text-[11.5px] text-[var(--accent-red)] border border-[color-mix(in_srgb,var(--accent-red)_35%,transparent)] rounded-lg px-2.5 py-2 break-words" title={t.taskArn}><span class="font-semibold">Task failed to start</span>{t.stoppedReason || t.taskArn}</p>{/each}
        {#each result.failures ?? [] as f (f.arn ?? f.reason)}<p class="flex flex-col gap-0.5 text-[11.5px] text-[var(--accent-red)] border border-[color-mix(in_srgb,var(--accent-red)_35%,transparent)] rounded-lg px-2.5 py-2 break-words"><span class="font-semibold">{f.reason ?? "Failed"}</span>{f.detail ?? f.arn ?? ""}</p>{/each}
      </div>
    {/if}
    {#if result && startedTasks(result).length}
      <div class="flex flex-col gap-1">{#each startedTasks(result) as t (t.taskArn)}<p class="font-mono text-[11px] text-[var(--text-secondary)] truncate" title={t.taskArn}>{t.taskArn} · {t.lastStatus.toLowerCase()}</p>{/each}</div>
    {/if}
  </div>

  <div class="flex items-center justify-end gap-2 px-4 py-3 border-t border-[var(--border-subtle)]">
    <RcButton variant="ghost" onclick={onclose}>Close</RcButton>
    <RcButton variant="primary" onclick={run} disabled={!canRun}><PlayIcon size={12} weight="fill" />{busy ? "Launching…" : "Run task"}</RcButton>
  </div>
</div>
