<script lang="ts">
  import { onMount } from "svelte";
  import { PaperPlaneTiltIcon, CodeIcon, CheckIcon, WarningCircleIcon } from "phosphor-svelte";
  import QueueDialog from "./queue-dialog.svelte";
  import { sendQueueMessage } from "#lib/api";
  import type { QueueSummary, SendQueueMessageResult } from "#lib/types";

  let { queue, initialBody = "", onclose, onsent }: {
    queue: QueueSummary;
    initialBody?: string;
    onclose: () => void;
    onsent: () => void;
  } = $props();

  const TEMPLATES = [
    ["task", "Task"],
    ["s3-event", "S3 Event"],
    ["empty-json", "Empty JSON"],
    ["plain-text", "Text"],
  ] as const;

  const taskPayload = () => JSON.stringify({ action: "process_task", timestamp: new Date().toISOString(), data: { id: "item-101", priority: "high" } }, null, 2);

  let body = $state("");
  let delaySeconds = $state(0);
  let messageGroupId = $state("");
  let messageDeduplicationId = $state("");
  let busy = $state(false);
  let error = $state("");
  let result = $state<SendQueueMessageResult | null>(null);
  let formatError = $state<string | null>(null);

  onMount(() => {
    body = initialBody.trim() || taskPayload();
    messageGroupId = queue.fifo ? "default-group" : "";
  });

  const canSend = $derived(!busy && body.trim().length > 0 && (!queue.fifo || messageGroupId.trim().length > 0));

  function formatJSON() {
    formatError = null;
    try {
      body = JSON.stringify(JSON.parse(body), null, 2);
    } catch (e) {
      formatError = e instanceof Error ? e.message : "Invalid JSON";
    }
  }

  function setTemplate(type: (typeof TEMPLATES)[number][0]) {
    formatError = null;
    if (type === "empty-json") body = "{\n  \n}";
    else if (type === "task") body = taskPayload();
    else if (type === "s3-event") {
      body = JSON.stringify({ Records: [{ eventVersion: "2.1", eventSource: "aws:s3", eventName: "ObjectCreated:Put", s3: { bucket: { name: "uploads" }, object: { key: "photos/sample.jpg", size: 1024 } } }] }, null, 2);
    } else body = "Hello from Tarn SQS sender!";
  }

  async function handleSend() {
    if (!canSend) return;
    busy = true;
    error = "";
    result = null;
    try {
      result = await sendQueueMessage(queue.name, {
        body,
        delaySeconds: !queue.fifo && delaySeconds > 0 ? delaySeconds : undefined,
        messageGroupId: queue.fifo ? messageGroupId.trim() : undefined,
        messageDeduplicationId: queue.fifo && messageDeduplicationId.trim() ? messageDeduplicationId.trim() : undefined,
      });
      onsent();
    } catch (err) {
      error = err instanceof Error ? err.message : "Failed to send message";
    } finally {
      busy = false;
    }
  }
</script>

<QueueDialog title="Send Message" titleId="dialog-title" pill={queue.name} width="38rem" maxHeight="88vh" {onclose}>
  {#snippet badge()}
    {#if queue.fifo}<span class="fifo-pill">FIFO</span>{/if}
  {/snippet}

  <div class="toolbar-row">
    <div class="template-btns">
      <span class="tool-label">Templates:</span>
      {#each TEMPLATES as [id, label] (id)}
        <button type="button" class="tool-btn" onclick={() => setTemplate(id)}>{label}</button>
      {/each}
    </div>
    <button type="button" class="tool-btn format-btn" onclick={formatJSON}><CodeIcon size={12} /> Format JSON</button>
  </div>

  {#if formatError}<p class="format-err">{formatError}</p>{/if}

  <div class="field">
    <label for="msg-body" class="field-label">Message Payload</label>
    <textarea id="msg-body" bind:value={body} rows={10} placeholder="Enter JSON or text payload..." spellcheck="false"></textarea>
  </div>

  {#if queue.fifo}
    <div class="row">
      <div class="field">
        <label for="msg-group-id" class="field-label">Message Group ID <span class="req">*</span></label>
        <input id="msg-group-id" type="text" bind:value={messageGroupId} placeholder="e.g. user-123" required />
      </div>
      <div class="field">
        <label for="msg-dedup-id" class="field-label">Message Deduplication ID <span class="dim">(optional)</span></label>
        <input id="msg-dedup-id" type="text" bind:value={messageDeduplicationId} placeholder="e.g. req-abc-123" />
      </div>
    </div>
  {:else}
    <div class="field delay-field">
      <label for="msg-delay" class="field-label">Delivery Delay <span class="dim">(seconds, 0-900)</span></label>
      <input id="msg-delay" type="number" min="0" max="900" bind:value={delaySeconds} />
    </div>
  {/if}

  {#if error}
    <div class="status-box err"><WarningCircleIcon size={14} /><span>{error}</span></div>
  {/if}

  {#if result}
    <div class="status-box ok">
      <CheckIcon size={14} />
      <div class="status-content">
        <p class="status-title">Message sent successfully!</p>
        <p class="status-detail">ID: <code>{result.messageId}</code></p>
      </div>
    </div>
  {/if}

  {#snippet footer()}
    <button type="button" class="btn ghost" onclick={onclose}>{result ? "Done" : "Cancel"}</button>
    <button type="button" class="btn primary" onclick={handleSend} disabled={!canSend}>
      <PaperPlaneTiltIcon size={12} weight="fill" />
      {busy ? "Sending…" : result ? "Send Another" : "Send Message"}
    </button>
  {/snippet}
</QueueDialog>

<style>
  .fifo-pill { font-size: 10px; font-weight: 600; text-transform: uppercase; color: var(--accent-amber, #f59e0b); background: color-mix(in srgb, var(--accent-amber, #f59e0b) 15%, transparent); padding: 1px 6px; border-radius: 4px; }
  .toolbar-row { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
  .template-btns { display: flex; align-items: center; gap: 4px; flex-wrap: wrap; }
  .tool-label { font-size: 11px; color: var(--text-tertiary); margin-right: 2px; }
  .tool-btn { display: inline-flex; align-items: center; gap: 4px; height: 22px; padding: 0 7px; border-radius: 6px; border: 1px solid var(--border-subtle); background: var(--bg-element); font-size: 11px; color: var(--text-secondary); transition: all 120ms ease; }
  .tool-btn:hover { color: var(--text-primary); border-color: var(--border-default); background: var(--bg-element-hover); }
  .format-btn { font-family: var(--font-mono, ui-monospace, monospace); }
  .format-err { font-size: 11px; color: var(--accent-red, #fb7185); }
  .row { display: flex; gap: 12px; }
  .row :global(.field) { flex: 1; }
  .delay-field { max-width: 200px; }
</style>
