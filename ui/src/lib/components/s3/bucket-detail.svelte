<script lang="ts">
  import { onDestroy } from "svelte";
  import { ArrowClockwiseIcon, CheckIcon, CopyIcon, FileIcon, FolderIcon, MagnifyingGlassIcon, UploadSimpleIcon } from "phosphor-svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcStat from "#lib/components/rack/rc-stat.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import ObjectPreview from "./object-preview.svelte";
  import { createCopier } from "#lib/clipboard.svelte";
  import { deleteObject, leafName, listObjects, putObject, type S3Listing } from "#lib/s3";
  import { handleArrowNav } from "#lib/section-helpers";
  import { refresh } from "#lib/state.svelte";
  import { formatBytes, formatDate, timeAgo } from "#lib/utils";
  import type { BucketSummary } from "#lib/types";

  let { bucket, prefix, selectedKey, onnavigate }: {
    bucket: BucketSummary; prefix: string; selectedKey: string | null; onnavigate: (prefix: string, key: string | null) => void;
  } = $props();

  const copier = createCopier();
  let listing = $state<S3Listing | null>(null), loading = $state(false), error = $state(""), query = $state("");
  let listingController: AbortController | null = null, listedBucket = "", listedPrefix = "", loadedKey = $state("");
  let fileInput = $state<HTMLInputElement>(), uploading = $state(0);

  async function load() {
    listingController?.abort();
    const ctrl = new AbortController(), bucketName = bucket.name, folderPrefix = prefix;
    listingController = ctrl;
    if (listedBucket !== bucketName || listedPrefix !== folderPrefix) { listing = null; listedBucket = bucketName; listedPrefix = folderPrefix; }
    loading = true; error = "";
    try {
      const result = await listObjects(bucketName, folderPrefix, ctrl.signal);
      if (listingController === ctrl && !ctrl.signal.aborted) listing = result;
    } catch (err) {
      if (listingController === ctrl && !ctrl.signal.aborted) error = err instanceof Error ? err.message : "Failed to list objects";
    } finally { if (listingController === ctrl) { listingController = null; loading = false; } }
  }

  onDestroy(() => { listingController?.abort(); listingController = null; });
  $effect(() => { const key = `${bucket.name}\n${prefix}\n${bucket.objects ?? 0}`; if (key !== loadedKey) { loadedKey = key; void load(); } });

  const crumbs = $derived(prefix.split("/").filter(Boolean).map((name, i, a) => ({ name, prefix: a.slice(0, i + 1).join("/") + "/" })));
  const q = $derived(query.trim().toLowerCase());
  const folders = $derived((listing?.prefixes ?? []).filter((p) => !q || leafName(p, prefix).toLowerCase().includes(q)));
  const files = $derived((listing?.objects ?? []).filter((o) => !q || leafName(o.key, prefix).toLowerCase().includes(q)));
  const selected = $derived(listing?.objects.find((o) => o.key === selectedKey) ?? null);
  const largest = $derived((bucket.previewObjects ?? []).reduce<{ key: string; size: number } | null>((m, o) => (!m || o.size > m.size ? o : m), null));
  const lastWrite = $derived((bucket.previewObjects ?? []).map((o) => o.lastModified).sort().at(-1));

  async function upload(e: Event) {
    const input = e.currentTarget as HTMLInputElement, picked = Array.from(input.files ?? []);
    input.value = "";
    if (!picked.length) return;
    uploading = picked.length; error = "";
    try { for (const f of picked) { await putObject(bucket.name, prefix + f.name, f); uploading -= 1; } }
    catch (err) { error = err instanceof Error ? err.message : "Upload failed"; }
    finally { uploading = 0; await Promise.all([load(), refresh()]); }
  }

  async function removeSelected() {
    if (!selected) return;
    try { await deleteObject(bucket.name, selected.key); onnavigate(prefix, null); }
    catch (err) { error = err instanceof Error ? err.message : "Delete failed"; }
    await Promise.all([load(), refresh()]);
  }
</script>

<div class="detail rc-detail">
  <header class="rc-hero">
    <div class="identity">
      <h1 title={bucket.name}>{bucket.name}</h1>
      <p class="subline"><span>s3://{bucket.name}</span><i></i><span>created {formatDate(bucket.createdDate)}</span></p>
    </div>
    <div class="hero-actions">
      <RcButton onclick={() => copier.copy(`s3://${bucket.name}/${prefix}`, "uri")}>{#if copier.copied === "uri"}<CheckIcon size={12} />Copied{:else}<CopyIcon size={12} />S3 URI{/if}</RcButton>
      <RcButton variant="primary" disabled={uploading > 0} onclick={() => fileInput?.click()}><UploadSimpleIcon size={12} />{uploading > 0 ? `Uploading ${uploading}…` : "Upload"}</RcButton>
      <input bind:this={fileInput} type="file" multiple hidden onchange={upload} />
    </div>
  </header>

  <div class="rc-stats">
    <RcStat label="Objects" value={bucket.objects.toLocaleString("en-GB")} sub="across all prefixes" />
    <RcStat label="Size" value={formatBytes(bucket.totalSize)} sub="{bucket.totalSize.toLocaleString('en-GB')} bytes" />
    <RcStat label="Average" value={bucket.objects ? formatBytes(Math.round(bucket.totalSize / bucket.objects)) : "--"} sub={largest ? `largest ${formatBytes(largest.size)}` : "per object"} />
    <RcStat label="Last write" value={lastWrite ? timeAgo(lastWrite) : "--"} sub={lastWrite ? formatDate(lastWrite) : "no objects"} />
  </div>

  {#if error}<p class="error">{error}</p>{/if}

  <RcPanel index={0}>
    <div class="flex items-center gap-2.5 mb-2.5">
      <nav class="crumbs" aria-label="Prefix">
        <button type="button" class:current={!crumbs.length} onclick={() => onnavigate("", null)}>{bucket.name}</button>
        {#each crumbs as c (c.prefix)}<span class="opacity-60">/</span><button type="button" class:current={c.prefix === prefix} onclick={() => onnavigate(c.prefix, null)}>{c.name}</button>{/each}
      </nav>
      <label class="flex items-center gap-1.5 w-[200px] h-[26px] px-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-app)] text-[var(--text-tertiary)]"><MagnifyingGlassIcon size={12} /><input class="flex-1 min-w-0 bg-transparent border-0 outline-none text-[11.5px] text-[var(--text-primary)]" placeholder="Filter this level" bind:value={query} aria-label="Filter objects" /></label>
      <RcButton small variant="ghost" title="Refresh" onclick={load}><span class:spin={loading}><ArrowClockwiseIcon size={12} /></span></RcButton>
    </div>

    {#if !listing && loading}
      <div class="flex flex-col gap-1">{#each Array(4) as _, i (i)}<span class="h-7 rounded-lg bg-[var(--bg-element)] animate-pulse"></span>{/each}</div>
    {:else if !folders.length && !files.length}
      {#if q}<p class="rc-empty p-2.5">Nothing at this level matches “{query}”.</p>
      {:else}
        <div class="flex flex-col gap-1 px-2.5 pt-4 pb-2">
          <h3 class="text-[12.5px] font-semibold text-[var(--text-primary)]">{prefix ? "No objects under this prefix" : "This bucket has no objects yet"}</h3>
          <p class="text-[11.5px] text-[var(--text-secondary)]">Use <strong class="font-medium text-[var(--text-primary)]">Upload</strong> above, or copy a file in from your terminal:</p>
          <pre class="rc-code mt-2 select-all">tarn s3 cp --bucket {bucket.name} --key {prefix}hello.txt --file ./hello.txt</pre>
        </div>
      {/if}
    {:else}
      <!-- svelte-ignore a11y_no_static_element_interactions -->
      <div class="rc-rows" onkeydown={(e) => handleArrowNav(e, files, selectedKey, (f) => f.key, (k) => onnavigate(prefix, k))}>
        <div class="row head"><span>Name</span><span>Size</span><span>Modified</span></div>
        {#each folders as p (p)}
          <button type="button" class="row" onclick={() => onnavigate(p, null)}><span class="name"><FolderIcon size={13} /><span>{leafName(p, prefix)}</span></span><span class="dim">—</span><span class="dim">—</span></button>
        {/each}
        {#each files as o (o.key)}
          <button type="button" class="row" class:selected={o.key === selectedKey} aria-pressed={o.key === selectedKey} onclick={() => onnavigate(prefix, o.key === selectedKey ? null : o.key)}>
            <span class="name"><FileIcon size={13} /><span title={o.key}>{leafName(o.key, prefix)}</span></span>
            <span>{formatBytes(o.size)}</span>
            <span class="dim" title={formatDate(o.lastModified)}>{timeAgo(o.lastModified)}</span>
          </button>
        {/each}
      </div>
      {#if listing?.truncated}<p class="rc-empty p-2.5">Showing the first 1,000 keys at this level.</p>{/if}
    {/if}
  </RcPanel>

  {#if selected}{#key selected.key}<ObjectPreview bucket={bucket.name} object={selected} onclose={() => onnavigate(prefix, null)} ondelete={removeSelected} />{/key}{/if}
</div>

<style>
  .error { padding: 8px 12px; border-radius: 8px; font-size: 11.5px; color: var(--accent-red); border: 1px solid color-mix(in srgb, var(--accent-red) 45%, transparent); background: color-mix(in srgb, var(--accent-red) 10%, transparent); }
  .crumbs { display: flex; align-items: center; gap: 2px; flex: 1; min-width: 0; overflow-x: auto; font: 12px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); }
  .crumbs button { padding: 2px 6px; border-radius: 6px; white-space: nowrap; }
  .crumbs button:hover { color: var(--text-primary); background: var(--bg-element-hover); }
  .crumbs button.current { color: var(--text-primary); }
  .spin { display: inline-flex; animation: spin 900ms linear infinite; }
  @keyframes spin { to { transform: rotate(360deg); } }
  .row { position: relative; display: grid; grid-template-columns: minmax(0, 1fr) 90px 110px; align-items: center; gap: 12px; width: 100%; padding: 6px 10px; border-radius: 8px; border: 1px solid transparent; text-align: left; font: 11.5px var(--font-mono, ui-monospace, monospace); font-variant-numeric: tabular-nums; color: var(--text-secondary); transition: background 120ms ease, padding-left 220ms var(--ease-snappy); }
  .row > span:not(:first-child) { text-align: right; white-space: nowrap; }
  .row.head { padding-top: 0; padding-bottom: 4px; font: 10px var(--font-sans, inherit); letter-spacing: 0.06em; text-transform: uppercase; color: var(--text-tertiary); }
  button.row:hover { background: var(--bg-element-hover); color: var(--text-primary); }
  .row.selected { padding-left: 18px; background: var(--bg-element); border-color: var(--border-default); color: var(--text-primary); }
  .row.selected::before { content: ""; position: absolute; left: 6px; top: 8px; bottom: 8px; width: 2.5px; border-radius: 2px; background: var(--text-primary); opacity: 0.9; }
  .name { display: flex; align-items: center; gap: 8px; min-width: 0; }
  .name :global(svg) { flex-shrink: 0; color: var(--text-tertiary); }
  .name span { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .dim { color: var(--text-tertiary); }
</style>
