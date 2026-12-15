<script lang="ts">
  import { onMount } from "svelte";
  import { fly } from "svelte/transition";
  import { PlusIcon } from "phosphor-svelte";
  import ResourceSection from "./resource-section.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import RcListRow from "#lib/components/rack/rc-list-row.svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RuleDetail from "#lib/components/eventbridge/rule-detail.svelte";
  import RuleForm, { type RuleDraft } from "#lib/components/eventbridge/rule-form.svelte";
  import PipeDetail from "#lib/components/eventbridge/pipe-detail.svelte";
  import {
    putEventBridgeRule, enableEventBridgeRule, disableEventBridgeRule, deleteEventBridgeRule,
    putEventBridgeTargets, removeEventBridgeTargets, fireEventBridgeRule,
    startEventBridgePipe, stopEventBridgePipe, deleteEventBridgePipe,
  } from "#lib/api";
  import { describeSchedule } from "#lib/eventbridge-schedule";
  import { matchesResourceFilter } from "#lib/filter-utils";
  import { hashParams, replaceHash } from "#lib/section-helpers";
  import { getDashboard, getDashboardFilters, refresh } from "#lib/state.svelte";
  import type { EventBridgePipeSummary, EventBridgeRuleSummary } from "#lib/types";

  let { sidebarCollapsed = false, onToggleSidebar = () => {} }: { sidebarCollapsed?: boolean; onToggleSidebar?: () => void } = $props();

  const dashboard = getDashboard(), filters = getDashboardFilters();
  const functions = $derived(dashboard.data?.functions ?? []);
  const rules = $derived((dashboard.data?.eventBridgeRules ?? []).filter(() => matchesResourceFilter("eventbridge", filters.tagFilter)));
  const pipes = $derived((dashboard.data?.eventBridgePipes ?? []).filter(() => matchesResourceFilter("eventbridge", filters.tagFilter)));

  let view = $state<"rules" | "pipes">("rules");
  let selectedName = $state<string | null>(null);
  let selectedPipeName = $state<string | null>(null);
  let creating = $state(false);
  let query = $state("");
  let error = $state<string | null>(null);

  const visibleRules = $derived.by(() => {
    const q = query.trim().toLowerCase();
    return q ? rules.filter((r) => r.name.toLowerCase().includes(q) || r.scheduleExpression.toLowerCase().includes(q) || (r.eventBusName ?? "").toLowerCase().includes(q)) : rules;
  });
  const visiblePipes = $derived.by(() => {
    const q = query.trim().toLowerCase();
    return q ? pipes.filter((p) => p.name.toLowerCase().includes(q) || (p.sourceTable ?? "").toLowerCase().includes(q) || (p.targetBus ?? "").toLowerCase().includes(q)) : pipes;
  });

  const selectedRule = $derived(rules.find((r) => r.name === selectedName) ?? rules[0] ?? null);
  const selectedPipe = $derived(pipes.find((p) => p.name === selectedPipeName) ?? pipes[0] ?? null);
  const enabledCount = $derived(rules.filter((r) => r.state === "ENABLED").length);
  const targetCount = $derived(rules.reduce((n, r) => n + (r.targets?.length ?? 0), 0));
  const runningPipes = $derived(pipes.filter((p) => p.currentState === "RUNNING").length);
  const failing = (r: EventBridgeRuleSummary) => (r.targets ?? []).some((t) => /error|fail/i.test(t.lastResult ?? ""));
  const blankDraft: RuleDraft = { name: "", scheduleExpression: "rate(5 minutes)", eventPattern: "", description: "", enabled: true };

  const selectRule = (name: string) => { view = "rules"; selectedName = name; creating = false; replaceHash("eventbridge", { rule: name }); };
  const selectPipe = (name: string) => { view = "pipes"; selectedPipeName = name; creating = false; replaceHash("eventbridge", { pipe: name }); };
  const switchView = (next: "rules" | "pipes") => { view = next; creating = false; query = ""; };

  onMount(() => {
    const params = hashParams();
    const p = params.get("pipe");
    const r = params.get("rule");
    if (p) { view = "pipes"; selectedPipeName = p; }
    else if (r) { view = "rules"; selectedName = r; }
    else if (rules.length === 0 && pipes.length > 0) { view = "pipes"; }
  });

  async function run<T>(action: () => Promise<T>): Promise<T | null> {
    error = null;
    try { const res = await action(); await refresh(); return res; }
    catch (err) { error = err instanceof Error ? err.message : "Request failed"; return null; }
  }
  const putRule = (name: string, d: RuleDraft) => run(() => putEventBridgeRule({ name, scheduleExpression: d.scheduleExpression, eventPattern: d.eventPattern, description: d.description, state: d.enabled ? "ENABLED" : "DISABLED" }));
  const create = async (d: RuleDraft) => { if (await putRule(d.name, d)) selectRule(d.name); };
  const save = async (d: RuleDraft) => { if (selectedRule) await putRule(selectedRule.name, d); };
  const toggleRule = async () => { if (selectedRule) { const { name, state } = selectedRule; await run(() => (state === "ENABLED" ? disableEventBridgeRule(name) : enableEventBridgeRule(name))); } };
  const fire = () => (selectedRule ? run(() => fireEventBridgeRule(selectedRule.name)) : Promise.resolve(null));
  const removeRule = async () => {
    if (!selectedRule) return;
    const name = selectedRule.name;
    if (await run(async () => { await deleteEventBridgeRule(name); return true; })) { selectedName = null; replaceHash("eventbridge"); }
  };
  const runTargetOp = async (fn: (name: string) => Promise<{ failedEntryCount: number; failedEntries: Array<{ errorMessage?: string }> }>, fallback: string) => {
    if (!selectedRule) return false;
    const name = selectedRule.name;
    return !!(await run(async () => {
      const res = await fn(name);
      if (res.failedEntryCount > 0) throw new Error(res.failedEntries[0]?.errorMessage ?? fallback);
      return true;
    }));
  };
  const addTarget = (target: { id: string; arn: string; input?: string; inputPath?: string }) => runTargetOp((n) => putEventBridgeTargets(n, [target]), "Failed to add target");
  const removeTarget = async (id: string) => { await runTargetOp((n) => removeEventBridgeTargets(n, [id]), "Failed to remove target"); };

  const togglePipe = async () => {
    if (!selectedPipe) return;
    const { name, currentState } = selectedPipe;
    await run(() => (currentState === "RUNNING" ? stopEventBridgePipe(name) : startEventBridgePipe(name)));
  };
  const removePipe = async () => {
    if (!selectedPipe) return;
    const name = selectedPipe.name;
    if (await run(async () => { await deleteEventBridgePipe(name); return true; })) { selectedPipeName = null; replaceHash("eventbridge"); }
  };

  type ListItem = { kind: "rule"; rule: EventBridgeRuleSummary } | { kind: "pipe"; pipe: EventBridgePipeSummary };
  const listItems = $derived<ListItem[]>(
    view === "pipes"
      ? visiblePipes.map((pipe) => ({ kind: "pipe", pipe }))
      : visibleRules.map((rule) => ({ kind: "rule", rule })),
  );
  const itemId = (it: ListItem) => (it.kind === "pipe" ? it.pipe.name : it.rule.name);
  const description = $derived(
    `${rules.length} rule${rules.length === 1 ? "" : "s"} · ${pipes.length} pipe${pipes.length === 1 ? "" : "s"} · ${enabledCount} enabled · ${targetCount} target${targetCount === 1 ? "" : "s"}`,
  );
</script>

<ResourceSection
  class="eventbridge"
  title="EventBridge"
  {description}
  chipTitle={(it) => it.kind === "pipe" ? `${it.pipe.name} (${it.pipe.currentState})` : `${it.rule.name} (${it.rule.state} · ${it.rule.scheduleExpression})`}
  slug="eventbridge"
  {sidebarCollapsed}
  {onToggleSidebar}
  showTagFilter={false}
  items={listItems}
  totalCount={view === "pipes" ? pipes.length : rules.length}
  empty={view === "pipes" ? pipes.length === 0 : !rules.length && !creating}
  selectedId={creating ? null : view === "pipes" ? (selectedPipe?.name ?? null) : (selectedRule?.name ?? null)}
  getId={itemId}
  onSelect={(name) => (view === "pipes" ? selectPipe(name) : selectRule(name))}
  bind:query
  searchPlaceholder={view === "pipes" ? "Filter pipes..." : "Filter rules..."}
  listLabel={view === "pipes" ? "Pipe list" : "Rule list"}
  overviewLabel={view === "pipes" ? "Pipes overview" : "Rules overview"}
  switcherLabel={view === "pipes" ? "Pipe switcher" : "Rule switcher"}
>
  {#snippet headerActions()}
    <div class="inline-flex items-center rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-element)] p-0.5 text-[11px]" role="tablist" aria-label="EventBridge resource type">
      <button type="button" role="tab" aria-selected={view === "rules"} class="rounded-md px-2.5 py-1 transition-colors {view === 'rules' ? 'bg-[var(--bg-stage)] text-[var(--text-primary)] font-medium shadow-xs' : 'text-[var(--text-secondary)] hover:text-[var(--text-primary)]'}" onclick={() => switchView("rules")}>
        Rules <span class="font-mono text-[10px] opacity-70">{rules.length}</span>
      </button>
      <button type="button" role="tab" aria-selected={view === "pipes"} class="rounded-md px-2.5 py-1 transition-colors {view === 'pipes' ? 'bg-[var(--bg-stage)] text-[var(--text-primary)] font-medium shadow-xs' : 'text-[var(--text-secondary)] hover:text-[var(--text-primary)]'}" onclick={() => switchView("pipes")}>
        Pipes <span class="font-mono text-[10px] opacity-70">{pipes.length}</span>
      </button>
    </div>
    {#if view === "rules"}
      <RcButton variant={creating ? "default" : "primary"} small onclick={() => (creating = !creating)}><PlusIcon size={11} />New rule</RcButton>
    {/if}
  {/snippet}

  {#snippet emptyState()}
    {#if view === "pipes"}
      <div class="flex flex-col items-center gap-2">
        <h2>No pipes yet</h2>
        <p class="mb-2 max-w-[420px]">Create an EventBridge Pipe via Terraform (<code>aws_pipes_pipe</code>), AWS CLI, or SDK to stream DynamoDB Stream records into an EventBridge bus.</p>
      </div>
    {:else}
      <div class="flex flex-col items-center gap-2">
        <h2>No rules yet</h2>
        <p class="mb-2 max-w-[380px]">Rules run targets on a schedule, when an event matches a pattern, or when you fire them by hand.</p>
        <RcButton variant="primary" onclick={() => (creating = true)}><PlusIcon size={12} />Create your first rule</RcButton>
      </div>
    {/if}
  {/snippet}

  {#snippet toolbarStats()}
    {#if view === "pipes"}
      <span class="toolbar-stat" title="{runningPipes} running pipes"><span class="status-dot green"></span><span>{runningPipes} running</span></span>
    {:else}
      <span class="toolbar-stat" title="{enabledCount} enabled rules"><span class="status-dot green"></span><span>{enabledCount} enabled</span></span>
      <span class="toolbar-stat" title="{targetCount} targets"><span class="status-dot blue"></span><span>{targetCount} targets</span></span>
    {/if}
  {/snippet}

  {#snippet chip(it)}
    {#if it.kind === "pipe"}
      <span class="chip-dot" style:background={it.pipe.currentState === "RUNNING" ? "var(--accent-green, #10b981)" : "var(--text-tertiary)"}></span>
      <span class="chip-name">{it.pipe.name}</span><span class="chip-badge">{it.pipe.deliveredCount} sent</span>
    {:else}
      <span class="chip-dot" style:background={it.rule.state === "ENABLED" ? "var(--accent-green, #10b981)" : "var(--text-tertiary)"}></span>
      <span class="chip-name">{it.rule.name}</span><span class="chip-badge">{it.rule.targets?.length ?? 0} targets</span>
    {/if}
  {/snippet}

  {#snippet row(it, isSelected)}
    {#if it.kind === "pipe"}
      <RcListRow mono title={it.pipe.name} sub="{it.pipe.sourceTable ?? 'stream'} → {it.pipe.targetBus ?? 'default'}" selected={isSelected} onclick={() => selectPipe(it.pipe.name)}>
        {#snippet trailing()}
          {#if it.pipe.currentState !== "RUNNING"}<span class="text-[10px] px-1.5 py-px rounded-md bg-[var(--bg-element)] text-[var(--text-tertiary)]">stopped</span>
          {:else if it.pipe.lastError}<span class="text-[10px] px-1.5 py-px rounded-md text-[var(--accent-red)] bg-[color-mix(in_srgb,var(--accent-red)_12%,transparent)]">error</span>
          {:else if it.pipe.deliveredCount > 0}<span class="font-mono text-[10.5px] text-[var(--text-tertiary)]" title="{it.pipe.deliveredCount} delivered">{it.pipe.deliveredCount}</span>{/if}
        {/snippet}
      </RcListRow>
    {:else}
      <RcListRow mono title={it.rule.name} sub={describeSchedule(it.rule.scheduleExpression).label} selected={isSelected} onclick={() => selectRule(it.rule.name)}>
        {#snippet trailing()}
          {#if it.rule.state !== "ENABLED"}<span class="text-[10px] px-1.5 py-px rounded-md bg-[var(--bg-element)] text-[var(--text-tertiary)]">off</span>
          {:else if failing(it.rule)}<span class="text-[10px] px-1.5 py-px rounded-md text-[var(--accent-red)] bg-[color-mix(in_srgb,var(--accent-red)_12%,transparent)]">failing</span>
          {:else if it.rule.targets?.length}<span class="font-mono text-[10.5px] text-[var(--text-tertiary)]" title="{it.rule.targets.length} targets">{it.rule.targets.length}</span>{/if}
        {/snippet}
      </RcListRow>
    {/if}
  {/snippet}

  {#snippet detail()}
    {#if view === "pipes"}
      {#if selectedPipe}{#key selectedPipe.name}<PipeDetail pipe={selectedPipe} ontoggle={togglePipe} ondelete={removePipe} />{/key}{/if}
    {:else if creating}
      <RcPanel title="New rule" description="Choose a schedule or event pattern, then add targets."><RuleForm initial={blankDraft} creating submitLabel="Create rule" onsubmit={create} oncancel={() => (creating = false)} /></RcPanel>
    {:else if selectedRule}
      {#key selectedRule.name}<RuleDetail rule={selectedRule} {functions} onsave={save} ontoggle={toggleRule} onfire={fire} ondelete={removeRule} onaddtarget={addTarget} onremovetarget={removeTarget} />{/key}
    {/if}
  {/snippet}

  {#snippet extra()}
    {#if error}
      <div class="error" transition:fly={{ y: -4, duration: 180 }}>
        <span class="flex-1">{error}</span>
        <button type="button" class="border-0 bg-transparent text-[15px] text-[var(--accent-red)] cursor-pointer px-1" aria-label="Dismiss" onclick={() => (error = null)}>×</button>
      </div>
    {/if}
  {/snippet}
</ResourceSection>

<style>
  :global(.eventbridge > .layout), :global(.eventbridge > .sec-blank) { order: 2; }
  .error { order: 1; display: flex; align-items: center; gap: 10px; margin-top: 12px; padding: 8px 12px; border-radius: 10px; font-size: 11.5px; color: var(--accent-red); max-width: 1320px; border: 1px solid color-mix(in srgb, var(--accent-red) 45%, transparent); background: color-mix(in srgb, var(--accent-red) 10%, transparent); }
</style>
