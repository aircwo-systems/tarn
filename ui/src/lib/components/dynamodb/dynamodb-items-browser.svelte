<script lang="ts">
  import { onMount } from "svelte";
  import { PlayIcon, PlusIcon, ArrowClockwiseIcon, CaretDownIcon, CaretRightIcon, CopyIcon, CheckIcon, TrashIcon, WarningCircleIcon, KeyIcon } from "phosphor-svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import DynamoItemDrawer from "./dynamodb-item-drawer.svelte";
  import { scanDynamoTable, queryDynamoTable, getDynamoItem, deleteDynamoItem } from "#lib/api";
  import { attrTypeTag, collectColumnNames, extractItemKey, formatAttrPreview, itemKeySignature, marshalItem, marshalScalar, notifyDynamoMutation, unmarshalItem } from "#lib/dynamodb";
  import type { DynamoItem, DynamoKeySchemaItem, DynamoReadResponse, DynamoTableDetailResponse } from "#lib/types";

  let { detail, externalMutationTick = 0, onMutated = () => {} }: {
    detail: DynamoTableDetailResponse; externalMutationTick?: number; onMutated?: () => void;
  } = $props();

  type QueryOp = "=" | "begins_with" | "<" | "<=" | ">" | ">=" | "between";
  type ReadMode = "scan" | "query" | "get";
  type IndexTarget = { id: string; label: string; indexName?: string; keySchema: DynamoKeySchemaItem[] };

  const MODES: [ReadMode, string][] = [["scan", "Scan"], ["query", "Query"], ["get", "GetItem"]];
  const SK_OPS: QueryOp[] = ["=", "begins_with", "<", "<=", ">", ">=", "between"];
  const LIMITS = [25, 50, 100, 250];
  const DDB_KEYS = ["S", "N", "B", "BOOL", "NULL", "M", "L", "SS", "NS", "BS"];

  const table = $derived(detail.table);
  const indexTargets = $derived<IndexTarget[]>([
    { id: "__table__", label: `Table (${table.keySchema.map((k) => k.attributeName).join(", ")})`, keySchema: table.keySchema },
    ...(table.localSecondaryIndexes ?? []).map((i) => ({ id: `lsi:${i.indexName}`, label: `LSI: ${i.indexName} (${i.keySchema.map((k) => k.attributeName).join(", ")})`, indexName: i.indexName, keySchema: i.keySchema })),
    ...(table.globalSecondaryIndexes ?? []).map((i) => ({ id: `gsi:${i.indexName}`, label: `GSI: ${i.indexName} (${i.keySchema.map((k) => k.attributeName).join(", ")})`, indexName: i.indexName, keySchema: i.keySchema })),
  ]);

  let mode = $state<ReadMode>("scan"), selectedTargetId = $state("__table__"), pkValue = $state(""), skOp = $state<QueryOp>("=");
  let skValue = $state(""), skValue2 = $state(""), scanForward = $state(true), getPkValue = $state(""), getSkValue = $state("");
  let showAdvanced = $state(false), filterExpression = $state(""), projectionExpression = $state(""), exprNamesText = $state(""), exprValuesText = $state("");
  let pageLimit = $state(50), items = $state<DynamoItem[]>([]), totalScanned = $state(0), lastEvaluatedKey = $state<DynamoItem | undefined>(undefined);
  let pageKeys = $state<(DynamoItem | undefined)[]>([]), currentPageIndex = $state(0), loading = $state(false), error = $state(""), hasRun = $state(false);
  let drawerOpen = $state(false), editingItem = $state<DynamoItem | null>(null), copiedRowSig = $state<string | null>(null), armedDeleteSig = $state<string | null>(null);

  const activeTarget = $derived(indexTargets.find((t) => t.id === selectedTargetId) ?? indexTargets[0]);
  const keyOf = (schema: DynamoKeySchemaItem[] | undefined, type: "HASH" | "RANGE") => schema?.find((k) => k.keyType === type)?.attributeName ?? "";
  const targetHashKey = $derived(keyOf(activeTarget?.keySchema, "HASH")), targetRangeKey = $derived(keyOf(activeTarget?.keySchema, "RANGE"));
  const tableHashKey = $derived(keyOf(table.keySchema, "HASH")), tableRangeKey = $derived(keyOf(table.keySchema, "RANGE"));
  const columns = $derived(collectColumnNames(items, activeTarget?.keySchema ?? table.keySchema));
  const attrTypeOf = (name: string) => table.attributeDefinitions.find((a) => a.attributeName === name)?.attributeType ?? "S";

  function parseOptionalObject(raw: string, label: string): Record<string, unknown> | undefined {
    const trimmed = raw.trim();
    if (!trimmed) return undefined;
    const parsed: unknown = JSON.parse(trimmed);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) throw new Error(`${label} must be a JSON object`);
    return parsed as Record<string, unknown>;
  }

  function buildExtraExpressions() {
    const namesRaw = parseOptionalObject(exprNamesText, "ExpressionAttributeNames");
    const valuesRaw = parseOptionalObject(exprValuesText, "ExpressionAttributeValues");
    const names = namesRaw ? Object.fromEntries(Object.entries(namesRaw).map(([k, v]) => [k, String(v)])) : undefined;
    const looksTyped = valuesRaw && Object.values(valuesRaw).every((v) => v && typeof v === "object" && !Array.isArray(v) && DDB_KEYS.some((k) => k in v));
    const values = valuesRaw ? (looksTyped ? (valuesRaw as DynamoItem) : marshalItem(valuesRaw)) : undefined;
    return { filterExpression: filterExpression.trim() || undefined, projectionExpression: projectionExpression.trim() || undefined, expressionAttributeNames: names, expressionAttributeValues: values };
  }

  function applyPageResult(res: DynamoReadResponse, pageIdx: number) {
    items = res.items ?? []; totalScanned = res.scannedCount ?? items.length; lastEvaluatedKey = res.lastEvaluatedKey; currentPageIndex = pageIdx;
    if (pageIdx === 0) pageKeys = [undefined];
    hasRun = true;
  }

  async function runRead(startKey?: DynamoItem, pageIdx = 0) {
    loading = true; error = ""; armedDeleteSig = null;
    try {
      if (mode === "get") {
        if (!tableHashKey || !getPkValue.trim()) throw new Error(`Enter partition key "${tableHashKey}" to run GetItem`);
        const key: DynamoItem = { [tableHashKey]: marshalScalar(getPkValue, attrTypeOf(tableHashKey)) };
        if (tableRangeKey) {
          if (!getSkValue.trim()) throw new Error(`Enter sort key "${tableRangeKey}" to run GetItem`);
          key[tableRangeKey] = marshalScalar(getSkValue, attrTypeOf(tableRangeKey));
        }
        const res = await getDynamoItem(table.name, key);
        items = res.found && res.item ? [res.item] : []; totalScanned = 1; lastEvaluatedKey = undefined; pageKeys = []; currentPageIndex = 0; hasRun = true;
        return;
      }
      const extra = buildExtraExpressions();
      if (mode === "scan") { applyPageResult(await scanDynamoTable(table.name, { indexName: activeTarget?.indexName, limit: pageLimit, exclusiveStartKey: startKey, ...extra }), pageIdx); return; }
      if (!targetHashKey || !pkValue.trim()) throw new Error(`Enter partition key "${targetHashKey}" to run Query`);
      const names: Record<string, string> = { ...(extra.expressionAttributeNames ?? {}), "#pk": targetHashKey };
      const values: DynamoItem = { ...(extra.expressionAttributeValues ?? {}), ":pk": marshalScalar(pkValue, attrTypeOf(targetHashKey)) };
      let keyCond = "#pk = :pk";
      if (targetRangeKey && skValue.trim()) {
        names["#sk"] = targetRangeKey; values[":sk1"] = marshalScalar(skValue, attrTypeOf(targetRangeKey));
        if (skOp === "begins_with") keyCond += " AND begins_with(#sk, :sk1)";
        else if (skOp === "between") {
          if (!skValue2.trim()) throw new Error("Enter both bounds for BETWEEN sort key condition");
          values[":sk2"] = marshalScalar(skValue2, attrTypeOf(targetRangeKey));
          keyCond += " AND #sk BETWEEN :sk1 AND :sk2";
        } else keyCond += ` AND #sk ${skOp} :sk1`;
      }
      applyPageResult(await queryDynamoTable(table.name, { indexName: activeTarget?.indexName, keyConditionExpression: keyCond, filterExpression: extra.filterExpression, projectionExpression: extra.projectionExpression, expressionAttributeNames: names, expressionAttributeValues: values, limit: pageLimit, exclusiveStartKey: startKey, scanIndexForward: scanForward }), pageIdx);
    } catch (e) { error = e instanceof Error ? e.message : "Failed to read items"; }
    finally { loading = false; }
  }

  function nextPage() {
    if (!lastEvaluatedKey) return;
    const nextIdx = currentPageIndex + 1, updated = pageKeys.slice(0, nextIdx);
    updated[nextIdx] = lastEvaluatedKey; pageKeys = updated;
    void runRead(lastEvaluatedKey, nextIdx);
  }
  const prevPage = () => { if (currentPageIndex > 0) void runRead(pageKeys[currentPageIndex - 1], currentPageIndex - 1); };
  const openDrawer = (item: DynamoItem | null) => { editingItem = item; drawerOpen = true; };
  const canAutoRerun = () => mode === "scan" || (mode === "query" ? pkValue.trim() !== "" : getPkValue.trim() !== "" && (!tableRangeKey || getSkValue.trim() !== ""));

  async function copyRowJson(e: Event, item: DynamoItem, sig: string) {
    e.stopPropagation();
    try { await navigator.clipboard.writeText(JSON.stringify(unmarshalItem(item), null, 2)); copiedRowSig = sig; setTimeout(() => { if (copiedRowSig === sig) copiedRowSig = null; }, 1500); } catch {}
  }

  let lastObservedMutationTick = 0;
  $effect(() => { if (externalMutationTick > lastObservedMutationTick) { lastObservedMutationTick = externalMutationTick; if (canAutoRerun()) void runRead(pageKeys[currentPageIndex], currentPageIndex); } });

  async function quickDeleteRow(e: Event, item: DynamoItem, sig: string) {
    e.stopPropagation();
    if (armedDeleteSig !== sig) { armedDeleteSig = sig; return; }
    try {
      const key = extractItemKey(item, table.keySchema);
      if (Object.keys(key).length < table.keySchema.length) { armedDeleteSig = null; throw new Error("Cannot delete row because ProjectionExpression excluded primary key attributes"); }
      await deleteDynamoItem(table.name, key);
      armedDeleteSig = null; notifyDynamoMutation(table.name); onMutated();
      if (canAutoRerun()) await runRead(pageKeys[currentPageIndex], currentPageIndex);
    } catch (err) { error = err instanceof Error ? err.message : "Delete failed"; }
  }

  onMount(() => void runRead(undefined, 0));
</script>

<div class="browser">
  <RcPanel title="Read Items" description="Scan, query by partition/sort key or index, or fetch a single item by primary key." index={0}>
    {#snippet actions()}
      <div class="header-actions">
        <RcButton small onclick={() => openDrawer(null)}><PlusIcon size={12} /> Create item</RcButton>
        <RcButton small variant="primary" disabled={loading} onclick={() => runRead(undefined, 0)}><PlayIcon size={12} weight="fill" />{loading ? "Running..." : mode === "scan" ? "Run Scan" : mode === "query" ? "Run Query" : "Get Item"}</RcButton>
      </div>
    {/snippet}

    <div class="controls">
      <div class="mode-row">
        <div class="segmented" role="tablist" aria-label="Read mode">
          {#each MODES as [id, label] (id)}<button type="button" role="tab" aria-selected={mode === id} class:active={mode === id} onclick={() => { mode = id; error = ""; }}>{label}</button>{/each}
        </div>
        {#if mode !== "get"}
          <label class="inline-field"><span>Target</span><select bind:value={selectedTargetId}>{#each indexTargets as t (t.id)}<option value={t.id}>{t.label}</option>{/each}</select></label>
          <label class="inline-field"><span>Limit</span><select bind:value={pageLimit}>{#each LIMITS as n (n)}<option value={n}>{n}</option>{/each}</select></label>
        {/if}
      </div>

      {#if mode === "query"}
        <form class="query-grid" onsubmit={(e) => { e.preventDefault(); void runRead(undefined, 0); }}>
          <label class="field"><span>Partition Key: <code>{targetHashKey}</code> <small>({attrTypeOf(targetHashKey)})</small></span><input type="text" bind:value={pkValue} placeholder={`Enter ${targetHashKey} value`} spellcheck="false" /></label>
          {#if targetRangeKey}
            <div class="sk-group">
              <label class="field sk-op"><span>Sort Key: <code>{targetRangeKey}</code></span><select bind:value={skOp}>{#each SK_OPS as op (op)}<option value={op}>{op}</option>{/each}</select></label>
              <label class="field sk-val"><span>Value <small>({attrTypeOf(targetRangeKey)})</small></span><input type="text" bind:value={skValue} placeholder={`Optional ${targetRangeKey}`} spellcheck="false" /></label>
              {#if skOp === "between"}<label class="field sk-val"><span>And</span><input type="text" bind:value={skValue2} placeholder="Upper bound" spellcheck="false" /></label>{/if}
            </div>
          {/if}
          <label class="field sort-order"><span>Order</span><select bind:value={scanForward}><option value={true}>Ascending</option><option value={false}>Descending</option></select></label>
          <button type="submit" class="hidden-submit" aria-hidden="true">Run</button>
        </form>
      {:else if mode === "get"}
        <form class="query-grid" onsubmit={(e) => { e.preventDefault(); void runRead(undefined, 0); }}>
          <label class="field"><span>Partition Key: <code>{tableHashKey}</code> <small>({attrTypeOf(tableHashKey)})</small></span><input type="text" bind:value={getPkValue} placeholder={`Enter ${tableHashKey}`} spellcheck="false" /></label>
          {#if tableRangeKey}<label class="field"><span>Sort Key: <code>{tableRangeKey}</code> <small>({attrTypeOf(tableRangeKey)})</small></span><input type="text" bind:value={getSkValue} placeholder={`Enter ${tableRangeKey}`} spellcheck="false" /></label>{/if}
          <button type="submit" class="hidden-submit" aria-hidden="true">Get</button>
        </form>
      {/if}

      {#if mode !== "get"}
        <div class="advanced-wrap">
          <button type="button" class="advanced-toggle" onclick={() => (showAdvanced = !showAdvanced)}>{#if showAdvanced}<CaretDownIcon size={12} />{:else}<CaretRightIcon size={12} />{/if}Filter &amp; Projection Expressions</button>
          {#if showAdvanced}
            <div class="advanced-grid">
              <label class="field"><span>FilterExpression</span><input type="text" bind:value={filterExpression} placeholder="e.g. #status = :active" spellcheck="false" /></label>
              <label class="field"><span>ProjectionExpression</span><input type="text" bind:value={projectionExpression} placeholder="e.g. pk, sk, #status" spellcheck="false" /></label>
              <label class="field"><span>ExpressionAttributeNames (JSON)</span><textarea bind:value={exprNamesText} rows={2} placeholder='&#123;"#status": "status"&#125;' spellcheck="false"></textarea></label>
              <label class="field"><span>ExpressionAttributeValues (JSON)</span><textarea bind:value={exprValuesText} rows={2} placeholder='&#123;":active": "active"&#125;' spellcheck="false"></textarea></label>
            </div>
          {/if}
        </div>
      {/if}
    </div>
  </RcPanel>

  {#if error}<div class="error-banner" role="alert"><WarningCircleIcon size={14} /><span>{error}</span></div>{/if}

  <RcPanel title="Results" index={1}>
    {#snippet actions()}
      <div class="results-meta">
        {#if hasRun}
          <span class="meta-pill">{items.length} item{items.length === 1 ? "" : "s"}{#if totalScanned !== items.length} · {totalScanned} scanned{/if}</span>
          {#if currentPageIndex > 0 || lastEvaluatedKey}<span class="meta-pill">Page {currentPageIndex + 1}</span>{/if}
        {/if}
        <RcButton small variant="ghost" disabled={loading} onclick={() => runRead(pageKeys[currentPageIndex], currentPageIndex)}><ArrowClockwiseIcon size={12} /> Refresh</RcButton>
      </div>
    {/snippet}

    {#if items.length === 0}
      <div class="empty-results">
        <p>{loading ? "Loading items..." : "No items matched this query."}</p>
        {#if !loading}<RcButton small onclick={() => openDrawer(null)}><PlusIcon size={12} /> Create first item</RcButton>{/if}
      </div>
    {:else}
      <div class="table-scroll">
        <table class="items-table">
          <thead>
            <tr>
              {#each columns as col (col)}
                {@const keyRole = (activeTarget?.keySchema ?? table.keySchema).find((k) => k.attributeName === col)?.keyType}
                <th><span class="th-inner">{#if keyRole}<KeyIcon size={10} />{/if}<span>{col}</span>{#if keyRole}<span class="key-tag">{keyRole === "HASH" ? "PK" : "SK"}</span>{/if}</span></th>
              {/each}
              <th class="actions-col">Actions</th>
            </tr>
          </thead>
          <tbody>
            {#each items as item, idx (itemKeySignature(item, table.keySchema, idx))}
              {@const sig = itemKeySignature(item, table.keySchema, idx)}
              <tr onclick={() => openDrawer(item)} class="item-row">
                {#each columns as col (col)}
                  {@const av = item[col]}
                  <td>{#if av !== undefined}<div class="cell-val" title={formatAttrPreview(av)}><span class="type-badge">{attrTypeTag(av)}</span><span class="val-text">{formatAttrPreview(av)}</span></div>{:else}<span class="null-cell">--</span>{/if}</td>
                {/each}
                <td class="actions-col" onclick={(e) => e.stopPropagation()}>
                  <div class="row-actions">
                    <button type="button" class="mini-btn" title="Copy Document JSON" onclick={(e) => copyRowJson(e, item, sig)}>{#if copiedRowSig === sig}<CheckIcon size={12} />{:else}<CopyIcon size={12} />{/if}</button>
                    <button type="button" class="mini-btn danger" class:armed={armedDeleteSig === sig} title={armedDeleteSig === sig ? "Click again to delete" : "Delete item"} onclick={(e) => quickDeleteRow(e, item, sig)}><TrashIcon size={12} />{#if armedDeleteSig === sig}<span>Delete?</span>{/if}</button>
                  </div>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
      {#if currentPageIndex > 0 || lastEvaluatedKey}
        <div class="pager"><RcButton small disabled={loading || currentPageIndex === 0} onclick={prevPage}>Previous</RcButton><span class="pager-info">Page {currentPageIndex + 1}</span><RcButton small disabled={loading || !lastEvaluatedKey} onclick={nextPage}>Next page</RcButton></div>
      {/if}
    {/if}
  </RcPanel>
</div>

{#if drawerOpen}
  <DynamoItemDrawer tableName={table.name} keySchema={table.keySchema} attributeDefinitions={table.attributeDefinitions} initialItem={editingItem} onclose={() => (drawerOpen = false)} onmutated={() => { onMutated(); if (canAutoRerun()) void runRead(pageKeys[currentPageIndex], currentPageIndex); }} />
{/if}

<style>
  .browser, .controls { display: flex; flex-direction: column; gap: 14px; min-width: 0; }
  .controls { gap: 12px; }
  .header-actions, .results-meta, .mode-row { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .mode-row { gap: 12px; }
  .meta-pill, .pager-info, .null-cell { font: 11px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); }
  .meta-pill { padding: 2px 7px; border-radius: 5px; background: var(--bg-element); }
  .segmented { display: inline-flex; padding: 2px; border-radius: 7px; border: 1px solid var(--border-subtle); background: var(--bg-element); }
  .segmented button { padding: 4px 11px; border-radius: 5px; font-size: 11.5px; font-weight: 500; color: var(--text-secondary); }
  .segmented button.active { background: var(--bg-app); color: var(--text-primary); box-shadow: 0 1px 2px rgba(0, 0, 0, 0.08); }
  .inline-field { display: inline-flex; align-items: center; gap: 6px; font-size: 11px; color: var(--text-tertiary); }
  .inline-field select, .field input, .field select, .field textarea { border-radius: 6px; border: 1px solid var(--border-subtle); background: var(--bg-element); font: 11.5px var(--font-mono, ui-monospace, monospace); color: var(--text-primary); outline: none; }
  .inline-field select { height: 28px; padding: 0 8px; }
  .field input, .field select, .field textarea { padding: 6px 9px; }
  .field input:focus, .field select:focus, .field textarea:focus { border-color: var(--border-focus); }
  .query-grid, .sk-group { display: flex; flex-wrap: wrap; gap: 10px; align-items: flex-end; }
  .sk-group { gap: 8px; }
  .field { display: flex; flex-direction: column; gap: 4px; min-width: 170px; flex: 1 1 180px; }
  .field.sk-op { flex: 0 0 130px; min-width: 120px; }
  .field.sort-order { flex: 0 0 120px; min-width: 110px; }
  .field > span { font-size: 11px; color: var(--text-secondary); }
  .field code { font: 500 11px var(--font-mono, ui-monospace, monospace); color: var(--text-primary); }
  .field small { color: var(--text-tertiary); }
  .hidden-submit { display: none; }
  .advanced-wrap { border-top: 1px solid var(--border-subtle); padding-top: 8px; }
  .advanced-toggle { display: inline-flex; align-items: center; gap: 5px; font-size: 11px; font-weight: 500; color: var(--text-secondary); }
  .advanced-toggle:hover { color: var(--text-primary); }
  .advanced-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; margin-top: 10px; }
  @media (max-width: 720px) { .advanced-grid { grid-template-columns: 1fr; } }
  .error-banner { display: flex; align-items: center; gap: 8px; padding: 10px 12px; border-radius: 8px; border: 1px solid color-mix(in srgb, var(--accent-red) 35%, transparent); background: color-mix(in srgb, var(--accent-red) 10%, transparent); color: var(--accent-red); font-size: 12px; }
  .empty-results { display: flex; flex-direction: column; align-items: center; gap: 10px; padding: 36px 12px; text-align: center; color: var(--text-tertiary); font-size: 12px; }
  .table-scroll { width: 100%; overflow-x: auto; border: 1px solid var(--border-subtle); border-radius: 8px; }
  .items-table { width: 100%; border-collapse: collapse; font-size: 12px; }
  .items-table th { position: sticky; top: 0; text-align: left; padding: 8px 10px; background: var(--bg-element); border-bottom: 1px solid var(--border-subtle); font: 600 11px var(--font-mono, ui-monospace, monospace); color: var(--text-secondary); white-space: nowrap; }
  .th-inner { display: inline-flex; align-items: center; gap: 5px; }
  .key-tag { padding: 1px 4px; border-radius: 4px; font-size: 9.5px; background: color-mix(in srgb, var(--topology-dynamodb) 16%, transparent); color: var(--topology-dynamodb); }
  .items-table td { padding: 7px 10px; border-bottom: 1px solid var(--border-subtle); max-width: 260px; vertical-align: middle; }
  .item-row { cursor: pointer; transition: background 100ms ease; }
  .item-row:hover { background: var(--bg-element-hover); }
  .item-row:last-child td { border-bottom: 0; }
  .cell-val { display: flex; align-items: center; gap: 6px; min-width: 0; }
  .type-badge { flex: 0 0 auto; padding: 1px 4px; border-radius: 3px; background: var(--bg-element); border: 1px solid var(--border-subtle); font: 9px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); }
  .val-text { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font: 11.5px var(--font-mono, ui-monospace, monospace); color: var(--text-primary); }
  .actions-col { width: 1%; white-space: nowrap; text-align: right; }
  .row-actions { display: inline-flex; align-items: center; gap: 4px; }
  .mini-btn { display: inline-flex; align-items: center; gap: 4px; padding: 4px 6px; border-radius: 5px; color: var(--text-tertiary); font-size: 10.5px; }
  .mini-btn:hover { background: var(--bg-element); color: var(--text-primary); }
  .mini-btn.danger:hover { color: var(--accent-red); }
  .mini-btn.danger.armed { background: var(--accent-red); color: #fff; }
  .pager { display: flex; align-items: center; justify-content: flex-end; gap: 10px; padding-top: 12px; }
</style>
