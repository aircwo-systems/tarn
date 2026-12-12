<script lang="ts">
  import { onDestroy, untrack } from "svelte";
  import { CheckIcon, CopyIcon, EyeIcon, EyeSlashIcon, LockSimpleIcon, MagnifyingGlassIcon, WarningIcon } from "phosphor-svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import { createCopier } from "#lib/clipboard.svelte";
  import { fetchECSEnvironment, revealECSSecrets, type ECSEnvTarget } from "#lib/api";
  import { envCounts, envToDotenv, filterEnvEntries, secretLinkName, secretRefLabel } from "#lib/ecs";
  import { getDashboard } from "#lib/state.svelte";
  import type { ECSEnvironmentView } from "#lib/types";

  let { target, kind, index = 0 }: { target: ECSEnvTarget; kind: "task" | "service"; index?: number } = $props();

  const dashboard = getDashboard(), copier = createCopier();
  const targetKey = $derived("task" in target ? `task:${target.task}` : `def:${target.taskDefinition}`);
  type SecretResult = { value: string } | { error: string };
  let view = $state<ECSEnvironmentView | null>(null), loading = $state(false), error = $state(""), containerName = $state(""), query = $state(""), exportError = $state("");
  let reveals = $state.raw(new Map<string, SecretResult>()), revealAll = $state(false), revealRequest = $state.raw<AbortController | null>(null), revealError = $state("");
  onDestroy(() => revealRequest?.abort());

  let lastKey = "";
  $effect(() => {
    const key = targetKey;
    void dashboard.data?.ecs;
    const t = untrack(() => target);
    if (key !== lastKey) { lastKey = key; view = null; error = ""; untrack(resetReveal); query = ""; }
    const ctrl = new AbortController();
    loading = untrack(() => view === null);
    fetchECSEnvironment(t, ctrl.signal)
      .then((v) => { if (ctrl.signal.aborted) return; if (!v.containers.some((c) => c.name === containerName)) selectContainer(v.containers[0]?.name ?? ""); view = v; error = ""; })
      .catch((err) => { if (!ctrl.signal.aborted) error = err instanceof Error ? err.message : String(err); })
      .finally(() => { if (!ctrl.signal.aborted) loading = false; });
    return () => ctrl.abort();
  });

  const containers = $derived(view?.containers ?? []);
  const container = $derived(containers.find((c) => c.name === containerName) ?? containers[0] ?? null);
  const entries = $derived(container?.entries ?? []);
  const shown = $derived(filterEnvEntries(entries, query));
  const counts = $derived(envCounts(entries));
  const allCounts = $derived(envCounts(containers.flatMap((c) => c.entries)));
  const revealedValues = $derived(new Map([...reveals].flatMap(([k, r]) => ("value" in r ? [[k, r.value] as const] : []))));
  const envFiles = $derived(container?.environmentFiles ?? []);
  const description = $derived(!view ? (kind === "task" ? "What this task's containers were launched with." : "What this service's tasks launch with.") : kind === "task" ? `${view.family}:${view.revision} ${view.hasOverrides ? "with this run's overrides" : "as launched"}` : `From ${view.family}:${view.revision}`);

  function resetReveal() { revealRequest?.abort(); revealRequest = null; reveals = new Map(); revealAll = false; revealError = ""; exportError = ""; }

  async function showSecrets(name?: string) {
    if (!container || revealRequest) return;
    const key = targetKey, selected = container.name, ctrl = new AbortController();
    revealRequest = ctrl; revealError = ""; exportError = "";
    try {
      const res = await revealECSSecrets(target, selected, ctrl.signal);
      if (ctrl.signal.aborted || targetKey !== key || container?.name !== selected) return;
      const next = name === undefined ? new Map<string, SecretResult>() : new Map(reveals);
      for (const [k, value] of Object.entries(res.values)) if (name === undefined || k === name) next.set(k, { value });
      for (const [k, err] of Object.entries(res.errors)) if (name === undefined || k === name) next.set(k, { error: err });
      reveals = next; revealAll = name === undefined;
    } catch (err) {
      if (!ctrl.signal.aborted && targetKey === key && container?.name === selected) revealError = err instanceof Error ? err.message : String(err);
    } finally { if (revealRequest === ctrl) revealRequest = null; }
  }

  function toggleRow(name: string) {
    if (reveals.has(name)) { const next = new Map(reveals); next.delete(name); reveals = next; exportError = ""; }
    else void showSecrets(name);
  }
  function selectContainer(name: string) { if (name !== containerName) { containerName = name; resetReveal(); query = ""; } }

  const exportKey = $derived(`dotenv:${targetKey}:${containerName}`);
  function copyDotenv() {
    exportError = "";
    try { void copier.copy(envToDotenv(entries, revealedValues), exportKey); }
    catch (err) { exportError = err instanceof Error ? err.message : String(err); }
  }
  const sourceLabel: Record<string, string> = { secret: "secret", override: "override", environment: "env" };
</script>

<RcPanel title="Environment" {description} {index}>
  {#snippet actions()}
    {#if entries.length}<RcButton small variant="ghost" onclick={copyDotenv} title="Copy effective variables in Node .env format">{#if copier.copied === exportKey}<CheckIcon size={11} />Copied{:else}<CopyIcon size={11} />.env{/if}</RcButton>{/if}
    {#if counts.secrets}<RcButton small variant={revealAll ? "default" : "primary"} disabled={!!revealRequest} onclick={() => (revealAll ? resetReveal() : void showSecrets())}>{#if revealAll}<EyeSlashIcon size={11} />Hide secrets{:else}<EyeIcon size={11} />{revealRequest ? "Resolving…" : "Reveal secrets"}{/if}</RcButton>{/if}
  {/snippet}

  {#if loading}
    <div class="flex flex-col gap-2.5 py-1" aria-busy="true">{#each [70, 55, 40] as w (w)}<div class="h-2.5 rounded bg-[var(--bg-element)] animate-pulse" style:width="{w}%"></div>{/each}</div>
  {:else if error}
    <p class="text-[11.5px] text-[var(--accent-red)] mb-2" role="alert">{error}</p>
  {:else if view}
    {#if allCounts.unresolved > 0}
      <div class="alert" role="status">
        <WarningIcon size={13} weight="fill" class="shrink-0 mt-0.5" />
        <div class="flex flex-col gap-0.5">
          <span class="text-[12px] font-semibold text-[var(--text-primary)]">{allCounts.unresolved} secret {allCounts.unresolved === 1 ? "reference doesn't" : "references don't"} resolve</span>
          <span class="text-[11.5px] text-[var(--text-secondary)]">{kind === "task" ? "A relaunch" : "The next task"} will fail with <code class="font-mono text-[11px]">ResourceInitializationError</code> if these references stay unresolved.</span>
        </div>
      </div>
    {/if}

    {#if containers.length > 1 || entries.length > 8}
      <div class="flex items-center justify-between gap-2.5 flex-wrap mb-2">
        {#if containers.length > 1}
          <div class="flex gap-0.5 flex-wrap" role="tablist" aria-label="Container">
            {#each containers as c (c.name)}
              {@const cc = envCounts(c.entries)}
              <button type="button" role="tab" class="tab" class:active={c.name === container?.name} aria-selected={c.name === container?.name} onclick={() => selectContainer(c.name)}>
                <span class="font-mono">{c.name}</span><span class="font-mono text-[10.5px] tabular-nums" class:text-[var(--accent-red)]={cc.unresolved > 0} class:text-[var(--text-tertiary)]={!cc.unresolved}>{cc.effective}</span>
              </button>
            {/each}
          </div>
        {/if}
        {#if entries.length > 8}
          <label class="inline-flex items-center gap-1.5 h-[26px] px-2 rounded-lg border border-[var(--border-subtle)] text-[var(--text-tertiary)] bg-[var(--bg-app)]"><MagnifyingGlassIcon size={11} /><input class="w-44 bg-transparent border-0 outline-none text-[var(--text-primary)] text-[11.5px]" type="search" placeholder="Filter variables" aria-label="Filter variables" bind:value={query} /></label>
        {/if}
      </div>
    {/if}

    {#if revealError}<p class="text-[11.5px] text-[var(--accent-red)] mb-2" role="alert">{revealError}</p>{/if}
    {#if exportError}<p class="text-[11.5px] text-[var(--accent-red)] mb-2" role="alert">{exportError}</p>{/if}

    {#if !entries.length}<p class="rc-empty">No environment variables or secrets{containers.length > 1 ? " on this container" : ""}.</p>
    {:else if !shown.length}<p class="rc-empty">Nothing matches “{query}”.</p>
    {:else}
      <div class="flex flex-col" role="table" aria-label="Environment variables for {container?.name}">
        {#each shown as e, i (`${e.source}:${e.name}:${i}`)}
          {@const result = e.source === "secret" && !e.shadowedBy ? reveals.get(e.name) : undefined}
          {@const value = e.source === "secret" ? (e.shadowedBy ? undefined : revealedValues.get(e.name)) : e.value ?? ""}
          {@const resolutionError = result && "error" in result ? result.error : e.resolveError}
          {@const copyKey = `row:${targetKey}:${containerName}:${e.source}:${e.name}:${i}`}
          {@const linkName = e.source === "secret" ? secretLinkName(e) : null}
          {@const bad = e.source === "secret" && e.resolved === false}
          <div class="row" class:shadowed={!!e.shadowedBy} class:bad role="row">
            <div class="name font-mono" role="cell" title={e.name}>{e.name}</div>
            <div class="flex flex-col gap-0.5 min-w-0" role="cell">
              {#if e.source === "secret"}
                {#if value !== undefined}<code>{value || "(empty)"}</code>{:else}<span class="text-[var(--text-tertiary)] tracking-wider" aria-label="Secret value hidden">••••••••</span>{/if}
                <span class="inline-flex items-center gap-1 min-w-0 text-[10.5px] text-[var(--text-tertiary)]">
                  <LockSimpleIcon size={10} weight="bold" />
                  {#if linkName}<a class="font-mono text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:underline truncate" href="#secrets?{new URLSearchParams({ name: linkName })}" title={e.valueFrom}>{secretRefLabel(e)}</a>{:else}<span class="font-mono truncate" title={e.valueFrom}>{secretRefLabel(e)}</span>{/if}
                </span>
                {#if resolutionError}<span class="text-[10.5px] text-[var(--accent-red)] break-words">{resolutionError}</span>{/if}
              {:else}<code class:dim={!value}>{value || "(empty)"}</code>{/if}
              {#if e.shadowedBy}<span class="text-[10.5px] text-[var(--text-tertiary)]">replaced by {e.shadowedBy === e.source ? "a later entry" : e.shadowedBy === "secret" ? "a secret" : "this run's override"}</span>{/if}
            </div>
            <div class="flex items-center gap-1.5 justify-end min-h-[18px]" role="cell">
              <div class="row-actions">
                {#if e.source === "secret" && !e.shadowedBy && !revealAll && (!bad || result)}
                  <button type="button" class="icon-btn" disabled={!!revealRequest} onclick={() => toggleRow(e.name)} aria-label="{result ? 'Hide' : 'Reveal'} {e.name}" title={result ? "Hide" : "Reveal"}>{#if result}<EyeSlashIcon size={12} />{:else}<EyeIcon size={12} />{/if}</button>
                {/if}
                {#if value !== undefined}
                  <button type="button" class="icon-btn" onclick={() => copier.copy(value, copyKey)} aria-label="Copy {e.name}" title="Copy value">{#if copier.copied === copyKey}<CheckIcon size={12} class="rc-ok" />{:else}<CopyIcon size={12} />{/if}</button>
                {/if}
              </div>
              {#if e.source !== "environment"}<span class="tag" data-source={bad ? "bad" : e.source}>{bad ? "unresolved" : sourceLabel[e.source] ?? e.source}</span>{/if}
            </div>
          </div>
        {/each}
      </div>
    {/if}

    {#if envFiles.length}
      <div class="flex flex-col gap-1.5 mt-3.5">
        <span class="text-[10.5px] tracking-wider uppercase text-[var(--text-tertiary)]">Environment files</span>
        {#each envFiles as f, i (i)}<div class="flex items-center gap-2 text-[11.5px] text-[var(--text-secondary)]"><span class="tag">{f.Type || "file"}</span><span class="font-mono break-all">{f.Value}</span></div>{/each}
        <p class="text-[10.5px] text-[var(--text-tertiary)]">Stored as configured. Tarn doesn't load environment files, so these variables aren't set in the container.</p>
      </div>
    {/if}
    {#if revealedValues.size}<p class="text-[10.5px] text-[var(--text-tertiary)] mt-2.5">Values were fetched when revealed. They may differ from what was injected at launch.</p>{/if}
  {/if}
</RcPanel>

<style>
  .alert { position: relative; display: flex; align-items: flex-start; gap: 8px; margin-bottom: 10px; padding: 9px 12px 9px 18px; border-radius: 8px; color: var(--accent-red); background: color-mix(in srgb, var(--accent-red) 6%, transparent); }
  .alert::before { content: ""; position: absolute; left: 6px; top: 9px; bottom: 9px; width: 2.5px; border-radius: 2px; background: var(--accent-red); }
  .tab { position: relative; display: inline-flex; align-items: center; gap: 7px; height: 26px; padding: 0 10px; border-radius: 8px; border: 1px solid transparent; font-size: 11.5px; color: var(--text-secondary); }
  .tab:hover { color: var(--text-primary); background: var(--bg-element-hover); }
  .tab.active { color: var(--text-primary); background: var(--bg-element); border-color: var(--border-default); padding-left: 16px; }
  .tab.active::before { content: ""; position: absolute; left: 6px; top: 7px; bottom: 7px; width: 2.5px; border-radius: 2px; background: var(--text-primary); }
  .row { display: grid; grid-template-columns: minmax(8rem, 32%) minmax(0, 1fr) auto; gap: 12px; align-items: start; padding: 8px 4px; border-top: 1px solid var(--border-subtle); font-size: 11.5px; }
  .row:first-child { border-top: 0; }
  .row:hover { background: var(--bg-element-hover); }
  .name { color: var(--text-secondary); overflow-wrap: anywhere; padding-top: 1px; }
  .row.shadowed .name { color: var(--text-tertiary); text-decoration: line-through; }
  .row.shadowed code { color: var(--text-tertiary); }
  .row.bad .name { color: var(--accent-red); }
  code { font-family: var(--font-mono, ui-monospace, monospace); color: var(--text-primary); white-space: pre-wrap; overflow-wrap: anywhere; }
  code.dim { color: var(--text-tertiary); font-style: italic; }
  .row-actions { display: flex; gap: 2px; opacity: 0; transition: opacity 120ms ease; }
  .row:hover .row-actions, .row:focus-within .row-actions { opacity: 1; }
  .icon-btn { display: inline-grid; place-items: center; width: 22px; height: 22px; border-radius: 6px; color: var(--text-tertiary); }
  .icon-btn:enabled:hover { color: var(--text-primary); background: var(--bg-element); }
  .icon-btn:disabled { opacity: 0.5; }
  .tag { display: inline-flex; align-items: center; height: 18px; padding: 0 6px; border-radius: 6px; flex-shrink: 0; font: 10px var(--font-mono, ui-monospace, monospace); color: var(--text-secondary); border: 1px solid var(--border-subtle); }
  .tag[data-source="secret"] { color: var(--accent-green); border-color: color-mix(in srgb, var(--accent-green) 45%, transparent); background: color-mix(in srgb, var(--accent-green) 10%, transparent); }
  .tag[data-source="override"] { color: var(--accent-amber); border-color: color-mix(in srgb, var(--accent-amber) 45%, transparent); background: color-mix(in srgb, var(--accent-amber) 10%, transparent); }
  .tag[data-source="bad"] { color: var(--accent-red); border-color: color-mix(in srgb, var(--accent-red) 45%, transparent); background: color-mix(in srgb, var(--accent-red) 10%, transparent); }
  @media (max-width: 600px) { .row { grid-template-columns: minmax(0, 1fr) auto; } .row-actions { opacity: 1; } }
  @media (hover: none) { .row-actions { opacity: 1; } }
</style>
