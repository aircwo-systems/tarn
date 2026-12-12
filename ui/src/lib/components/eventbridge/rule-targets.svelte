<script lang="ts">
  import { ArrowUpRightIcon, CaretRightIcon, PencilSimpleIcon, PlusIcon, XIcon } from "phosphor-svelte";
  import { slide } from "svelte/transition";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import TargetSettings from "./target-settings.svelte";
  import { functionNameFromArn, targetService } from "#lib/eventbridge-schedule";
  import { timeAgo } from "#lib/utils";
  import type { EventBridgeRuleSummary, EventBridgeTargetSummary, FunctionSummary } from "#lib/types";

  let { rule, functions, onadd, onremove }: {
    rule: EventBridgeRuleSummary; functions: FunctionSummary[];
    onadd: (target: { id: string; arn: string; input?: string; inputPath?: string }) => Promise<boolean>;
    onremove: (id: string) => Promise<void>;
  } = $props();

  const targets = $derived(rule.targets ?? []);
  const candidates = $derived(functions.filter((fn) => !targets.some((t) => functionNameFromArn(t.arn) === fn.name)));
  let adding = $state(false), busy = $state(false), removing = $state<string | null>(null);
  let fnName = $state(""), input = $state(""), inputPath = $state(""), expanded = $state<string | null>(null), editing = $state<string | null>(null);

  const nextId = () => { let n = targets.length + 1; while (targets.some((t) => t.id === `t${n}`)) n++; return `t${n}`; };
  const editable = (t: EventBridgeTargetSummary) => !!functionNameFromArn(t.arn) && !t.inputTemplate && !t.inputPathsMap && !t.taskDefinition;
  const prettyJson = (raw: string) => { try { return JSON.stringify(JSON.parse(raw), null, 2); } catch { return raw; } };
  const resultTone = (r?: string): "ok" | "err" | undefined => (!r ? undefined : /error|fail/i.test(r) ? "err" : "ok");

  function open() { fnName = candidates[0]?.name ?? functions[0]?.name ?? ""; input = ""; inputPath = ""; editing = null; adding = true; }
  function edit(t: EventBridgeTargetSummary) { fnName = functionNameFromArn(t.arn) ?? ""; input = t.input ? prettyJson(t.input) : ""; inputPath = t.inputPath ?? ""; editing = t.id; adding = true; }

  const inputError = $derived.by(() => { if (!input.trim()) return ""; try { JSON.parse(input); return ""; } catch { return "Not valid JSON"; } });

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (!fnName || inputError) return;
    busy = true;
    const ok = await onadd({ id: editing ?? nextId(), arn: functions.find((f) => f.name === fnName)?.arn ?? fnName, input: input.trim() || undefined, inputPath: inputPath.trim() || undefined });
    busy = false;
    if (ok) adding = false;
  }
  async function remove(id: string) { removing = id; await onremove(id); removing = null; }
  const fld = "w-full px-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-stage)] font-mono text-[12px] text-[var(--text-primary)] outline-none focus:border-[var(--border-focus)]";
</script>

<div class="flex flex-col gap-1.5">
  {#if !targets.length && !adding}
    <div class="flex items-center justify-between gap-3 py-1">
      <p class="rc-empty">Nothing runs when this rule fires.</p>
      <RcButton variant="primary" small onclick={open} disabled={!functions.length}><PlusIcon size={11} />Add a function</RcButton>
    </div>
  {:else}
    <ul class="flex flex-col gap-0.5">
      {#each targets as t (t.id)}
        {@const fn = functionNameFromArn(t.arn)}
        {@const tone = resultTone(t.lastResult)}
        {@const isOpen = expanded === t.id}
        <li class:err={tone === "err"} class:open={isOpen} transition:slide={{ duration: 180 }}>
          <div class="flex items-center gap-2.5 py-[7px] pr-2.5 pl-1">
            <button type="button" class="expand" aria-expanded={isOpen} aria-label="{isOpen ? 'Hide' : 'Show'} settings for {t.id}" onclick={() => (expanded = isOpen ? null : t.id)}><CaretRightIcon size={10} weight="bold" /></button>
            <span class="shrink-0 min-w-[44px] text-[10px] tracking-wider uppercase text-[var(--text-tertiary)]">{targetService(t.arn)}</span>
            <span class="flex flex-col min-w-0 flex-1">
              {#if fn}<a class="name" href="#functions?fn={encodeURIComponent(fn)}">{fn}<ArrowUpRightIcon size={10} /></a>
              {:else}<span class="name" title={t.arn}>{t.arn}</span>{/if}
              <span class="flex gap-1 text-[10.5px] text-[var(--text-tertiary)] overflow-hidden whitespace-nowrap">
                <span class="font-mono">{t.id}</span>
                {#if t.lastInvokedAt}<span>· {timeAgo(t.lastInvokedAt)}</span>{/if}
                {#if t.lastResult}<span class:text-[var(--accent-red)]={tone === "err"}>· {t.lastResult}</span>{/if}
              </span>
            </span>
            <button type="button" class="remove" title="Remove target {t.id}" aria-label="Remove target {t.id}" disabled={removing === t.id} onclick={() => remove(t.id)}><XIcon size={12} /></button>
          </div>
          {#if isOpen}
            <div class="pt-1 pr-3 pb-3 pl-8" transition:slide={{ duration: 200 }}>
              <TargetSettings target={t} />
              {#if editable(t)}<div class="flex justify-end mt-2.5"><RcButton small onclick={() => edit(t)}><PencilSimpleIcon size={11} />Edit input</RcButton></div>{/if}
            </div>
          {/if}
        </li>
      {/each}
    </ul>

    {#if adding}
      <form class="flex flex-col gap-2.5 mt-1.5 p-3 rounded-[10px] bg-[var(--bg-app)]" onsubmit={submit} transition:slide={{ duration: 200 }}>
        <label class="flex flex-col gap-1"><span class="text-[11px] text-[var(--text-secondary)]">Function</span>
          <select class="{fld} h-[30px]" bind:value={fnName}>
            {#if editing && !candidates.some((f) => f.name === fnName)}<option value={fnName}>{fnName}</option>{/if}
            {#each candidates as fn (fn.name)}<option value={fn.name}>{fn.name}</option>{/each}
            {#if candidates.length < functions.length}
              <optgroup label="Already targeted">{#each functions.filter((f) => !candidates.includes(f) && !(editing && f.name === fnName)) as fn (fn.name)}<option value={fn.name}>{fn.name}</option>{/each}</optgroup>
            {/if}
          </select>
        </label>
        <label class="flex flex-col gap-1"><span class="text-[11px] text-[var(--text-secondary)]">Input <em class="not-italic text-[var(--text-tertiary)] ml-1">optional constant JSON</em></span>
          <textarea class="{fld} py-1.5 resize-y" rows="3" bind:value={input} spellcheck="false" placeholder={'{"source": "schedule"}'} class:border-[var(--accent-red)]={!!inputError}></textarea>
          {#if inputError}<small class="text-[10.5px] text-[var(--accent-red)]">{inputError}</small>{/if}
        </label>
        <label class="flex flex-col gap-1"><span class="text-[11px] text-[var(--text-secondary)]">InputPath <em class="not-italic text-[var(--text-tertiary)] ml-1">optional</em></span><input class="{fld} h-[30px]" bind:value={inputPath} spellcheck="false" placeholder="$.detail" /></label>
        <div class="flex justify-end gap-1.5">
          <RcButton variant="ghost" small onclick={() => (adding = false)}>Cancel</RcButton>
          <RcButton variant="primary" small type="submit" disabled={busy || !fnName || !!inputError}>{busy ? "Saving…" : editing ? `Save ${editing}` : "Add target"}</RcButton>
        </div>
      </form>
    {:else}
      <button type="button" class="flex items-center gap-1.5 h-[30px] px-2.5 rounded-lg text-[11.5px] text-[var(--text-tertiary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-element-hover)] disabled:opacity-50" onclick={open} disabled={!functions.length}><PlusIcon size={11} />Add target</button>
    {/if}
  {/if}
</div>

<style>
  li { border-radius: 8px; }
  li:hover:not(.open) { background: var(--bg-element-hover); }
  li.open { background: var(--bg-element); }
  li.err { background: color-mix(in srgb, var(--accent-red) 5%, transparent); }
  .expand { display: grid; place-items: center; width: 18px; height: 18px; border-radius: 6px; flex-shrink: 0; color: var(--text-tertiary); transition: transform 200ms var(--ease-snappy); }
  .open .expand { transform: rotate(90deg); color: var(--text-primary); }
  .name { display: inline-flex; align-items: center; gap: 4px; min-width: 0; max-width: 100%; font: 12px var(--font-mono, ui-monospace, monospace); color: var(--text-primary); text-decoration: none; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  a.name :global(svg) { color: var(--text-tertiary); opacity: 0; }
  a.name:hover :global(svg) { opacity: 1; }
  .remove { display: grid; place-items: center; width: 24px; height: 24px; border-radius: 8px; flex-shrink: 0; color: var(--text-tertiary); opacity: 0; }
  li:hover .remove, .remove:focus-visible { opacity: 1; }
  .remove:hover { color: var(--accent-red); background: color-mix(in srgb, var(--accent-red) 10%, transparent); }
</style>
