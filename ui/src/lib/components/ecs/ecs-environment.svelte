<script lang="ts">
  import { onDestroy, untrack } from "svelte";
  import {
    CheckIcon,
    CopyIcon,
    EyeIcon,
    EyeSlashIcon,
    LockSimpleIcon,
    MagnifyingGlassIcon,
    WarningIcon,
  } from "phosphor-svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import { createCopier } from "#lib/clipboard.svelte";
  import { fetchECSEnvironment, revealECSSecrets, type ECSEnvTarget } from "#lib/api";
  import { envCounts, envToDotenv, filterEnvEntries, secretLinkName, secretRefLabel } from "#lib/ecs";
  import { getDashboard } from "#lib/state.svelte";
  import type { ECSEnvironmentView } from "#lib/types";

  let {
    target,
    kind,
    index = 0,
  }: {
    /** A task's own launch environment, or a task definition revision's. */
    target: ECSEnvTarget;
    kind: "task" | "service";
    index?: number;
  } = $props();

  const dashboard = getDashboard();
  const copier = createCopier();
  const targetKey = $derived("task" in target ? `task:${target.task}` : `def:${target.taskDefinition}`);

  let view = $state<ECSEnvironmentView | null>(null);
  let loading = $state(false);
  let error = $state("");
  let containerName = $state("");
  let query = $state("");
  let exportError = $state("");

  type SecretResult = { value: string } | { error: string };
  let reveals = $state.raw(new Map<string, SecretResult>());
  let revealAll = $state(false);
  let revealRequest = $state.raw<AbortController | null>(null);
  let revealError = $state("");
  onDestroy(() => revealRequest?.abort());

  let lastKey = "";
  $effect(() => {
    const key = targetKey;
    // Each successful overview refresh can change which references resolve.
    void dashboard.data?.ecs;
    const t = untrack(() => target);
    const switched = key !== lastKey;
    lastKey = key;
    if (switched) {
      view = null;
      error = "";
      untrack(resetReveal);
      query = "";
    }
    const controller = new AbortController();
    loading = untrack(() => view === null);
    fetchECSEnvironment(t, controller.signal)
      .then((v) => {
        if (controller.signal.aborted) return;
        if (!v.containers.some((c) => c.name === containerName)) selectContainer(v.containers[0]?.name ?? "");
        view = v;
        error = "";
      })
      .catch((err) => {
        if (controller.signal.aborted) return;
        error = err instanceof Error ? err.message : String(err);
      })
      .finally(() => {
        if (!controller.signal.aborted) loading = false;
      });
    return () => controller.abort();
  });

  const containers = $derived(view?.containers ?? []);
  const container = $derived(containers.find((c) => c.name === containerName) ?? containers[0] ?? null);
  const entries = $derived(container?.entries ?? []);
  const shown = $derived(filterEnvEntries(entries, query));
  const counts = $derived(envCounts(entries));
  const allCounts = $derived(envCounts(containers.flatMap((c) => c.entries)));
  const revealedValues = $derived.by(() => {
    const values = new Map<string, string>();
    for (const [name, result] of reveals) {
      if ("value" in result) values.set(name, result.value);
    }
    return values;
  });
  const envFiles = $derived(container?.environmentFiles ?? []);

  const description = $derived.by(() => {
    if (!view) return kind === "task" ? "What this task's containers were launched with." : "What this service's tasks launch with.";
    const rev = `${view.family}:${view.revision}`;
    if (kind === "task") return view.hasOverrides ? `${rev} with this run's overrides` : `${rev} as launched`;
    return `From ${rev}`;
  });

  function resetReveal() {
    revealRequest?.abort();
    revealRequest = null;
    reveals = new Map();
    revealAll = false;
    revealError = "";
    exportError = "";
  }

  async function showSecrets(name?: string) {
    if (!container || revealRequest) return;
    const key = targetKey;
    const selected = container.name;
    const controller = new AbortController();
    revealRequest = controller;
    revealError = "";
    exportError = "";
    try {
      const result = await revealECSSecrets(target, selected, controller.signal);
      if (controller.signal.aborted || targetKey !== key || container?.name !== selected) return;
      const next = name === undefined ? new Map<string, SecretResult>() : new Map(reveals);
      for (const [variable, value] of Object.entries(result.values)) {
        if (name === undefined || variable === name) next.set(variable, { value });
      }
      for (const [variable, error] of Object.entries(result.errors)) {
        if (name === undefined || variable === name) next.set(variable, { error });
      }
      reveals = next;
      revealAll = name === undefined;
    } catch (err) {
      if (!controller.signal.aborted && targetKey === key && container?.name === selected) {
        revealError = err instanceof Error ? err.message : String(err);
      }
    } finally {
      if (revealRequest === controller) revealRequest = null;
    }
  }

  function toggleRevealAll() {
    if (revealAll) resetReveal();
    else void showSecrets();
  }

  function toggleRow(name: string) {
    if (reveals.has(name)) {
      const next = new Map(reveals);
      next.delete(name);
      reveals = next;
      exportError = "";
      return;
    }
    void showSecrets(name);
  }

  function selectContainer(name: string) {
    if (name === containerName) return;
    containerName = name;
    resetReveal();
    query = "";
  }

  const exportKey = $derived(`dotenv:${targetKey}:${containerName}`);
  function copyDotenv() {
    exportError = "";
    try {
      void copier.copy(envToDotenv(entries, revealedValues), exportKey);
    } catch (err) {
      exportError = err instanceof Error ? err.message : String(err);
    }
  }

  const sourceLabel: Record<string, string> = { secret: "secret", override: "override", environment: "env" };
</script>

<RcPanel title="Environment" {description} {index}>
  {#snippet actions()}
    {#if entries.length > 0}
      <RcButton small variant="ghost" onclick={copyDotenv} title="Copy effective variables in Node .env format">
        {#if copier.copied === exportKey}<CheckIcon size={11} />Copied{:else}<CopyIcon size={11} />.env{/if}
      </RcButton>
    {/if}
    {#if counts.secrets > 0}
      <RcButton small variant={revealAll ? "default" : "primary"} disabled={!!revealRequest} onclick={toggleRevealAll}>
        {#if revealAll}<EyeSlashIcon size={11} />Hide secrets{:else}<EyeIcon size={11} />{revealRequest ? "Resolving…" : "Reveal secrets"}{/if}
      </RcButton>
    {/if}
  {/snippet}

  {#if loading}
    <div class="skeleton" aria-busy="true">
      {#each [0, 1, 2] as i (i)}<div class="sk-row" style:--w="{70 - i * 15}%"></div>{/each}
    </div>
  {:else if error}
    <p class="error" role="alert">{error}</p>
  {:else if view}
    {#if allCounts.unresolved > 0}
      <div class="alert" role="status">
        <WarningIcon size={13} weight="fill" />
        <div>
          <span class="alert-title">
            {allCounts.unresolved} secret {allCounts.unresolved === 1 ? "reference doesn't" : "references don't"} resolve
          </span>
          <span class="alert-note">
            {kind === "task" ? "A relaunch" : "The next task"} will fail with <code>ResourceInitializationError</code> if these references stay unresolved.
          </span>
        </div>
      </div>
    {/if}

    {#if containers.length > 1 || entries.length > 8}
      <div class="toolbar">
        {#if containers.length > 1}
          <div class="tabs" role="tablist" aria-label="Container">
            {#each containers as c (c.name)}
              {@const cc = envCounts(c.entries)}
              <button
                type="button"
                role="tab"
                class="tab"
                class:active={c.name === container?.name}
                aria-selected={c.name === container?.name}
                onclick={() => selectContainer(c.name)}
              >
                <span class="mono">{c.name}</span>
                <span class="tab-count" class:bad={cc.unresolved > 0}>{cc.effective}</span>
              </button>
            {/each}
          </div>
        {/if}
        {#if entries.length > 8}
          <label class="search">
            <MagnifyingGlassIcon size={11} />
            <input type="search" placeholder="Filter variables" aria-label="Filter variables" bind:value={query} />
          </label>
        {/if}
      </div>
    {/if}

    {#if revealError}<p class="error" role="alert">{revealError}</p>{/if}
    {#if exportError}<p class="error" role="alert">{exportError}</p>{/if}

    {#if entries.length === 0}
      <p class="empty">No environment variables or secrets{containers.length > 1 ? " on this container" : ""}.</p>
    {:else if shown.length === 0}
      <p class="empty">Nothing matches “{query}”.</p>
    {:else}
      <div class="rows" role="table" aria-label="Environment variables for {container?.name}">
        {#each shown as e, i (`${e.source}:${e.name}:${i}`)}
          {@const result = e.source === "secret" && !e.shadowedBy ? reveals.get(e.name) : undefined}
          {@const value = e.source === "secret" ? (e.shadowedBy ? undefined : revealedValues.get(e.name)) : e.value ?? ""}
          {@const resolutionError = result && "error" in result ? result.error : e.resolveError}
          {@const copyKey = `row:${targetKey}:${containerName}:${e.source}:${e.name}:${i}`}
          {@const linkName = e.source === "secret" ? secretLinkName(e) : null}
          {@const bad = e.source === "secret" && e.resolved === false}
          <div class="row" class:shadowed={!!e.shadowedBy} class:bad role="row">
            <div class="name mono" role="cell" title={e.name}>{e.name}</div>
            <div class="value" role="cell">
              {#if e.source === "secret"}
                {#if value !== undefined}
                  <code>{value || "(empty)"}</code>
                {:else}
                  <span class="masked" aria-label="Secret value hidden">••••••••</span>
                {/if}
                <span class="ref">
                  <LockSimpleIcon size={10} weight="bold" />
                  {#if linkName}
                    <a href="#secrets?{new URLSearchParams({ name: linkName })}" title={e.valueFrom}>{secretRefLabel(e)}</a>
                  {:else}
                    <span class="mono" title={e.valueFrom}>{secretRefLabel(e)}</span>
                  {/if}
                </span>
                {#if resolutionError}<span class="resolve-error">{resolutionError}</span>{/if}
              {:else}
                <code class:dim={!value}>{value || "(empty)"}</code>
              {/if}
              {#if e.shadowedBy}<span class="note">replaced by {e.shadowedBy === e.source ? "a later entry" : e.shadowedBy === "secret" ? "a secret" : "this run's override"}</span>{/if}
            </div>
            <div class="meta" role="cell">
              <div class="row-actions">
                {#if e.source === "secret" && !e.shadowedBy && !revealAll && (!bad || result)}
                  <button type="button" class="icon-btn" disabled={!!revealRequest} onclick={() => toggleRow(e.name)} aria-label="{result ? 'Hide' : 'Reveal'} {e.name}" title={result ? "Hide" : "Reveal"}>
                    {#if result}<EyeSlashIcon size={12} />{:else}<EyeIcon size={12} />{/if}
                  </button>
                {/if}
                {#if value !== undefined}
                  <button type="button" class="icon-btn" onclick={() => copier.copy(value, copyKey)} aria-label="Copy {e.name}" title="Copy value">
                    {#if copier.copied === copyKey}<CheckIcon size={12} class="ok" />{:else}<CopyIcon size={12} />{/if}
                  </button>
                {/if}
              </div>
              {#if e.source !== "environment"}
                <span class="tag" data-source={bad ? "bad" : e.source}>{bad ? "unresolved" : sourceLabel[e.source] ?? e.source}</span>
              {/if}
            </div>
          </div>
        {/each}
      </div>
    {/if}

    {#if envFiles.length > 0}
      <div class="files">
        <span class="files-label">Environment files</span>
        {#each envFiles as f, i (i)}
          <div class="file"><span class="tag">{f.Type || "file"}</span><span class="mono">{f.Value}</span></div>
        {/each}
        <p class="files-note">Stored as configured. Tarn doesn't load environment files, so these variables aren't set in the container.</p>
      </div>
    {/if}

    {#if revealedValues.size > 0}
      <p class="footnote">Values were fetched when revealed. They may differ from what was injected at launch.</p>
    {/if}
  {/if}
</RcPanel>

<style>
  .mono { font-family: var(--font-mono, ui-monospace, monospace); }

  .alert {
    position: relative; display: flex; align-items: flex-start; gap: 8px; margin-bottom: 10px;
    padding: 9px 12px 9px 18px; border-radius: 8px; color: var(--accent-red);
    background: color-mix(in srgb, var(--accent-red) 6%, transparent);
  }
  .alert::before {
    content: ""; position: absolute; left: 6px; top: 9px; bottom: 9px; width: 2.5px; border-radius: 2px; background: var(--accent-red);
  }
  .alert > :global(svg) { flex-shrink: 0; margin-top: 2px; }
  .alert div { display: flex; flex-direction: column; gap: 2px; }
  .alert-title { font-size: 12px; font-weight: 600; color: var(--text-primary); }
  .alert-note { font-size: 11.5px; color: var(--text-secondary); }
  .alert-note code { font-family: var(--font-mono, ui-monospace, monospace); font-size: 11px; }

  .toolbar { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; margin-bottom: 8px; }
  .tabs { display: flex; gap: 2px; flex-wrap: wrap; }
  .tab {
    position: relative; display: inline-flex; align-items: center; gap: 7px; height: 26px; padding: 0 10px;
    border-radius: 8px; border: 1px solid transparent; font-size: 11.5px; color: var(--text-secondary);
    transition: color 120ms ease, background 120ms ease, border-color 120ms ease, padding-left 200ms var(--ease-snappy);
  }
  .tab:hover { color: var(--text-primary); background: var(--bg-element-hover); }
  .tab.active { color: var(--text-primary); background: var(--bg-element); border-color: var(--border-default); padding-left: 16px; }
  .tab.active::before {
    content: ""; position: absolute; left: 6px; top: 7px; bottom: 7px; width: 2.5px; border-radius: 2px; background: var(--text-primary);
  }
  .tab:active { transform: scale(0.96); }
  .tab:focus-visible { outline: 1px solid var(--border-focus); outline-offset: 1px; }
  .tab-count { font: 10.5px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); font-variant-numeric: tabular-nums; }
  .tab-count.bad { color: var(--accent-red); }

  .search {
    display: inline-flex; align-items: center; gap: 6px; height: 26px; padding: 0 9px; border-radius: 8px;
    border: 1px solid var(--border-subtle); color: var(--text-tertiary); background: var(--bg-app);
  }
  .search:focus-within { border-color: var(--border-focus); }
  .search input { width: 11rem; border: 0; outline: none; background: transparent; color: var(--text-primary); font-size: 11.5px; }

  .rows { display: flex; flex-direction: column; }
  .row {
    display: grid; grid-template-columns: minmax(8rem, 32%) minmax(0, 1fr) auto; gap: 12px; align-items: start;
    padding: 8px 4px; border-top: 1px solid var(--border-subtle); font-size: 11.5px; transition: background 120ms ease;
  }
  .row:first-child { border-top: 0; }
  .row:hover { background: var(--bg-element-hover); }
  .name { color: var(--text-secondary); overflow-wrap: anywhere; padding-top: 1px; }
  .row.shadowed .name { color: var(--text-tertiary); text-decoration: line-through; text-decoration-color: var(--border-default); }
  .row.shadowed code { color: var(--text-tertiary); }
  .row.bad .name { color: var(--accent-red); }

  .value { display: flex; flex-direction: column; gap: 3px; min-width: 0; }
  code { font-family: var(--font-mono, ui-monospace, monospace); color: var(--text-primary); white-space: pre-wrap; overflow-wrap: anywhere; }
  code.dim { color: var(--text-tertiary); font-style: italic; }
  .masked { color: var(--text-tertiary); letter-spacing: 0.08em; }
  .ref { display: inline-flex; align-items: center; gap: 5px; min-width: 0; font-size: 10.5px; color: var(--text-tertiary); }
  .ref a, .ref span { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .ref a { font-family: var(--font-mono, ui-monospace, monospace); color: var(--text-secondary); text-decoration: none; transition: color 120ms ease; }
  .ref a:hover { color: var(--text-primary); text-decoration: underline; text-underline-offset: 2px; }
  .resolve-error { font-size: 10.5px; color: var(--accent-red); overflow-wrap: anywhere; }
  .note { font-size: 10.5px; color: var(--text-tertiary); }

  .meta { display: flex; align-items: center; gap: 6px; justify-content: flex-end; min-height: 18px; }
  .row-actions { display: flex; gap: 2px; opacity: 0; transition: opacity 120ms ease; }
  .row:hover .row-actions, .row:focus-within .row-actions { opacity: 1; }
  .icon-btn {
    display: inline-grid; place-items: center; width: 22px; height: 22px; border-radius: 6px; color: var(--text-tertiary);
    transition: color 120ms ease, background 120ms ease, transform 120ms ease;
  }
  .icon-btn:enabled:hover { color: var(--text-primary); background: var(--bg-element); }
  .icon-btn:disabled { opacity: 0.5; cursor: default; }
  .icon-btn:active { transform: scale(0.96); }
  .icon-btn:focus-visible { outline: 1px solid var(--border-focus); outline-offset: 1px; }
  .icon-btn :global(.ok) { color: var(--accent-green); }

  .tag {
    display: inline-flex; align-items: center; height: 18px; padding: 0 6px; border-radius: 6px; flex-shrink: 0;
    font: 10px var(--font-mono, ui-monospace, monospace); letter-spacing: 0.02em; color: var(--text-secondary);
    border: 1px solid var(--border-subtle);
  }
  .tag[data-source="secret"] {
    color: var(--accent-green); border-color: color-mix(in srgb, var(--accent-green) 45%, transparent);
    background: color-mix(in srgb, var(--accent-green) 10%, transparent);
  }
  .tag[data-source="override"] {
    color: var(--accent-amber); border-color: color-mix(in srgb, var(--accent-amber) 45%, transparent);
    background: color-mix(in srgb, var(--accent-amber) 10%, transparent);
  }
  .tag[data-source="bad"] {
    color: var(--accent-red); border-color: color-mix(in srgb, var(--accent-red) 45%, transparent);
    background: color-mix(in srgb, var(--accent-red) 10%, transparent);
  }

  .files { display: flex; flex-direction: column; gap: 6px; margin-top: 14px; }
  .files-label { font-size: 10.5px; letter-spacing: 0.06em; text-transform: uppercase; color: var(--text-tertiary); }
  .file { display: flex; align-items: center; gap: 8px; font-size: 11.5px; color: var(--text-secondary); min-width: 0; }
  .file .mono { overflow-wrap: anywhere; }
  .files-note, .footnote { font-size: 10.5px; color: var(--text-tertiary); }
  .footnote { margin-top: 10px; }

  .empty, .error { font-size: 11.5px; color: var(--text-tertiary); }
  .error { color: var(--accent-red); margin-bottom: 8px; }

  .skeleton { display: flex; flex-direction: column; gap: 10px; padding: 4px 0; }
  .sk-row { height: 10px; width: var(--w); border-radius: 4px; background: var(--bg-element); animation: pulse 1.2s ease-in-out infinite; }
  @keyframes pulse { 50% { opacity: 0.5; } }

  @media (max-width: 600px) {
    .row { grid-template-columns: minmax(0, 1fr) auto; }
    .value { grid-column: 1 / -1; grid-row: 2; }
    .row-actions { opacity: 1; }
  }
  @media (hover: none) { .row-actions { opacity: 1; } }
  @media (prefers-reduced-motion: reduce) {
    .row, .tab, .icon-btn, .row-actions { transition: none; }
    .sk-row { animation: none; }
  }
</style>
