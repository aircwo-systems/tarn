<script lang="ts">
  import { onMount } from "svelte";
  import { ArrowsClockwiseIcon, CheckIcon, WarningCircleIcon } from "phosphor-svelte";
  import QueueDialog from "./queue-dialog.svelte";
  import { redriveQueueMessages } from "#lib/api";
  import type { QueueSummary, RedriveQueueResult } from "#lib/types";

  let { queue, allQueues = [], onclose, onredriven }: {
    queue: QueueSummary;
    allQueues?: QueueSummary[];
    onclose: () => void;
    onredriven: (moved: number) => void;
  } = $props();

  let sourceQueue = $state("");
  let targetQueue = $state("");
  let maxMessages = $state(100);
  let busy = $state(false);
  let error = $state("");
  let result = $state<RedriveQueueResult | null>(null);

  onMount(() => {
    sourceQueue = queue.dlqName || queue.name;
    targetQueue = queue.dlqName ? queue.name : "";
  });

  async function handleRedrive() {
    busy = true;
    error = "";
    result = null;
    try {
      const res = await redriveQueueMessages(sourceQueue, targetQueue.trim() || undefined, maxMessages > 0 ? maxMessages : undefined);
      result = res;
      onredriven(res.moved);
    } catch (err) {
      error = err instanceof Error ? err.message : "Failed to redrive messages";
    } finally {
      busy = false;
    }
  }
</script>

<QueueDialog title="Redrive DLQ Messages" titleId="redrive-title" pill={queue.name} width="34rem" accent="blue" {onclose}>
  <p class="description">Move messages from a dead-letter queue back to the primary processing queue.</p>

  <div class="field">
    <label for="source-queue" class="field-label">Source Queue (DLQ)</label>
    <input id="source-queue" type="text" bind:value={sourceQueue} placeholder="Queue to pull messages from" />
  </div>

  <div class="field">
    <label for="target-queue" class="field-label">Target Queue <span class="dim">(destination for reprocessed messages)</span></label>
    {#if allQueues.length > 0}
      <select id="target-queue" bind:value={targetQueue}>
        {#if !targetQueue}<option value="">Auto-infer source queue</option>{/if}
        {#each allQueues as q (q.name)}
          <option value={q.name}>{q.name} ({q.fifo ? "FIFO" : "Standard"})</option>
        {/each}
      </select>
    {:else}
      <input id="target-queue" type="text" bind:value={targetQueue} placeholder="Leave blank to auto-infer" />
    {/if}
  </div>

  <div class="field count-field">
    <label for="max-messages" class="field-label">Max Messages to Redrive <span class="dim">(0 for all available)</span></label>
    <input id="max-messages" type="number" min="0" max="10000" bind:value={maxMessages} />
  </div>

  {#if error}
    <div class="status-box err"><WarningCircleIcon size={14} /><span>{error}</span></div>
  {/if}

  {#if result}
    <div class="status-box ok">
      <CheckIcon size={14} />
      <div class="status-content">
        <p class="status-title">Redrive complete: {result.moved} {result.moved === 1 ? "message" : "messages"} moved!</p>
        <p class="status-detail">From <code>{result.sourceQueue}</code> → <code>{result.targetQueue}</code></p>
      </div>
    </div>
  {/if}

  {#snippet footer()}
    <button type="button" class="btn ghost" onclick={onclose}>{result ? "Done" : "Cancel"}</button>
    <button type="button" class="btn primary" onclick={handleRedrive} disabled={busy || !sourceQueue.trim()}>
      <ArrowsClockwiseIcon size={12} class={busy ? "animate-spin" : ""} />
      {busy ? "Redriving…" : "Start Redrive"}
    </button>
  {/snippet}
</QueueDialog>

<style>
  .count-field { max-width: 220px; }
</style>
