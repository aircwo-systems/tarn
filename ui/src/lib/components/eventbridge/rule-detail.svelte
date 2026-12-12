<script lang="ts">
  import { ArrowUpRightIcon, CheckIcon, CopyIcon, PauseIcon, PlayIcon, TrashIcon } from "phosphor-svelte";
  import { fly } from "svelte/transition";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcKv from "#lib/components/rack/rc-kv.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import RcTonePill from "#lib/components/rack/rc-tone-pill.svelte";
  import RuleTimeline from "./rule-timeline.svelte";
  import RuleTargets from "./rule-targets.svelte";
  import RuleForm, { type RuleDraft } from "./rule-form.svelte";
  import { createCopier } from "#lib/clipboard.svelte";
  import { describeSchedule } from "#lib/eventbridge-schedule";
  import type { EventBridgeFireResult, EventBridgeRuleSummary, FunctionSummary } from "#lib/types";

  let { rule, functions, onsave, ontoggle, onfire, ondelete, onaddtarget, onremovetarget }: {
    rule: EventBridgeRuleSummary; functions: FunctionSummary[];
    onsave: (draft: RuleDraft) => Promise<void>; ontoggle: () => Promise<void>;
    onfire: () => Promise<EventBridgeFireResult | null>; ondelete: () => Promise<void>;
    onaddtarget: (target: { id: string; arn: string; input?: string; inputPath?: string }) => Promise<boolean>;
    onremovetarget: (id: string) => Promise<void>;
  } = $props();

  const copier = createCopier();
  const enabled = $derived(rule.state === "ENABLED");
  const schedule = $derived(describeSchedule(rule.scheduleExpression));
  const targetCount = $derived(rule.targets?.length ?? 0);
  let firing = $state(false), toggling = $state(false), lastFire = $state<EventBridgeFireResult | null>(null), confirmDelete = $state(false);

  async function fire() { firing = true; try { lastFire = await onfire(); } finally { firing = false; } }
  async function toggle() { toggling = true; try { await ontoggle(); } finally { toggling = false; } }

  const initial = $derived<RuleDraft>({ name: rule.name, scheduleExpression: rule.scheduleExpression, eventPattern: rule.eventPattern ?? "", description: rule.description ?? "", enabled });
</script>

<div class="detail rc-detail">
  <header class="rc-hero pb-2.5">
    <div class="identity">
      <div class="title-row"><h1 title={rule.name}>{rule.name}</h1><RcTonePill tone={enabled ? "green" : "neutral"}>{enabled ? "enabled" : "disabled"}</RcTonePill></div>
      <p class="subline"><span>{schedule.label}</span><i></i><code class="font-mono text-[11px] text-[var(--text-secondary)]">{rule.scheduleExpression || "event pattern"}</code><i></i><span>{targetCount} target{targetCount === 1 ? "" : "s"}</span></p>
    </div>
    <div class="hero-actions">
      <RcButton onclick={toggle} disabled={toggling}>{#if enabled}<PauseIcon size={12} />Pause{:else}<PlayIcon size={12} />Resume{/if}</RcButton>
      <RcButton variant="primary" onclick={fire} disabled={firing || !targetCount} title={!targetCount ? "Add a target first" : "Deliver an event to every target now"}><PlayIcon size={12} weight="fill" />{firing ? "Firing…" : "Fire now"}</RcButton>
    </div>
  </header>

  {#if lastFire}
    {@const ok = lastFire.failed === 0}
    <div class="fire-result" class:bad={!ok} in:fly={{ y: -4, duration: 200 }}>
      <span class="grid place-items-center w-[18px] h-[18px] font-bold" style:color="var(--tone)">{#if ok}<CheckIcon size={12} weight="bold" />{:else}!{/if}</span>
      <span>Fired {new Date(lastFire.firedAt).toLocaleTimeString([], { hour12: false })} — <strong class="text-[var(--text-primary)]">{lastFire.successful}/{lastFire.targets}</strong> targets succeeded{lastFire.failed ? `, ${lastFire.failed} failed` : ""}</span>
      {#if lastFire.traceId}<a class="inline-flex items-center gap-1 ml-auto hover:underline" style:color="var(--tone)" href="#xray?trace={encodeURIComponent(lastFire.traceId)}">Open trace<ArrowUpRightIcon size={10} /></a>{/if}
      <button type="button" class="w-5 h-5 rounded-md text-[var(--text-tertiary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-element-hover)] text-sm leading-none {lastFire.traceId ? '' : 'ml-auto'}" aria-label="Dismiss" onclick={() => (lastFire = null)}>×</button>
    </div>
  {/if}

  <RcPanel title="Schedule" index={0}><RuleTimeline {rule} /></RcPanel>
  <RcPanel title="Targets" description="What receives the event each time the rule fires." index={1}><RuleTargets {rule} {functions} onadd={onaddtarget} onremove={onremovetarget} /></RcPanel>
  <RcPanel title="Settings" index={2}>{#key JSON.stringify(initial)}<RuleForm {initial} submitLabel="Save changes" onsubmit={onsave} />{/key}</RcPanel>

  <RcPanel title="Details" index={3}>
    {#snippet actions()}<RcButton variant="ghost" small onclick={() => copier.copy(rule.arn, "arn")}>{#if copier.copied === "arn"}<CheckIcon size={11} />Copied{:else}<CopyIcon size={11} />ARN{/if}</RcButton>{/snippet}
    <RcKv items={[{ label: "Event bus", value: "default", mono: true }, { label: "Type", value: schedule.kind === "pattern" ? "Event pattern" : "Scheduled", mono: false }, { label: "ARN", value: rule.arn, mono: true, dim: true }]} />
    <div class="flex items-center justify-end gap-1.5 mt-3.5 text-[11.5px] text-[var(--text-secondary)]">
      {#if confirmDelete}
        <span class="mr-auto">Delete <code class="font-mono text-[11px]">{rule.name}</code> and its {targetCount} target{targetCount === 1 ? "" : "s"}?</span>
        <RcButton variant="ghost" small onclick={() => (confirmDelete = false)}>Keep</RcButton>
        <RcButton variant="danger" small onclick={ondelete}><TrashIcon size={11} />Delete</RcButton>
      {:else}
        <RcButton variant="ghost" small onclick={() => (confirmDelete = true)}><TrashIcon size={11} />Delete rule</RcButton>
      {/if}
    </div>
  </RcPanel>
</div>

<style>
  .fire-result { --tone: var(--accent-green); display: flex; align-items: center; gap: 10px; padding: 8px 12px; border-radius: 10px; font-size: 11.5px; color: var(--text-secondary); border: 1px solid color-mix(in srgb, var(--tone) 45%, transparent); background: color-mix(in srgb, var(--tone) 10%, transparent); }
  .fire-result.bad { --tone: var(--accent-red); }
</style>
