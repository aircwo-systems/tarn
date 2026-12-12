<script lang="ts">
  import { onMount } from "svelte";
  import { XIcon, CodeIcon, TrashIcon, FloppyDiskIcon, WarningCircleIcon, ArrowsLeftRightIcon } from "phosphor-svelte";
  import { putDynamoItem, updateDynamoItem, deleteDynamoItem } from "#lib/api";
  import { marshalItem, unmarshalItem, extractItemKey, notifyDynamoMutation } from "#lib/dynamodb";
  import type { DynamoAttributeDefinition, DynamoItem, DynamoKeySchemaItem } from "#lib/types";

  let { tableName, keySchema, attributeDefinitions, initialItem = null, onclose, onmutated }: {
    tableName: string; keySchema: DynamoKeySchemaItem[]; attributeDefinitions: DynamoAttributeDefinition[];
    initialItem?: DynamoItem | null; onclose: () => void; onmutated: () => void;
  } = $props();

  type EditorMode = "put" | "update";
  type JsonFormat = "document" | "dynamodb";
  const isCreate = $derived(initialItem === null);

  let mode = $state<EditorMode>("put"), format = $state<JsonFormat>("document");
  let payloadText = $state(""), conditionExpr = $state(""), updateExpr = $state("SET "), exprNamesText = $state("{}"), exprValuesText = $state("{}");
  let busy = $state(false), error = $state(""), confirmDelete = $state(false);

  onMount(() => {
    if (initialItem) payloadText = JSON.stringify(unmarshalItem(initialItem), null, 2);
    else {
      const seed = Object.fromEntries(keySchema.map((ks) => [ks.attributeName, attributeDefinitions.find((a) => a.attributeName === ks.attributeName)?.attributeType === "N" ? 0 : ""]));
      payloadText = JSON.stringify(seed, null, 2);
    }
  });

  function parseJsonObj(raw: string, msg = "JSON must be an object"): Record<string, unknown> {
    const parsed: unknown = JSON.parse(raw);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) throw new Error(msg);
    return parsed as Record<string, unknown>;
  }

  function convertFormat(raw: string, next: JsonFormat): string {
    if (!raw.trim()) return raw;
    const obj = parseJsonObj(raw);
    return JSON.stringify(next === "dynamodb" ? marshalItem(obj) : unmarshalItem(obj as DynamoItem), null, 2);
  }

  function switchFormat(next: JsonFormat) {
    if (next === format) return;
    error = "";
    try { payloadText = convertFormat(payloadText, next); exprValuesText = convertFormat(exprValuesText, next); format = next; }
    catch (e) { error = e instanceof Error ? e.message : "Failed to convert JSON format"; }
  }

  function formatCurrentJson() {
    error = "";
    try { payloadText = JSON.stringify(JSON.parse(payloadText), null, 2); }
    catch (e) { error = e instanceof Error ? e.message : "Invalid JSON"; }
  }

  async function runBusy(fn: () => Promise<unknown>, fallback: string) {
    busy = true; error = "";
    try { await fn(); notifyDynamoMutation(tableName); onmutated(); onclose(); }
    catch (e) { error = e instanceof Error ? e.message : fallback; }
    finally { busy = false; }
  }

  const handleSave = () => void runBusy(async () => {
    if (mode === "put") {
      const obj = parseJsonObj(payloadText, "Item payload must be a JSON object");
      await putDynamoItem(tableName, { item: format === "document" ? marshalItem(obj) : (obj as DynamoItem), conditionExpression: conditionExpr.trim() || undefined });
    } else {
      if (!initialItem) throw new Error("Cannot run UpdateItem on a new item");
      const expr = updateExpr.trim();
      if (!expr) throw new Error("Enter an UpdateExpression");
      const namesRaw = exprNamesText.trim() ? (JSON.parse(exprNamesText) as Record<string, string>) : undefined;
      const valuesRaw = exprValuesText.trim() ? (JSON.parse(exprValuesText) as Record<string, unknown>) : undefined;
      const exprValues = valuesRaw && typeof valuesRaw === "object" ? (format === "document" ? marshalItem(valuesRaw) : (valuesRaw as DynamoItem)) : undefined;
      await updateDynamoItem(tableName, {
        key: extractItemKey(initialItem, keySchema), updateExpression: expr, conditionExpression: conditionExpr.trim() || undefined,
        expressionAttributeNames: namesRaw && Object.keys(namesRaw).length ? namesRaw : undefined,
        expressionAttributeValues: exprValues && Object.keys(exprValues).length ? exprValues : undefined,
        returnValues: "ALL_NEW",
      });
    }
  }, "Save failed");

  function handleDelete() {
    if (!initialItem) return;
    if (!confirmDelete) { confirmDelete = true; return; }
    const item = initialItem;
    void runBusy(() => deleteDynamoItem(tableName, extractItemKey(item, keySchema), conditionExpr.trim() || undefined), "Delete failed");
  }
</script>

<svelte:window onkeydown={(e) => e.key === "Escape" && onclose()} />

<div class="overlay" onclick={onclose} role="presentation"></div>

<div class="drawer" role="dialog" aria-modal="true" aria-labelledby="ddb-drawer-title">
  <div class="drawer-head">
    <div class="head-title"><h2 id="ddb-drawer-title">{isCreate ? "Create Item" : "Inspect & Edit Item"}</h2><span class="table-pill">{tableName}</span></div>
    <button type="button" class="icon-btn" onclick={onclose} aria-label="Close item editor"><XIcon size={14} /></button>
  </div>

  <div class="drawer-body">
    <div class="toolbar">
      {#if !isCreate}
        <div class="segmented" role="tablist" aria-label="Save mode">
          {#each [["put", "Replace (PutItem)"], ["update", "UpdateExpression"]] as const as [id, label] (id)}
            <button type="button" role="tab" aria-selected={mode === id} class:active={mode === id} onclick={() => { mode = id; error = ""; }}>{label}</button>
          {/each}
        </div>
      {:else}
        <span class="hint">Primary keys: {keySchema.map((k) => `${k.attributeName} (${k.keyType})`).join(", ")}</span>
      {/if}
      <div class="toolbar-right">
        <div class="segmented" role="group" aria-label="JSON representation">
          <button type="button" class:active={format === "document"} onclick={() => switchFormat("document")} title="Plain JSON values">Document JSON</button>
          <button type="button" class:active={format === "dynamodb"} onclick={() => switchFormat("dynamodb")} title="Typed DynamoDB AttributeValues"><ArrowsLeftRightIcon size={11} />DynamoDB JSON</button>
        </div>
        {#if mode === "put"}<button type="button" class="tool-btn" onclick={formatCurrentJson}><CodeIcon size={12} /> Format</button>{/if}
      </div>
    </div>

    {#if mode === "put"}
      <div class="field"><label for="ddb-item-json" class="field-label">Item ({format === "document" ? "Document JSON" : "DynamoDB AttributeValue JSON"})</label><textarea id="ddb-item-json" bind:value={payloadText} rows={15} spellcheck="false" placeholder="&#123;&#125;"></textarea></div>
    {:else}
      <div class="field"><label for="ddb-update-expr" class="field-label">UpdateExpression</label><input id="ddb-update-expr" type="text" bind:value={updateExpr} placeholder="SET #status = :status, retries = retries + :one" spellcheck="false" /></div>
      <div class="two-col">
        <div class="field"><label for="ddb-expr-names" class="field-label">ExpressionAttributeNames (JSON)</label><textarea id="ddb-expr-names" bind:value={exprNamesText} rows={5} spellcheck="false" placeholder='&#123;"#status": "status"&#125;'></textarea></div>
        <div class="field"><label for="ddb-expr-values" class="field-label">ExpressionAttributeValues ({format === "document" ? "Document" : "DynamoDB"} JSON)</label><textarea id="ddb-expr-values" bind:value={exprValuesText} rows={5} spellcheck="false" placeholder='&#123;":status": "processed"&#125;'></textarea></div>
      </div>
    {/if}

    <div class="field"><label for="ddb-cond-expr" class="field-label">ConditionExpression <span class="dim">(optional)</span></label><input id="ddb-cond-expr" type="text" bind:value={conditionExpr} placeholder="e.g. attribute_not_exists(pk)" spellcheck="false" /></div>
    {#if error}<div class="error-box" role="alert"><WarningCircleIcon size={14} /><span>{error}</span></div>{/if}
  </div>

  <div class="drawer-foot">
    <div class="foot-left">
      {#if !isCreate}
        <button type="button" class="btn-danger" class:armed={confirmDelete} disabled={busy} onclick={handleDelete}><TrashIcon size={13} />{confirmDelete ? "Confirm delete" : "Delete item"}</button>
        {#if confirmDelete}<button type="button" class="btn-ghost" disabled={busy} onclick={() => (confirmDelete = false)}>Cancel</button>{/if}
      {/if}
    </div>
    <div class="foot-right">
      <button type="button" class="btn-ghost" disabled={busy} onclick={onclose}>Close</button>
      <button type="button" class="btn-primary" disabled={busy} onclick={handleSave}><FloppyDiskIcon size={13} />{busy ? "Saving..." : isCreate ? "Put Item" : mode === "put" ? "Save Item" : "Run UpdateItem"}</button>
    </div>
  </div>
</div>

<style>
  .overlay { position: fixed; inset: 0; background: rgba(0, 0, 0, 0.45); z-index: 80; backdrop-filter: blur(2px); }
  .drawer { position: fixed; top: 50%; left: 50%; transform: translate(-50%, -50%); width: min(760px, calc(100vw - 24px)); max-height: calc(100vh - 32px); display: flex; flex-direction: column; background: var(--bg-app); border: 1px solid var(--border-default); border-radius: 10px; box-shadow: 0 20px 60px rgba(0, 0, 0, 0.35); z-index: 81; overflow: hidden; }
  .drawer-head, .drawer-foot { display: flex; align-items: center; justify-content: space-between; gap: 10px; padding: 11px 16px; background: var(--bg-surface, var(--bg-app)); }
  .drawer-head { padding: 12px 16px; border-bottom: 1px solid var(--border-subtle); }
  .drawer-foot { border-top: 1px solid var(--border-subtle); }
  .head-title, .toolbar-right, .foot-left, .foot-right { display: flex; align-items: center; gap: 8px; min-width: 0; }
  .head-title { gap: 10px; }
  .toolbar-right { gap: 6px; }
  .head-title h2 { font-size: 13.5px; font-weight: 600; color: var(--text-primary); }
  .table-pill { padding: 2px 7px; border-radius: 5px; background: var(--bg-element); border: 1px solid var(--border-subtle); font: 11px var(--font-mono, ui-monospace, monospace); color: var(--text-secondary); }
  .icon-btn { display: inline-flex; align-items: center; justify-content: center; width: 26px; height: 26px; border-radius: 6px; color: var(--text-tertiary); }
  .icon-btn:hover { background: var(--bg-element-hover); color: var(--text-primary); }
  .drawer-body, .field { display: flex; flex-direction: column; gap: 5px; }
  .drawer-body { gap: 12px; padding: 14px 16px; overflow-y: auto; }
  .toolbar { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px; }
  .hint { font: 11px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); }
  .segmented { display: inline-flex; padding: 2px; border-radius: 7px; border: 1px solid var(--border-subtle); background: var(--bg-element); }
  .segmented button, .tool-btn { display: inline-flex; align-items: center; gap: 5px; padding: 4px 9px; border-radius: 5px; font-size: 11px; color: var(--text-secondary); }
  .segmented button.active { background: var(--bg-app); color: var(--text-primary); box-shadow: 0 1px 2px rgba(0, 0, 0, 0.08); }
  .tool-btn { border-radius: 6px; border: 1px solid var(--border-subtle); background: var(--bg-element); }
  .tool-btn:hover { color: var(--text-primary); border-color: var(--border-default); }
  .field-label { font-size: 11px; font-weight: 500; color: var(--text-secondary); }
  .dim { font-weight: 400; color: var(--text-tertiary); }
  textarea, input[type="text"] { width: 100%; padding: 8px 10px; border-radius: 7px; border: 1px solid var(--border-subtle); background: var(--bg-element); font: 12px/1.55 var(--font-mono, ui-monospace, monospace); color: var(--text-primary); outline: none; }
  textarea:focus, input[type="text"]:focus { border-color: var(--border-focus); }
  .two-col { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; }
  @media (max-width: 640px) { .two-col { grid-template-columns: 1fr; } }
  .error-box { display: flex; align-items: flex-start; gap: 8px; padding: 9px 11px; border-radius: 7px; border: 1px solid color-mix(in srgb, var(--accent-red) 35%, transparent); background: color-mix(in srgb, var(--accent-red) 10%, transparent); color: var(--accent-red); font-size: 11.5px; }
  .btn-ghost, .btn-primary, .btn-danger { display: inline-flex; align-items: center; gap: 6px; height: 30px; padding: 0 12px; border-radius: 6px; font-size: 11.5px; font-weight: 500; }
  .btn-ghost { border: 1px solid var(--border-subtle); color: var(--text-secondary); }
  .btn-ghost:hover { color: var(--text-primary); border-color: var(--border-default); }
  .btn-primary { background: var(--text-primary); color: var(--bg-app); }
  .btn-primary:hover:not(:disabled) { opacity: 0.9; }
  .btn-danger { border: 1px solid color-mix(in srgb, var(--accent-red) 35%, transparent); color: var(--accent-red); }
  .btn-danger.armed { background: var(--accent-red); color: #fff; border-color: var(--accent-red); }
  button:disabled { opacity: 0.55; cursor: not-allowed; }
</style>
