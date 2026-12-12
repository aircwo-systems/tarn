<script lang="ts">
  import { onDestroy, onMount } from "svelte";
  import { XIcon, TrashIcon, FloppyDiskIcon, WarningCircleIcon, PlusIcon, CopyIcon, CheckIcon, CodeIcon, MagnifyingGlassIcon } from "phosphor-svelte";
  import { getRedisKey, setRedisKey, mutateRedisKey, deleteRedisKeys } from "#lib/api";
  import { formatRedisTTL, notifyRedisMutation, tryPrettyJson } from "#lib/redis";
  import { formatBytes } from "#lib/utils";
  import type { RedisAuthOptions, RedisHashEntry, RedisKeyDetail, RedisMutateKeyRequest, RedisSetKeyRequest, RedisStreamEntry, RedisZSetMember } from "#lib/types";

  let { targetId, auth, initialKey = null, onclose, onmutated }: {
    targetId: string; auth: RedisAuthOptions; initialKey?: string | null; onclose: () => void; onmutated: () => void;
  } = $props();

  const PAGE_SIZE = 50;
  const TYPES: RedisSetKeyRequest["type"][] = ["string", "hash", "list", "set", "zset", "stream"];
  const isCreate = $derived(initialKey === null);
  type KeyType = RedisSetKeyRequest["type"];

  let loading = $state(false), loadingMore = $state(false), busy = $state(false);
  let error = $state(""), statusNotice = $state(""), confirmDelete = $state(false), copied = $state(false);
  let detail = $state<RedisKeyDetail | null>(null);
  let keyName = $state(""), keyType = $state<KeyType>("string"), ttlInput = $state(""), stringValue = $state("");
  let hashRows = $state<RedisHashEntry[]>([{ field: "", value: "" }]);
  let listRows = $state<string[]>([""]), setRows = $state<string[]>([""]);
  let zsetRows = $state<RedisZSetMember[]>([{ member: "", score: 0 }]);
  let streamEntries = $state<RedisStreamEntry[]>([]);
  let rowFilter = $state(""), serverMatch = $state(""), nextCursor = $state(""), nextOffset = $state(0), hasMore = $state(false), totalLength = $state(0);
  let addField = $state(""), addValue = $state(""), addScore = $state(0), streamId = $state("*");
  let streamRows = $state<RedisHashEntry[]>([{ field: "", value: "" }]);

  let controller: AbortController | null = null;
  let copyTimer: ReturnType<typeof setTimeout> | undefined;
  let noticeTimer: ReturnType<typeof setTimeout> | undefined;

  const isCollection = $derived(keyType !== "string");
  const supportsServerMatch = $derived(keyType === "hash" || keyType === "set" || keyType === "zset");
  const isTruncatedString = $derived(!isCreate && keyType === "string" && !!detail?.truncated);
  const needle = $derived(rowFilter.trim().toLowerCase());

  const visibleHashRows = $derived(!needle ? hashRows : hashRows.filter((r) => r.field.toLowerCase().includes(needle) || r.value.toLowerCase().includes(needle)));
  const visibleListRows = $derived(listRows.map((value, index) => ({ index, value })).filter((r) => !needle || r.value.toLowerCase().includes(needle) || String(r.index) === needle));
  const visibleSetRows = $derived(!needle ? setRows : setRows.filter((m) => m.toLowerCase().includes(needle)));
  const visibleZSetRows = $derived(!needle ? zsetRows : zsetRows.filter((m) => m.member.toLowerCase().includes(needle) || String(m.score).includes(needle)));
  const visibleStreamEntries = $derived(!needle ? streamEntries : streamEntries.filter((e) => e.id.toLowerCase().includes(needle) || JSON.stringify(e.fields).toLowerCase().includes(needle)));
  const loadedCount = $derived({ string: 0, hash: hashRows.length, list: listRows.length, set: setRows.length, zset: zsetRows.length, stream: streamEntries.length }[keyType]);

  const mergeUnique = <T,>(cur: T[], inc: T[], keyOf: (item: T) => string, append: boolean): T[] => {
    if (!append) return inc;
    const seen = new Set(cur.map(keyOf));
    return [...cur, ...inc.filter((x) => !seen.has(keyOf(x)))];
  };
  const collectStreamFields = () => Object.fromEntries(streamRows.filter((r) => r.field.trim()).map((r) => [r.field.trim(), r.value]));
  const flashNotice = (msg: string) => { statusNotice = msg; clearTimeout(noticeTimer); noticeTimer = setTimeout(() => (statusNotice = ""), 1800); };

  async function loadPage(key: string, opts: { append?: boolean; match?: string } = {}) {
    const append = !!opts.append, match = opts.match ?? serverMatch;
    controller?.abort();
    const ac = new AbortController();
    controller = ac;
    append ? (loadingMore = true) : (loading = true);
    error = "";
    try {
      const req: Parameters<typeof getRedisKey>[1] = { ...auth, key, limit: PAGE_SIZE, ...(match ? { match } : {}) };
      if (append) {
        if (keyType === "list" || (keyType === "zset" && !match)) req.offset = nextOffset;
        else if (nextCursor) req.cursor = nextCursor;
      }
      const res = await getRedisKey(targetId, req, ac.signal);
      if (ac.signal.aborted) return;
      detail = res;
      if (!res.found) { error = `Key "${key}" no longer exists.`; return; }

      keyName = res.key;
      const t = res.type.toLowerCase();
      if (TYPES.includes(t as KeyType)) keyType = t as KeyType;
      totalLength = res.length ?? 0; hasMore = !!res.hasMore; nextCursor = res.nextCursor ?? ""; nextOffset = res.nextOffset ?? 0;
      if (!append) ttlInput = res.ttlMs > 0 ? String(Math.ceil(res.ttlMs / 1000)) : "";

      if (t === "string") stringValue = tryPrettyJson(res.stringValue ?? "").formatted;
      else if (t === "hash") hashRows = mergeUnique(hashRows, (res.hashEntries ?? []).map((e) => ({ ...e })), (r) => r.field, append);
      else if (t === "list") listRows = append ? [...listRows, ...(res.listItems ?? [])] : [...(res.listItems ?? [])];
      else if (t === "set") setRows = mergeUnique(setRows, [...(res.setMembers ?? [])], (m) => m, append);
      else if (t === "zset") zsetRows = mergeUnique(zsetRows, (res.zsetMembers ?? []).map((m) => ({ ...m })), (m) => m.member, append);
      else if (t === "stream") streamEntries = mergeUnique(streamEntries, [...(res.streamEntries ?? [])], (e) => e.id, append);
    } catch (e) { if (!ac.signal.aborted) error = e instanceof Error ? e.message : "Failed to inspect key"; }
    finally { if (controller === ac) { loading = loadingMore = false; controller = null; } }
  }

  onMount(() => { if (initialKey !== null) { keyName = initialKey; void loadPage(initialKey); } });
  onDestroy(() => { controller?.abort(); clearTimeout(copyTimer); clearTimeout(noticeTimer); });

  async function runServerMatch() {
    if (!keyName || !supportsServerMatch) return;
    const q = rowFilter.trim();
    serverMatch = q ? (q.includes("*") ? q : `*${q}*`) : "";
    await loadPage(keyName, { append: false, match: serverMatch });
  }

  async function clearServerMatch() {
    rowFilter = "";
    if (serverMatch) { serverMatch = ""; await loadPage(keyName, { append: false, match: "" }); }
  }

  function formatStringJson() {
    error = "";
    try { stringValue = JSON.stringify(JSON.parse(stringValue), null, 2); }
    catch (e) { error = e instanceof Error ? e.message : "Invalid JSON"; }
  }

  async function copyKeyName() {
    if (!keyName) return;
    try { await navigator.clipboard.writeText(keyName); copied = true; clearTimeout(copyTimer); copyTimer = setTimeout(() => (copied = false), 1400); } catch {}
  }

  function parseTTL(): number {
    const raw = ttlInput.trim();
    if (raw === "") return -1;
    const n = Number(raw);
    if (!Number.isFinite(n) || !Number.isInteger(n)) throw new Error("TTL must be a whole number of seconds (or empty for no expiry)");
    return n;
  }

  async function runBusy(fn: () => Promise<void>, fallback: string): Promise<boolean> {
    busy = true; error = "";
    try { await fn(); return true; }
    catch (e) { error = e instanceof Error ? e.message : fallback; return false; }
    finally { busy = false; }
  }

  async function applyMutation(payload: Omit<RedisMutateKeyRequest, "key" | keyof RedisAuthOptions>, notice: string) {
    if (!keyName || busy) return false;
    return runBusy(async () => {
      await mutateRedisKey(targetId, { ...auth, key: keyName, ...payload });
      notifyRedisMutation(targetId, auth.db ?? 0);
      onmutated();
      flashNotice(notice);
    }, "Mutation failed");
  }

  async function handleUpdateTTL() {
    try {
      const ttlSeconds = parseTTL();
      if (await applyMutation({ action: "ttl", ttlSeconds }, ttlSeconds > 0 ? `TTL set to ${ttlSeconds}s` : "Expiry cleared") && detail) {
        detail = { ...detail, ttlMs: ttlSeconds > 0 ? ttlSeconds * 1000 : -1 };
      }
    } catch (e) { error = e instanceof Error ? e.message : "Invalid TTL"; }
  }

  async function handleAddHash() {
    const f = addField.trim();
    if (!f || !(await applyMutation({ action: "hset", field: f, value: addValue }, `Set field ${f}`))) return;
    const idx = hashRows.findIndex((r) => r.field === f);
    idx >= 0 ? (hashRows[idx] = { field: f, value: addValue }) : ((hashRows = [{ field: f, value: addValue }, ...hashRows]), (totalLength += 1));
    addField = addValue = "";
  }

  async function handlePushList() {
    if (addValue === "") return;
    const val = addValue;
    if (await applyMutation({ action: "rpush", value: val }, "Pushed item")) { if (!hasMore) listRows = [...listRows, val]; totalLength += 1; addValue = ""; }
  }

  async function handleAddSet() {
    const m = addValue.trim();
    if (!m || !(await applyMutation({ action: "sadd", member: m }, `Added ${m}`))) return;
    if (!setRows.includes(m)) { setRows = [m, ...setRows]; totalLength += 1; }
    addValue = "";
  }

  async function handleAddZSet() {
    const m = addValue.trim(), score = Number(addScore) || 0;
    if (!m || !(await applyMutation({ action: "zadd", member: m, score }, `Set ${m} = ${score}`))) return;
    const idx = zsetRows.findIndex((r) => r.member === m);
    idx >= 0 ? (zsetRows[idx] = { member: m, score }) : ((zsetRows = [...zsetRows, { member: m, score }].sort((a, b) => a.score - b.score)), (totalLength += 1));
    addValue = "";
  }

  async function handleAppendStream() {
    const streamFields = collectStreamFields();
    if (!Object.keys(streamFields).length) { error = "Stream entry requires at least one field"; return; }
    if (await applyMutation({ action: "xadd", streamId: streamId.trim() || "*", streamFields }, "Appended entry")) {
      streamRows = [{ field: "", value: "" }]; streamId = "*";
      await loadPage(keyName, { append: false });
    }
  }

  const removeItem = async (payload: Omit<RedisMutateKeyRequest, "key" | keyof RedisAuthOptions>, notice: string, onOk: () => void) => {
    if (await applyMutation(payload, notice)) { onOk(); totalLength = Math.max(0, totalLength - 1); }
  };

  async function handleSave() {
    const cleanKey = keyName.trim();
    if (!cleanKey) { error = "Key name is required"; return; }
    if (isTruncatedString) { error = "Cannot overwrite a truncated string (>256 KiB). Update TTL or edit via CLI instead."; return; }
    await runBusy(async () => {
      const ttlSeconds = ttlInput.trim() === "" ? (isCreate ? undefined : -1) : parseTTL();
      const payload: RedisSetKeyRequest = { ...auth, key: cleanKey, type: keyType, ttlSeconds };
      if (keyType === "string") payload.stringValue = stringValue;
      else if (keyType === "hash") payload.hashEntries = hashRows.filter((r) => r.field.trim() !== "");
      else if (keyType === "list") payload.listItems = listRows.filter((v) => v !== "");
      else if (keyType === "set") payload.setMembers = setRows.filter((v) => v !== "");
      else if (keyType === "zset") payload.zsetMembers = zsetRows.filter((r) => r.member !== "").map((r) => ({ member: r.member, score: Number(r.score) || 0 }));
      else { payload.streamId = streamId.trim() || "*"; payload.streamFields = collectStreamFields(); }
      await setRedisKey(targetId, payload);
      notifyRedisMutation(targetId, auth.db ?? 0);
      onmutated(); onclose();
    }, "Failed to save key");
  }

  const handleDelete = () => keyName && void runBusy(async () => {
    await deleteRedisKeys(targetId, { ...auth, keys: [keyName] });
    notifyRedisMutation(targetId, auth.db ?? 0);
    onmutated(); onclose();
  }, "Failed to delete key");
</script>

<svelte:window onkeydown={(e) => e.key === "Escape" && onclose()} />

{#snippet kvRows(rows: RedisHashEntry[], onRemove: (i: number) => void)}
  <div class="kv-list">
    {#each rows as row, i (i)}
      <div class="kv-row">
        <input class="mono" placeholder="field" bind:value={row.field} />
        <input class="mono" placeholder="value" bind:value={row.value} />
        <button type="button" class="del-row" onclick={() => onRemove(i)} aria-label="Remove field">&times;</button>
      </div>
    {/each}
  </div>
{/snippet}

{#snippet rowBtns(onSave: (() => void) | null, onDel: () => void, saveTitle: string, delTitle: string, label: string)}
  {#if onSave}<button type="button" class="save-row" disabled={busy} onclick={onSave} title={saveTitle} aria-label="Save {label}"><FloppyDiskIcon size={12} /></button>{/if}
  <button type="button" class="del-row" disabled={busy} onclick={onDel} title={delTitle} aria-label="Delete {label}">&times;</button>
{/snippet}

<div class="overlay" onclick={onclose} role="presentation"></div>

<div class="drawer" role="dialog" aria-modal="true" aria-label={isCreate ? "New Redis key" : `Inspect Redis key ${keyName}`}>
  <header class="drawer-head">
    <div class="head-title">
      <h2>{isCreate ? "New Redis Key" : keyName}</h2>
      <div class="head-meta">
        <span class="badge mono">db{auth.db ?? 0}</span>
        {#if detail?.found}
          <span class="badge mono">{detail.type}</span>
          <span class="badge mono">{formatRedisTTL(detail.ttlMs)}</span>
          {#if isCollection}<span class="badge mono">{totalLength.toLocaleString("en-GB")} total</span>{/if}
          {#if detail.encoding}<span class="badge mono">{detail.encoding}</span>{/if}
          {#if detail.memoryBytes}<span class="badge mono">{formatBytes(detail.memoryBytes)}</span>{/if}
        {/if}
      </div>
    </div>
    <div class="head-actions">
      {#if !isCreate}<button type="button" class="icon-btn" onclick={copyKeyName} title="Copy key name" aria-label="Copy key name">{#if copied}<CheckIcon size={14} />{:else}<CopyIcon size={14} />{/if}</button>{/if}
      <button type="button" class="icon-btn" onclick={onclose} aria-label="Close dialog"><XIcon size={15} /></button>
    </div>
  </header>

  <div class="drawer-body">
    {#if loading}
      <p class="note">Loading key value...</p>
    {:else}
      {#if isTruncatedString}<div class="info-banner">Value exceeds the 256 KiB preview cap ({detail?.length.toLocaleString("en-GB")} bytes total). Full-replace save is disabled to prevent data loss — you can still update TTL, delete, or edit via CLI.</div>{/if}
      {#if detail?.isBinary}<div class="info-banner">Binary payload detected — shown as base64. Saving replaces it with UTF-8 text.</div>{/if}

      <div class="form-grid" class:inspect={!isCreate}>
        <label class="field"><span>Key</span><input class="mono" bind:value={keyName} readonly={!isCreate} placeholder="e.g. session:user:42" /></label>
        <label class="field"><span>Type</span><select bind:value={keyType} disabled={!isCreate}>{#each TYPES as t (t)}<option value={t}>{t}</option>{/each}</select></label>
        <div class="field">
          <span>TTL (seconds)</span>
          <div class="ttl-row">
            <input class="mono" bind:value={ttlInput} placeholder="No expiry" inputmode="numeric" aria-label="TTL in seconds" />
            {#if !isCreate}<button type="button" class="mini-btn" disabled={busy} onclick={handleUpdateTTL}>Set</button>{/if}
          </div>
        </div>
      </div>

      {#if keyType === "string"}
        <div class="editor-head"><span class="eyebrow">Value</span>{#if !isTruncatedString}<button type="button" class="mini-btn" onclick={formatStringJson}><CodeIcon size={11} /> Format JSON</button>{/if}</div>
        <textarea class="code-area" bind:value={stringValue} readonly={isTruncatedString} rows="12" spellcheck="false" placeholder="String or JSON payload"></textarea>
      {:else if isCreate}
        {#if keyType === "hash"}
          <div class="editor-head"><span class="eyebrow">Fields ({hashRows.length})</span><button type="button" class="mini-btn" onclick={() => (hashRows = [...hashRows, { field: "", value: "" }])}><PlusIcon size={11} /> Add field</button></div>
          {@render kvRows(hashRows, (i) => (hashRows = hashRows.filter((_, j) => j !== i)))}
        {:else if keyType === "list"}
          <div class="editor-head"><span class="eyebrow">Items ({listRows.length})</span><button type="button" class="mini-btn" onclick={() => (listRows = [...listRows, ""])}><PlusIcon size={11} /> Add item</button></div>
          <div class="kv-list">{#each listRows as _, i (i)}<div class="single-row indexed"><span class="idx mono">{i}</span><input class="mono" placeholder="value" bind:value={listRows[i]} /><button type="button" class="del-row" onclick={() => (listRows = listRows.filter((_, j) => j !== i))} aria-label="Remove item">&times;</button></div>{/each}</div>
        {:else if keyType === "set"}
          <div class="editor-head"><span class="eyebrow">Members ({setRows.length})</span><button type="button" class="mini-btn" onclick={() => (setRows = [...setRows, ""])}><PlusIcon size={11} /> Add member</button></div>
          <div class="kv-list">{#each setRows as _, i (i)}<div class="single-row"><input class="mono" placeholder="member" bind:value={setRows[i]} /><button type="button" class="del-row" onclick={() => (setRows = setRows.filter((_, j) => j !== i))} aria-label="Remove member">&times;</button></div>{/each}</div>
        {:else if keyType === "zset"}
          <div class="editor-head"><span class="eyebrow">Sorted Members ({zsetRows.length})</span><button type="button" class="mini-btn" onclick={() => (zsetRows = [...zsetRows, { member: "", score: 0 }])}><PlusIcon size={11} /> Add member</button></div>
          <div class="kv-list">{#each zsetRows as row, i (i)}<div class="zset-row"><input class="mono" type="number" step="any" placeholder="score" bind:value={row.score} /><input class="mono" placeholder="member" bind:value={row.member} /><button type="button" class="del-row" onclick={() => (zsetRows = zsetRows.filter((_, j) => j !== i))} aria-label="Remove member">&times;</button></div>{/each}</div>
        {:else}
          <div class="editor-head"><span class="eyebrow">Initial Entry (XADD)</span><button type="button" class="mini-btn" onclick={() => (streamRows = [...streamRows, { field: "", value: "" }])}><PlusIcon size={11} /> Add field</button></div>
          <label class="field"><span>Entry ID</span><input class="mono" bind:value={streamId} placeholder="*" /></label>
          {@render kvRows(streamRows, (i) => (streamRows = streamRows.filter((_, j) => j !== i)))}
        {/if}
      {:else}
        <div class="collection-toolbar">
          <form class="filter-bar" onsubmit={(e) => { e.preventDefault(); if (supportsServerMatch) void runServerMatch(); }}>
            <MagnifyingGlassIcon size={12} />
            <input class="mono" bind:value={rowFilter} placeholder={supportsServerMatch ? "Filter loaded rows (Enter to match on server)" : "Filter loaded rows..."} aria-label="Filter values" />
            {#if rowFilter || serverMatch}<button type="button" class="clear-btn" onclick={clearServerMatch} aria-label="Clear filter">&times;</button>{/if}
          </form>
          {#if supportsServerMatch && (hasMore || serverMatch)}<button type="button" class="mini-btn" disabled={loading || loadingMore} onclick={runServerMatch}>Match on server</button>{/if}
        </div>

        {#if keyType === "hash"}
          <form class="add-bar hash" onsubmit={(e) => { e.preventDefault(); void handleAddHash(); }}>
            <input class="mono" bind:value={addField} placeholder="New field" /><input class="mono" bind:value={addValue} placeholder="Value" />
            <button type="submit" class="mini-btn accent" disabled={busy || !addField.trim()}><PlusIcon size={11} /> HSET</button>
          </form>
          <div class="kv-list">
            {#each visibleHashRows as row (row.field)}
              <div class="kv-row-edit">
                <input class="mono" value={row.field} readonly />
                <input class="mono" bind:value={row.value} onkeydown={(e) => e.key === "Enter" && applyMutation({ action: "hset", field: row.field, value: row.value }, `Saved ${row.field}`)} />
                {@render rowBtns(() => void applyMutation({ action: "hset", field: row.field, value: row.value }, `Saved ${row.field}`), () => void removeItem({ action: "hdel", field: row.field }, `Deleted ${row.field}`, () => (hashRows = hashRows.filter((r) => r.field !== row.field))), "Save field (HSET)", "Delete field (HDEL)", row.field)}
              </div>
            {:else}<p class="note">No matching fields.</p>{/each}
          </div>
        {:else if keyType === "list"}
          <form class="add-bar single" onsubmit={(e) => { e.preventDefault(); void handlePushList(); }}>
            <input class="mono" bind:value={addValue} placeholder="Append new item (RPUSH)" />
            <button type="submit" class="mini-btn accent" disabled={busy || addValue === ""}><PlusIcon size={11} /> RPUSH</button>
          </form>
          <div class="kv-list">
            {#each visibleListRows as item (item.index)}
              <div class="single-row-edit">
                <span class="idx mono">{item.index}</span>
                <input class="mono" bind:value={listRows[item.index]} onkeydown={(e) => e.key === "Enter" && applyMutation({ action: "lset", index: item.index, value: listRows[item.index] }, `Updated [${item.index}]`)} />
                {@render rowBtns(() => void applyMutation({ action: "lset", index: item.index, value: listRows[item.index] }, `Updated [${item.index}]`), () => void removeItem({ action: "lrem", value: item.value }, `Removed [${item.index}]`, () => (listRows = listRows.filter((_, i) => i !== item.index))), "Update index (LSET)", "Remove item (LREM)", `item ${item.index}`)}
              </div>
            {:else}<p class="note">No matching items.</p>{/each}
          </div>
        {:else if keyType === "set"}
          <form class="add-bar single" onsubmit={(e) => { e.preventDefault(); void handleAddSet(); }}>
            <input class="mono" bind:value={addValue} placeholder="Add member (SADD)" />
            <button type="submit" class="mini-btn accent" disabled={busy || !addValue.trim()}><PlusIcon size={11} /> SADD</button>
          </form>
          <div class="kv-list">
            {#each visibleSetRows as member (member)}
              <div class="single-row"><input class="mono" value={member} readonly />{@render rowBtns(null, () => void removeItem({ action: "srem", member }, `Removed ${member}`, () => (setRows = setRows.filter((m) => m !== member))), "", "Remove member (SREM)", member)}</div>
            {:else}<p class="note">No matching members.</p>{/each}
          </div>
        {:else if keyType === "zset"}
          <form class="add-bar zset" onsubmit={(e) => { e.preventDefault(); void handleAddZSet(); }}>
            <input class="mono" type="number" step="any" bind:value={addScore} placeholder="Score" /><input class="mono" bind:value={addValue} placeholder="Member (ZADD)" />
            <button type="submit" class="mini-btn accent" disabled={busy || !addValue.trim()}><PlusIcon size={11} /> ZADD</button>
          </form>
          <div class="kv-list">
            {#each visibleZSetRows as row (row.member)}
              <div class="zset-row-edit">
                <input class="mono" type="number" step="any" bind:value={row.score} onkeydown={(e) => e.key === "Enter" && applyMutation({ action: "zadd", member: row.member, score: Number(row.score) || 0 }, `Updated ${row.member}`)} />
                <input class="mono" value={row.member} readonly />
                {@render rowBtns(() => void applyMutation({ action: "zadd", member: row.member, score: Number(row.score) || 0 }, `Updated ${row.member}`), () => void removeItem({ action: "zrem", member: row.member }, `Removed ${row.member}`, () => (zsetRows = zsetRows.filter((r) => r.member !== row.member))), "Update score (ZADD)", "Remove member (ZREM)", row.member)}
              </div>
            {:else}<p class="note">No matching members.</p>{/each}
          </div>
        {:else}
          <div class="stream-list">
            {#each visibleStreamEntries as entry (entry.id)}
              <div class="stream-entry">
                <div class="stream-entry-head">
                  <span class="stream-id mono">{entry.id}</span>
                  <button type="button" class="del-row small" disabled={busy} onclick={() => void removeItem({ action: "xdel", streamId: entry.id }, `Deleted ${entry.id}`, () => (streamEntries = streamEntries.filter((e) => e.id !== entry.id)))} title="Delete entry (XDEL)" aria-label="Delete {entry.id}">&times;</button>
                </div>
                <code class="stream-fields">{JSON.stringify(entry.fields)}</code>
              </div>
            {:else}<p class="note">No matching stream entries.</p>{/each}
          </div>
          <div class="editor-head"><span class="eyebrow">Append Entry (XADD)</span><button type="button" class="mini-btn" onclick={() => (streamRows = [...streamRows, { field: "", value: "" }])}><PlusIcon size={11} /> Add field</button></div>
          <div class="stream-add-head"><input class="mono" bind:value={streamId} placeholder="ID (*)" aria-label="Stream entry ID" /><button type="button" class="mini-btn accent" disabled={busy} onclick={handleAppendStream}><PlusIcon size={11} /> Append</button></div>
          {@render kvRows(streamRows, (i) => (streamRows = streamRows.filter((_, j) => j !== i)))}
        {/if}

        <div class="pager-bar">
          <span class="note">Loaded {loadedCount.toLocaleString("en-GB")} of {totalLength.toLocaleString("en-GB")}{serverMatch ? ` (match: ${serverMatch})` : ""}</span>
          {#if hasMore}<button type="button" class="mini-btn" disabled={loadingMore} onclick={() => loadPage(keyName, { append: true })}>{loadingMore ? "Loading..." : `Load ${PAGE_SIZE} more`}</button>{/if}
        </div>
      {/if}

      {#if statusNotice}<div class="notice-banner">{statusNotice}</div>{/if}
      {#if error}<div class="error-banner" role="alert"><WarningCircleIcon size={14} /><span>{error}</span></div>{/if}
    {/if}
  </div>

  <footer class="drawer-foot">
    {#if !isCreate}
      {#if confirmDelete}
        <div class="confirm-row"><span>Delete key?</span><button type="button" class="btn danger" disabled={busy} onclick={handleDelete}>Confirm</button><button type="button" class="btn ghost" disabled={busy} onclick={() => (confirmDelete = false)}>Cancel</button></div>
      {:else}
        <button type="button" class="btn ghost danger-text" disabled={busy || loading} onclick={() => (confirmDelete = true)}><TrashIcon size={13} /> Delete key</button>
      {/if}
    {:else}<span></span>{/if}
    <div class="foot-right">
      <button type="button" class="btn ghost" disabled={busy} onclick={onclose}>Close</button>
      {#if isCreate || keyType === "string"}
        <button type="button" class="btn primary" disabled={busy || loading || isTruncatedString} onclick={handleSave} title={isTruncatedString ? "Disabled for truncated strings (>256 KiB)" : undefined}>
          <FloppyDiskIcon size={13} />{busy ? "Saving..." : isCreate ? "Create Key" : "Save String"}
        </button>
      {/if}
    </div>
  </footer>
</div>

<style>
  .overlay { position: fixed; inset: 0; z-index: 80; background: rgba(0, 0, 0, 0.45); backdrop-filter: blur(2px); }
  .drawer { position: fixed; top: 50%; left: 50%; transform: translate(-50%, -50%); width: min(760px, calc(100vw - 24px)); max-height: calc(100vh - 32px); background: var(--bg-app); border: 1px solid var(--border-default); border-radius: 10px; display: flex; flex-direction: column; box-shadow: 0 20px 60px rgba(0, 0, 0, 0.35); z-index: 81; overflow: hidden; }
  .drawer-head, .drawer-foot { display: flex; justify-content: space-between; gap: 10px; padding: 11px 16px; background: var(--bg-surface, var(--bg-app)); }
  .drawer-head { align-items: flex-start; padding: 13px 16px; border-bottom: 1px solid var(--border-subtle); }
  .drawer-foot { align-items: center; border-top: 1px solid var(--border-subtle); }
  .head-title { min-width: 0; }
  .head-title h2 { margin: 0; font: 600 14px/1.3 var(--font-mono, ui-monospace, monospace); color: var(--text-primary); word-break: break-all; }
  .head-meta, .collection-toolbar { display: flex; flex-wrap: wrap; gap: 6px; }
  .head-meta { margin-top: 6px; }
  .collection-toolbar { align-items: center; gap: 8px; }
  .badge { padding: 2px 7px; border-radius: 5px; font-size: 10.5px; background: var(--bg-element); border: 1px solid var(--border-subtle); color: var(--text-secondary); }
  .head-actions, .foot-right, .confirm-row { display: flex; align-items: center; gap: 6px; font-size: 12px; color: var(--text-secondary); }
  .foot-right, .confirm-row { gap: 8px; }
  .icon-btn { width: 28px; height: 28px; border-radius: 6px; border: 1px solid var(--border-subtle); background: var(--bg-element); color: var(--text-secondary); display: inline-flex; align-items: center; justify-content: center; cursor: pointer; }
  .icon-btn:hover { color: var(--text-primary); border-color: var(--border-default); }
  .drawer-body, .kv-list, .stream-list, .field { display: flex; flex-direction: column; gap: 6px; }
  .drawer-body { flex: 1; overflow-y: auto; padding: 14px 16px; gap: 12px; }
  .field { gap: 5px; }
  .field span { font-size: 10.5px; color: var(--text-tertiary); text-transform: uppercase; letter-spacing: 0.05em; }
  .form-grid { display: grid; grid-template-columns: 1.7fr 0.75fr 1.15fr; gap: 10px; }
  @media (max-width: 640px) { .form-grid { grid-template-columns: 1fr; } }
  .ttl-row { display: flex; gap: 6px; }
  .ttl-row input { flex: 1; min-width: 0; }
  .field input, .field select, .kv-list input, .add-bar input, .stream-add-head input { height: 30px; padding: 0 9px; border-radius: 6px; border: 1px solid var(--border-subtle); background: var(--bg-element); color: var(--text-primary); font-size: 12px; outline: none; }
  .field input:focus, .field select:focus, .kv-list input:focus, .add-bar input:focus, .code-area:focus, .filter-bar:focus-within { border-color: var(--border-focus); }
  .field input[readonly], .kv-list input[readonly] { opacity: 0.78; }
  .editor-head, .stream-entry-head, .pager-bar { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
  .pager-bar { padding-top: 6px; border-top: 1px solid var(--border-subtle); }
  .eyebrow { font-size: 10px; letter-spacing: 0.08em; text-transform: uppercase; color: var(--text-tertiary); }
  .mini-btn { display: inline-flex; align-items: center; gap: 5px; height: 28px; padding: 0 9px; border-radius: 6px; border: 1px solid var(--border-subtle); background: var(--bg-element); color: var(--text-secondary); font-size: 11px; cursor: pointer; white-space: nowrap; }
  .mini-btn:hover:not(:disabled) { color: var(--text-primary); border-color: var(--border-default); }
  .mini-btn.accent { background: var(--text-primary); border-color: var(--text-primary); color: var(--bg-app); font-weight: 500; }
  .mini-btn:disabled, .btn:disabled { opacity: 0.5; cursor: not-allowed; }
  .code-area { width: 100%; min-height: 220px; padding: 10px 12px; border-radius: 8px; border: 1px solid var(--border-subtle); background: var(--bg-element); color: var(--text-primary); font: 12px/1.5 var(--font-mono, ui-monospace, monospace); resize: vertical; outline: none; }
  .filter-bar { flex: 1; min-width: 180px; display: flex; align-items: center; gap: 7px; height: 30px; padding: 0 9px; border-radius: 7px; border: 1px solid var(--border-subtle); background: var(--bg-element); color: var(--text-tertiary); }
  .filter-bar input { flex: 1; min-width: 0; border: 0; outline: none; background: transparent; color: var(--text-primary); font-size: 12px; }
  .clear-btn { border: 0; background: transparent; color: var(--text-tertiary); cursor: pointer; font-size: 15px; line-height: 1; }
  .clear-btn:hover { color: var(--text-primary); }
  .add-bar, .stream-add-head, .kv-row, .kv-row-edit, .zset-row, .zset-row-edit, .single-row, .single-row-edit { display: grid; gap: 6px; align-items: center; }
  .add-bar.hash { grid-template-columns: 1fr 1.3fr auto; }
  .add-bar.single, .stream-add-head { grid-template-columns: 1fr auto; }
  .add-bar.zset { grid-template-columns: 110px 1fr auto; }
  .kv-row { grid-template-columns: 1fr 1.4fr 26px; }
  .kv-row-edit { grid-template-columns: 1fr 1.4fr 26px 26px; }
  .zset-row { grid-template-columns: 110px 1fr 26px; }
  .zset-row-edit { grid-template-columns: 110px 1fr 26px 26px; }
  .single-row { grid-template-columns: 1fr 26px; }
  .single-row.indexed { grid-template-columns: 28px 1fr 26px; }
  .single-row-edit { grid-template-columns: 28px 1fr 26px 26px; }
  .idx { font-size: 11px; color: var(--text-tertiary); min-width: 22px; text-align: right; }
  .save-row, .del-row { width: 26px; height: 30px; border-radius: 6px; border: 1px solid var(--border-subtle); background: transparent; color: var(--text-tertiary); cursor: pointer; font-size: 14px; display: inline-flex; align-items: center; justify-content: center; }
  .del-row.small { width: 22px; height: 22px; font-size: 13px; }
  .save-row:hover:not(:disabled) { color: var(--accent-green); border-color: var(--accent-green); }
  .del-row:hover:not(:disabled) { color: var(--accent-red); border-color: var(--accent-red); }
  .stream-list { max-height: 240px; overflow-y: auto; }
  .stream-entry { padding: 8px 10px; border-radius: 6px; border: 1px solid var(--border-subtle); background: var(--bg-element); display: flex; flex-direction: column; gap: 3px; }
  .stream-id { font-size: 11px; color: var(--accent-amber); }
  .stream-fields { font-size: 11px; color: var(--text-secondary); word-break: break-all; }
  .info-banner, .notice-banner, .error-banner { padding: 8px 10px; border-radius: 7px; font-size: 11.5px; }
  .info-banner { border: 1px solid color-mix(in srgb, var(--accent-amber) 35%, transparent); background: color-mix(in srgb, var(--accent-amber) 10%, transparent); color: var(--text-primary); }
  .notice-banner { border: 1px solid color-mix(in srgb, var(--accent-green) 35%, transparent); background: color-mix(in srgb, var(--accent-green) 10%, transparent); color: var(--accent-green); }
  .error-banner { display: flex; align-items: center; gap: 8px; border: 1px solid color-mix(in srgb, var(--accent-red) 40%, transparent); background: color-mix(in srgb, var(--accent-red) 10%, transparent); color: var(--accent-red); font-size: 12px; }
  .note { font-size: 11.5px; color: var(--text-tertiary); margin: 0; }
  .mono { font-family: var(--font-mono, ui-monospace, monospace); }
  .btn { display: inline-flex; align-items: center; gap: 6px; height: 30px; padding: 0 12px; border-radius: 6px; border: 1px solid var(--border-subtle); font-size: 11.5px; font-weight: 500; cursor: pointer; }
  .btn.primary { background: var(--text-primary); border-color: var(--text-primary); color: var(--bg-app); }
  .btn.primary:hover:not(:disabled) { opacity: 0.9; }
  .btn.danger { background: var(--accent-red); border-color: var(--accent-red); color: #fff; font-weight: 600; }
  .btn.ghost { background: transparent; color: var(--text-secondary); }
  .btn.ghost:hover { color: var(--text-primary); background: var(--bg-element); }
  .btn.danger-text { color: var(--accent-red); }
</style>
