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
  import { putEventBridgeRule, enableEventBridgeRule, disableEventBridgeRule, deleteEventBridgeRule, putEventBridgeTargets, removeEventBridgeTargets, fireEventBridgeRule } from "#lib/api";
  import { describeSchedule } from "#lib/eventbridge-schedule";
  import { matchesResourceFilter } from "#lib/filter-utils";
  import { hashParams, replaceHash } from "#lib/section-helpers";
  import { getDashboard, getDashboardFilters, refresh } from "#lib/state.svelte";
  import type { EventBridgeRuleSummary } from "#lib/types";

  let { sidebarCollapsed = false, onToggleSidebar = () => {} }: { sidebarCollapsed?: boolean; onToggleSidebar?: () => void } = $props();

  const dashboard = getDashboard(), filters = getDashboardFilters();
  const functions = $derived(dashboard.data?.functions ?? []);
  const rules = $derived((dashboard.data?.eventBridgeRules ?? []).filter(() => matchesResourceFilter("eventbridge", filters.tagFilter)));
  let selectedName = $state<string | null>(null), creating = $state(false), query = $state(""), error = $state<string | null>(null);

  const visible = $derived.by(() => { const q = query.trim().toLowerCase(); return q ? rules.filter((r) => r.name.toLowerCase().includes(q) || r.scheduleExpression.toLowerCase().includes(q)) : rules; });
  const selected = $derived(rules.find((r) => r.name === selectedName) ?? rules[0] ?? null);
  const enabledCount = $derived(rules.filter((r) => r.state === "ENABLED").length);
  const targetCount = $derived(rules.reduce((n, r) => n + (r.targets?.length ?? 0), 0));
  const failing = (r: EventBridgeRuleSummary) => (r.targets ?? []).some((t) => /error|fail/i.test(t.lastResult ?? ""));
  const blankDraft: RuleDraft = { name: "", scheduleExpression: "rate(5 minutes)", eventPattern: "", description: "", enabled: true };

  const select = (name: string) => { selectedName = name; creating = false; replaceHash("eventbridge", { rule: name }); };
  onMount(() => { const r = hashParams().get("rule"); if (r) selectedName = r; });

  async function run<T>(action: () => Promise<T>): Promise<T | null> {
    error = null;
    try { const res = await action(); await refresh(); return res; }
    catch (err) { error = err instanceof Error ? err.message : "Request failed"; return null; }
  }
  const putRule = (name: string, d: RuleDraft) => run(() => putEventBridgeRule({ name, scheduleExpression: d.scheduleExpression, eventPattern: d.eventPattern, description: d.description, state: d.enabled ? "ENABLED" : "DISABLED" }));
  const create = async (d: RuleDraft) => { if (await putRule(d.name, d)) select(d.name); };
  const save = async (d: RuleDraft) => { if (selected) await putRule(selected.name, d); };
  const toggle = async () => { if (selected) { const { name, state } = selected; await run(() => (state === "ENABLED" ? disableEventBridgeRule(name) : enableEventBridgeRule(name))); } };
  const fire = () => (selected ? run(() => fireEventBridgeRule(selected.name)) : Promise.resolve(null));
  const remove = async () => {
    if (!selected) return;
    const name = selected.name;
    if (await run(async () => { await deleteEventBridgeRule(name); return true; })) { selectedName = null; replaceHash("eventbridge"); }
  };
  const runTargetOp = async (fn: (name: string) => Promise<{ failedEntryCount: number; failedEntries: Array<{ errorMessage?: string }> }>, fallback: string) => {
    if (!selected) return false;
    const name = selected.name;
    return !!(await run(async () => {
      const res = await fn(name);
      if (res.failedEntryCount > 0) throw new Error(res.failedEntries[0]?.errorMessage ?? fallback);
      return true;
    }));
  };
  const addTarget = (target: { id: string; arn: string; input?: string; inputPath?: string }) => runTargetOp((n) => putEventBridgeTargets(n, [target]), "Failed to add target");
  const removeTarget = async (id: string) => { await runTargetOp((n) => removeEventBridgeTargets(n, [id]), "Failed to remove target"); };
</script>

<ResourceSection class="eventbridge" title="EventBridge" description="{rules.length} rule{rules.length === 1 ? '' : 's'} · {enabledCount} enabled · {targetCount} target{targetCount === 1 ? '' : 's'} · default bus" chipTitle={(r) => `${r.name} (${r.state} · ${r.scheduleExpression})`} slug="eventbridge" {sidebarCollapsed} {onToggleSidebar} showTagFilter={false} items={visible} totalCount={rules.length} empty={!rules.length && !creating} selectedId={creating ? null : (selected?.name ?? null)} getId={(r) => r.name} onSelect={(name) => select(name)} bind:query searchPlaceholder="Filter rules..." listLabel="Rule list" overviewLabel="Rules overview" switcherLabel="Rule switcher">
  {#snippet headerActions()}<RcButton variant={creating ? "default" : "primary"} small onclick={() => (creating = !creating)}><PlusIcon size={11} />New rule</RcButton>{/snippet}
  {#snippet emptyState()}
    <div class="flex flex-col items-center gap-2">
      <h2>No rules yet</h2>
      <p class="mb-2 max-w-[380px]">Rules run targets on a schedule, when an event matches a pattern, or when you fire them by hand.</p>
      <RcButton variant="primary" onclick={() => (creating = true)}><PlusIcon size={12} />Create your first rule</RcButton>
    </div>
  {/snippet}
  {#snippet toolbarStats()}
    <span class="toolbar-stat" title="{enabledCount} enabled rules"><span class="status-dot green"></span><span>{enabledCount} enabled</span></span>
    <span class="toolbar-stat" title="{targetCount} targets"><span class="status-dot blue"></span><span>{targetCount} targets</span></span>
  {/snippet}
  {#snippet chip(r)}
    <span class="chip-dot" style:background={r.state === "ENABLED" ? "var(--accent-green, #10b981)" : "var(--text-tertiary)"}></span>
    <span class="chip-name">{r.name}</span><span class="chip-badge">{r.targets?.length ?? 0} targets</span>
  {/snippet}
  {#snippet row(rule, isSelected)}
    <RcListRow mono title={rule.name} sub={describeSchedule(rule.scheduleExpression).label} selected={isSelected} onclick={() => select(rule.name)}>
      {#snippet trailing()}
        {#if rule.state !== "ENABLED"}<span class="text-[10px] px-1.5 py-px rounded-md bg-[var(--bg-element)] text-[var(--text-tertiary)]">off</span>
        {:else if failing(rule)}<span class="text-[10px] px-1.5 py-px rounded-md text-[var(--accent-red)] bg-[color-mix(in_srgb,var(--accent-red)_12%,transparent)]">failing</span>
        {:else if rule.targets?.length}<span class="font-mono text-[10.5px] text-[var(--text-tertiary)]" title="{rule.targets.length} targets">{rule.targets.length}</span>{/if}
      {/snippet}
    </RcListRow>
  {/snippet}
  {#snippet detail()}
    {#if creating}<RcPanel title="New rule" description="Choose a schedule or event pattern, then add targets."><RuleForm initial={blankDraft} creating submitLabel="Create rule" onsubmit={create} oncancel={() => (creating = false)} /></RcPanel>
    {:else if selected}{#key selected.name}<RuleDetail rule={selected} {functions} onsave={save} ontoggle={toggle} onfire={fire} ondelete={remove} onaddtarget={addTarget} onremovetarget={removeTarget} />{/key}{/if}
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
