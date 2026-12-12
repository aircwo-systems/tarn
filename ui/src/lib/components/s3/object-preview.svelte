<script lang="ts">
  import { CheckIcon, CopyIcon, DownloadSimpleIcon, TrashIcon, XIcon } from "phosphor-svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcKv from "#lib/components/rack/rc-kv.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import { createCopier } from "#lib/clipboard.svelte";
  import { getObject, headObject, isImage, isText, MAX_IMAGE_PREVIEW_BYTES, MAX_TEXT_PREVIEW_BYTES, type S3Object, type S3ObjectHead } from "#lib/s3";
  import { formatJSONForViewer } from "#lib/json-format";
  import { formatBytes, formatDate } from "#lib/utils";
  import { getAccountSettings } from "#lib/state.svelte";

  let { bucket, object, onclose, ondelete }: { bucket: string; object: S3Object; onclose: () => void; ondelete: () => Promise<void> } = $props();

  const accountSettings = getAccountSettings(), copier = createCopier();
  let head = $state<S3ObjectHead | null>(null), content = $state<string | null>(null), notice = $state(""), error = $state(""), loading = $state(true), showRaw = $state(false);
  let imageURL = $state<string | null>(null), downloading = $state(false), confirming = $state(false), deleting = $state(false);
  let downloadController: AbortController | null = null;
  const json = $derived(content !== null ? formatJSONForViewer(content) : null);

  $effect(() => {
    const accountId = accountSettings.activeAccountId, bucketName = bucket, key = object.key, objectSize = object.size, ctrl = new AbortController();
    let cancelled = false, previewURL: string | null = null;
    head = null; content = null; notice = ""; error = ""; imageURL = null; loading = true; downloading = false;
    (async () => {
      try {
        const h = await headObject(bucketName, key, ctrl.signal);
        if (cancelled || accountSettings.activeAccountId !== accountId) return;
        head = h;
        const size = h.contentLength || objectSize;
        if (isImage(h.contentType)) {
          if (size > MAX_IMAGE_PREVIEW_BYTES) notice = `Images over ${formatBytes(MAX_IMAGE_PREVIEW_BYTES)} aren't previewed.`;
          else {
            const blob = await (await getObject(bucketName, key, ctrl.signal)).blob();
            if (!cancelled && accountSettings.activeAccountId === accountId) { previewURL = URL.createObjectURL(blob); imageURL = previewURL; }
          }
        } else if (!isText(h.contentType)) notice = "Binary content — download to inspect.";
        else if (size > MAX_TEXT_PREVIEW_BYTES) notice = `Objects over ${formatBytes(MAX_TEXT_PREVIEW_BYTES)} aren't previewed.`;
        else {
          const text = await (await getObject(bucketName, key, ctrl.signal)).text();
          if (!cancelled && accountSettings.activeAccountId === accountId) content = text;
        }
      } catch (err) { if (!cancelled) error = err instanceof Error ? err.message : "Failed to load object"; }
      finally { if (!cancelled) loading = false; }
    })();
    return () => { cancelled = true; ctrl.abort(); downloadController?.abort(); if (previewURL) URL.revokeObjectURL(previewURL); };
  });

  async function download() {
    const ctrl = new AbortController(), accountId = accountSettings.activeAccountId, key = object.key;
    downloadController = ctrl; downloading = true; error = "";
    try {
      const blob = await (await getObject(bucket, key, ctrl.signal)).blob();
      if (ctrl.signal.aborted || accountSettings.activeAccountId !== accountId) return;
      const url = URL.createObjectURL(blob);
      Object.assign(document.createElement("a"), { href: url, download: key.split("/").pop() || key }).click();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
    } catch (err) { if (!ctrl.signal.aborted) error = err instanceof Error ? err.message : "Failed to download object"; }
    finally { if (downloadController === ctrl) { downloading = false; downloadController = null; } }
  }

  async function remove() { deleting = true; try { await ondelete(); } finally { deleting = false; confirming = false; } }
</script>

<RcPanel title={object.key.split("/").pop() || object.key} description="Object" index={1}>
  {#snippet actions()}
    <RcButton small variant="ghost" onclick={() => copier.copy(`s3://${bucket}/${object.key}`, "uri")}>{#if copier.copied === "uri"}<CheckIcon size={11} />Copied{:else}<CopyIcon size={11} />URI{/if}</RcButton>
    <RcButton small disabled={downloading} onclick={download}><DownloadSimpleIcon size={11} />{downloading ? "Downloading…" : "Download"}</RcButton>
    {#if confirming}
      <RcButton small variant="danger" disabled={deleting} onclick={remove}>{deleting ? "Deleting…" : "Confirm delete"}</RcButton>
      <RcButton small variant="ghost" onclick={() => (confirming = false)}>Cancel</RcButton>
    {:else}<RcButton small variant="ghost" title="Delete object" onclick={() => (confirming = true)}><TrashIcon size={11} /></RcButton>{/if}
    <RcButton small variant="ghost" title="Close" onclick={onclose}><XIcon size={11} /></RcButton>
  {/snippet}

  <div class="flex flex-col gap-4">
    <RcKv labelWidth="6.5rem" items={[
      { label: "Key", value: object.key, mono: true }, { label: "Size", value: `${formatBytes(object.size)} (${object.size.toLocaleString("en-GB")} B)`, mono: true },
      { label: "Content type", value: head?.contentType ?? "--", mono: true }, { label: "Modified", value: formatDate(object.lastModified) },
      { label: "ETag", value: object.etag || head?.etag || "--", mono: true, dim: true }, { label: "URI", value: `s3://${bucket}/${object.key}`, mono: true, dim: true },
    ]} />
    <div class="flex flex-col gap-2">
      <div class="flex items-center justify-between">
        <span class="text-[10.5px] tracking-wider uppercase text-[var(--text-tertiary)]">Preview</span>
        {#if content !== null}
          <div class="rc-modes">
            {#if json}<button type="button" class:on={!showRaw} onclick={() => (showRaw = false)}>JSON</button><button type="button" class:on={showRaw} onclick={() => (showRaw = true)}>Raw</button>{/if}
            <button type="button" onclick={() => copier.copy(content ?? "", "content")}>{copier.copied === "content" ? "Copied" : "Copy"}</button>
          </div>
        {/if}
      </div>
      {#if loading}<p class="rc-note">Loading…</p>
      {:else if error}<p class="rc-note err">{error}</p>
      {:else if notice}<p class="rc-note">{notice}</p>
      {:else if imageURL}<div class="flex justify-center p-3.5 rounded-lg bg-[var(--bg-app)]"><img class="max-w-full max-h-[420px] rounded" src={imageURL} alt={object.key} /></div>
      {:else if content !== null}
        {#if content === ""}<p class="rc-note">Empty object.</p>
        {:else if json && !showRaw}<pre class="rc-code max-h-[480px]">{@html json.formattedHtml}</pre>
        {:else}<pre class="rc-code max-h-[480px]">{content}</pre>{/if}
      {/if}
    </div>
  </div>
</RcPanel>
