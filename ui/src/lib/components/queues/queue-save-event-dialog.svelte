<script lang="ts">
  import { onMount } from "svelte";
  import { FloppyDiskIcon, CheckIcon } from "phosphor-svelte";
  import QueueDialog from "./queue-dialog.svelte";
  import { saveTestEvent } from "#lib/saved-events";
  import { getAccountSettings } from "#lib/state.svelte";
  import type { FunctionSummary } from "#lib/types";

  let { messageBody, sourceQueue, functions = [], onclose, onsaved }: {
    messageBody: string;
    sourceQueue: string;
    functions?: FunctionSummary[];
    onclose: () => void;
    onsaved: () => void;
  } = $props();

  const accountSettings = getAccountSettings();
  let targetFunction = $state("");
  let eventName = $state("");
  let saved = $state(false);

  onMount(() => {
    targetFunction = functions[0]?.name ?? "";
    eventName = `SQS: ${sourceQueue} (${new Date().toLocaleTimeString()})`;
  });

  const canSave = $derived(targetFunction.trim().length > 0 && eventName.trim().length > 0);

  function handleSave() {
    if (!canSave) return;
    saveTestEvent(accountSettings.activeAccountId, targetFunction.trim(), {
      name: eventName.trim(),
      payload: messageBody,
      source: `sqs:${sourceQueue}`,
    });
    saved = true;
    setTimeout(() => {
      onsaved();
      onclose();
    }, 600);
  }
</script>

<QueueDialog title="Save as Lambda Test Event" titleId="save-event-title" pill={sourceQueue} width="32rem" {onclose}>
  <p class="description">Save this message payload as a reusable test fixture for one of your Lambda functions.</p>

  <div class="field">
    <label for="target-func" class="field-label">Target Lambda Function</label>
    {#if functions.length > 0}
      <select id="target-func" bind:value={targetFunction}>
        {#each functions as fn (fn.name)}
          <option value={fn.name}>{fn.name} ({fn.runtime})</option>
        {/each}
      </select>
    {:else}
      <input id="target-func" type="text" bind:value={targetFunction} placeholder="e.g. process-orders" />
    {/if}
  </div>

  <div class="field">
    <label for="event-name" class="field-label">Test Event Name</label>
    <input id="event-name" type="text" bind:value={eventName} placeholder="e.g. SQS sample event" />
  </div>

  <div class="field">
    <label for="preview-body" class="field-label">Payload Preview</label>
    <pre id="preview-body" class="payload-preview">{messageBody}</pre>
  </div>

  {#if saved}
    <div class="status-box ok saved-ok"><CheckIcon size={14} /><span>Saved to function test fixtures!</span></div>
  {/if}

  {#snippet footer()}
    <button type="button" class="btn ghost" onclick={onclose}>Cancel</button>
    <button type="button" class="btn primary" onclick={handleSave} disabled={!canSave || saved}>
      <FloppyDiskIcon size={12} />{saved ? "Saved" : "Save Test Event"}
    </button>
  {/snippet}
</QueueDialog>

<style>
  .payload-preview { max-height: 140px; overflow: auto; font-family: var(--font-mono, ui-monospace, monospace); font-size: 11px; line-height: 1.4; background: var(--bg-element); border: 1px solid var(--border-subtle); border-radius: 8px; padding: 8px 10px; color: var(--text-secondary); white-space: pre-wrap; word-break: break-all; }
  .saved-ok { align-items: center; font-weight: 500; }
</style>
