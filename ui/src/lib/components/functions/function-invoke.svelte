<script lang="ts">
  import { PlayIcon, FloppyDiskIcon, TrashIcon, CodeIcon, CheckIcon, CopyIcon, PathIcon, ListBulletsIcon, WarningCircleIcon } from "phosphor-svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcTonePill from "#lib/components/rack/rc-tone-pill.svelte";
  import FormattedMessageViewer from "#lib/components/common/formatted-message-viewer.svelte";
  import { createCopier } from "#lib/clipboard.svelte";
  import { invokeFunction } from "#lib/api";
  import { loadSavedEvents, saveTestEvent, deleteSavedEvent } from "#lib/saved-events";
  import { getAccountSettings } from "#lib/state.svelte";
  import type { InvokeFunctionResult, SavedTestEvent } from "#lib/types";

  let { functionName, examples = [], onTraceOpen, onLogsOpen }: {
    functionName: string; examples?: Array<{ label: string; body: string }>;
    onTraceOpen?: (traceId: string) => void; onLogsOpen?: (group: string, stream?: string) => void;
  } = $props();

  const accountSettings = getAccountSettings(), copier = createCopier();
  let payload = $state("{}"), invocationType = $state<"RequestResponse" | "Event">("RequestResponse"), selectedTemplate = $state("custom");
  let loading = $state(false), error = $state<string | null>(null), result = $state<InvokeFunctionResult | null>(null);
  let savedEvents = $state<SavedTestEvent[]>([]), isSavingEvent = $state(false), newEventName = $state("");

  const reloadSaved = () => { savedEvents = loadSavedEvents(accountSettings.activeAccountId, functionName); };

  $effect(() => {
    void functionName; void accountSettings.activeAccountId;
    reloadSaved();
    if (examples.length && selectedTemplate === "custom") { selectedTemplate = "ex:0"; payload = examples[0].body; }
  });

  function onTemplateChange(e: Event) {
    const val = (e.target as HTMLSelectElement).value;
    selectedTemplate = val;
    if (val.startsWith("ex:")) { const ex = examples[parseInt(val.slice(3), 10)]; if (ex) payload = ex.body; }
    else if (val.startsWith("saved:")) { const ev = savedEvents.find((s) => s.id === val.slice(6)); if (ev) payload = ev.payload; }
  }

  function formatJSON() {
    try { payload = JSON.stringify(JSON.parse(payload), null, 2); error = null; }
    catch (err) { error = `Invalid JSON: ${err instanceof Error ? err.message : String(err)}`; }
  }

  function handleSaveEvent() {
    if (!newEventName.trim()) return;
    saveTestEvent(accountSettings.activeAccountId, functionName, { name: newEventName.trim(), payload });
    newEventName = ""; isSavingEvent = false; reloadSaved();
  }

  function handleDeleteSavedEvent() {
    if (!selectedTemplate.startsWith("saved:")) return;
    deleteSavedEvent(accountSettings.activeAccountId, functionName, selectedTemplate.slice(6));
    selectedTemplate = "custom"; reloadSaved();
  }

  async function handleInvoke() {
    loading = true; error = null; result = null;
    try { result = await invokeFunction(functionName, { payload, invocationType }); }
    catch (err) { error = err instanceof Error ? err.message : "Invocation failed"; }
    finally { loading = false; }
  }

  const formattedResult = $derived.by(() => {
    if (!result?.payload) return null;
    try { return JSON.stringify(JSON.parse(result.payload), null, 2); } catch { return result.payload; }
  });
</script>

<RcPanel title="Test & Invoke" description="Execute this function directly with a custom or saved event payload." index={1}>
  <div class="flex flex-col gap-2.5 py-0.5">
    <div class="flex items-center justify-between gap-2 flex-wrap">
      <div class="flex items-center gap-1.5">
        <label class="text-[11px] text-[var(--text-tertiary)]" for="template-select">Event:</label>
        <select id="template-select" class="h-[26px] px-2 text-[11px] bg-[var(--bg-element)] text-[var(--text-primary)] border border-[var(--border-subtle)] rounded-md outline-none max-w-[200px]" value={selectedTemplate} onchange={onTemplateChange}>
          <option value="custom">Custom Payload</option>
          {#if examples.length}<optgroup label="Declared route inputs">{#each examples as ex, i (ex.label)}<option value="ex:{i}">{ex.label}</option>{/each}</optgroup>{/if}
          {#if savedEvents.length}<optgroup label="Saved test events">{#each savedEvents as ev (ev.id)}<option value="saved:{ev.id}">{ev.name}</option>{/each}</optgroup>{/if}
        </select>
        {#if selectedTemplate.startsWith("saved:")}<RcButton small variant="ghost" title="Delete saved event" onclick={handleDeleteSavedEvent}><TrashIcon size={13} /></RcButton>{/if}
        <RcButton small variant="ghost" onclick={formatJSON} title="Format JSON payload"><CodeIcon size={12} /> Format</RcButton>
        {#if !isSavingEvent}<RcButton small variant="ghost" onclick={() => (isSavingEvent = true)} title="Save current payload as reusable test event"><FloppyDiskIcon size={12} /> Save as...</RcButton>{/if}
      </div>

      <div class="flex items-center gap-1.5">
        <div class="inline-flex border border-[var(--border-subtle)] rounded-[7px] p-px bg-[var(--bg-element)]">
          {#each [["RequestResponse", "Sync (RequestResponse)"], ["Event", "Async (Event)"]] as const as [val, label] (val)}
            <button type="button" class="h-6 px-2 text-[10.5px] rounded-[5px] cursor-pointer" class:bg-[var(--bg-element-hover)]={invocationType === val} class:text-[var(--text-primary)]={invocationType === val} class:font-medium={invocationType === val} class:text-[var(--text-tertiary)]={invocationType !== val} onclick={() => (invocationType = val)}>{label}</button>
          {/each}
        </div>
        <RcButton variant="primary" disabled={loading} onclick={handleInvoke} title="Execute function">
          {#if loading}<span class="inline-block w-2.5 h-2.5 border-2 border-current border-r-transparent rounded-full animate-spin"></span>Invoking...{:else}<PlayIcon size={12} weight="fill" />Invoke{/if}
        </RcButton>
      </div>
    </div>

    {#if isSavingEvent}
      <div class="flex items-center gap-2 px-2.5 py-1.5 bg-[var(--bg-element)] border border-[var(--border-subtle)] rounded-md text-[11.5px]">
        <label for="event-name-input">Event name:</label>
        <input id="event-name-input" class="flex-1 h-6 px-2 text-[11px] bg-[var(--bg-app)] text-[var(--text-primary)] border border-[var(--border-subtle)] rounded outline-none" type="text" placeholder="e.g. Standard Order, Invalid Auth..." bind:value={newEventName} onkeydown={(e) => { if (e.key === "Enter") handleSaveEvent(); if (e.key === "Escape") isSavingEvent = false; }} />
        <RcButton small variant="primary" disabled={!newEventName.trim()} onclick={handleSaveEvent}>Save</RcButton>
        <RcButton small variant="ghost" onclick={() => (isSavingEvent = false)}>Cancel</RcButton>
      </div>
    {/if}

    <div class="border border-[var(--border-subtle)] rounded-lg overflow-hidden bg-[var(--bg-app)] focus-within:border-[var(--border-focus)]">
      <textarea class="w-full min-h-[110px] max-h-[320px] p-2.5 font-mono text-[11.5px] leading-normal bg-transparent text-[var(--text-primary)] border-0 outline-none resize-y" spellcheck="false" rows="6" bind:value={payload} placeholder="Enter JSON payload..."></textarea>
    </div>

    {#if error}<div class="flex items-center gap-1.5 px-2.5 py-2 bg-[color-mix(in_srgb,var(--accent-red)_12%,transparent)] border border-[color-mix(in_srgb,var(--accent-red)_35%,transparent)] text-[var(--accent-red)] rounded-md text-[11.5px]"><WarningCircleIcon size={14} /><span>{error}</span></div>{/if}

    {#if result}
      <div class="mt-1 px-3 py-2.5 rounded-lg border bg-[var(--bg-element)] flex flex-col gap-2" class:border-[color-mix(in_srgb,var(--accent-red)_35%,transparent)]={result.statusCode >= 400 || !!result.functionError} class:border-[var(--border-subtle)]={result.statusCode < 400 && !result.functionError}>
        <div class="flex items-center justify-between flex-wrap gap-2">
          <div class="flex items-center gap-1.5">
            <RcTonePill tone={result.statusCode >= 400 || result.functionError ? "red" : "green"}>{result.statusCode} {result.functionError ? "Error" : result.statusCode === 202 ? "Accepted (Async)" : "OK"}</RcTonePill>
            <span class="text-[10.5px] text-[var(--text-secondary)] px-1.5 py-0.5 bg-[var(--bg-element-hover)] rounded">{result.durationMs}ms</span>
            {#if result.requestId}<span class="font-mono text-[10.5px] text-[var(--text-secondary)] px-1.5 py-0.5 bg-[var(--bg-element-hover)] rounded" title="Request ID">id: {result.requestId.slice(0, 8)}...</span>{/if}
          </div>
          <div class="flex items-center gap-1">
            {#if result.traceId}<RcButton small variant="ghost" onclick={() => onTraceOpen?.(result!.traceId!)} title="Inspect execution trace in Traces tab"><PathIcon size={12} /> Trace</RcButton>{/if}
            {#if result.logGroup}<RcButton small variant="ghost" onclick={() => onLogsOpen?.(result!.logGroup!, result!.logStream)} title="Jump to logs for this execution"><ListBulletsIcon size={12} /> Logs</RcButton>{/if}
            {#if result.payload}<RcButton small variant="ghost" onclick={() => copier.copy(result!.payload, "resp")} title="Copy response body">{#if copier.copied === "resp"}<CheckIcon size={12} /> Copied{:else}<CopyIcon size={12} /> Copy{/if}</RcButton>{/if}
          </div>
        </div>
        {#if result.functionError}<div class="font-mono text-[11.5px] text-[var(--accent-red)] px-2 py-1.5 bg-[color-mix(in_srgb,var(--accent-red)_10%,transparent)] rounded"><strong>Function Error:</strong> {result.functionError}</div>{/if}
        {#if result.payload}<div class="border border-[var(--border-subtle)] rounded-md overflow-hidden"><FormattedMessageViewer raw={result.payload} formatted={formattedResult} formattedLabel="Response JSON" /></div>{/if}
        {#if result.logs}<details class="mt-1 text-[11px] text-[var(--text-secondary)]"><summary class="cursor-pointer select-none py-0.5 hover:text-[var(--text-primary)]">Execution log tail</summary><pre class="rc-code mt-1.5 max-h-[160px] text-[10.5px]">{result.logs}</pre></details>{/if}
      </div>
    {/if}
  </div>
</RcPanel>
