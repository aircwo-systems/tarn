<script lang="ts">
  import { CheckIcon, CopyIcon, EyeIcon, EyeSlashIcon } from "phosphor-svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcKv from "#lib/components/rack/rc-kv.svelte";
  import RcStat from "#lib/components/rack/rc-stat.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import { createCopier } from "#lib/clipboard.svelte";
  import { fetchSecretValue } from "#lib/api";
  import { formatJSONForViewer } from "#lib/json-format";
  import type { SecretSummary, SecretValueResult } from "#lib/types";
  import { formatDate, kmsKeyItem, timeAgo } from "#lib/utils";

  let { secret }: { secret: SecretSummary } = $props();

  const copier = createCopier();
  let value = $state<SecretValueResult | null>(null);
  let visible = $state(false), loading = $state(false), error = $state(""), showRaw = $state(false);
  const json = $derived(value?.valueType === "string" && value.value ? formatJSONForViewer(value.value) : null);
  const tags = $derived(Object.entries(secret.tags ?? {}).sort(([a], [b]) => a.localeCompare(b)));

  async function toggle() {
    if (visible) { visible = false; return; }
    if (!value) {
      loading = true; error = "";
      try { value = await fetchSecretValue(secret.name); }
      catch (err) { error = err instanceof Error ? err.message : "Failed to load secret value"; return; }
      finally { loading = false; }
    }
    visible = true;
  }
</script>

<div class="detail rc-detail">
  <header class="rc-hero">
    <div class="identity">
      <h1 title={secret.name}>{secret.name}</h1>
      <div class="subline">
        <span>Secret</span><i></i>
        <button type="button" class="rc-copyable" title="Copy ARN" onclick={() => copier.copy(secret.arn, "arn")}>
          <span>{secret.arn}</span>{#if copier.copied === "arn"}<CheckIcon size={11} />{:else}<CopyIcon size={11} />{/if}
        </button>
      </div>
    </div>
  </header>

  <div class="rc-stats">
    <RcStat label="Tags" value={secret.tagCount} sub={tags.length ? tags.map(([k]) => k).join(", ") : "untagged"} />
    <RcStat label="Version" value={secret.versionId ? secret.versionId.slice(0, 8) : "--"} sub="current" />
    <RcStat label="Created" value={timeAgo(secret.createdDate)} sub={formatDate(secret.createdDate)} />
    <RcStat label="Last changed" value={timeAgo(secret.lastChangedDate)} sub={formatDate(secret.lastChangedDate)} />
  </div>

  <RcPanel title="Value" description={visible && value ? value.valueType : "Hidden until revealed"} index={0}>
    {#snippet actions()}
      {#if visible && value?.value}
        <RcButton small variant="ghost" onclick={() => copier.copy(value!.value, "val")}>
          {#if copier.copied === "val"}<CheckIcon size={11} />Copied{:else}<CopyIcon size={11} />Copy{/if}
        </RcButton>
      {/if}
      <RcButton small variant={visible ? "default" : "primary"} disabled={loading} onclick={toggle}>
        {#if visible}<EyeSlashIcon size={11} />Hide{:else}<EyeIcon size={11} />{loading ? "Loading…" : "Reveal"}{/if}
      </RcButton>
    {/snippet}

    {#if error}<p class="rc-note err">{error}</p>
    {:else if !visible}
      <button type="button" class="masked" onclick={toggle} disabled={loading}><span>••••••••••••••••</span><em>{loading ? "Loading…" : "Click to reveal"}</em></button>
    {:else if value}
      {#if value.valueType === "binary"}<div class="bar"><span>Base64</span></div><pre class="rc-code">{value.value || "(empty binary)"}</pre>
      {:else if !value.value}<p class="rc-note">Empty value.</p>
      {:else if json}
        <div class="bar">
          <span>{showRaw ? "Raw" : "JSON"}</span>
          <div class="rc-modes">
            <button type="button" class:on={!showRaw} onclick={() => (showRaw = false)}>JSON</button>
            <button type="button" class:on={showRaw} onclick={() => (showRaw = true)}>Raw</button>
          </div>
        </div>
        {#if showRaw}<pre class="rc-code">{value.value}</pre>{:else}<pre class="rc-code">{@html json.formattedHtml}</pre>{/if}
      {:else}<pre class="rc-code">{value.value}</pre>{/if}
    {/if}
  </RcPanel>

  <RcPanel title="Details" index={1}>
    <RcKv labelWidth="7rem" items={[
      { label: "Name", value: secret.name, mono: true }, { label: "ARN", value: secret.arn, mono: true, dim: true },
      { label: "Description", value: secret.description || "--" }, { label: "Version", value: secret.versionId || "--", mono: true, dim: true },
      { label: "Created", value: formatDate(secret.createdDate) }, { label: "Last changed", value: formatDate(secret.lastChangedDate) },
      kmsKeyItem(secret.kmsKeyId, "aws/secretsmanager"),
    ]} />
  </RcPanel>

  <RcPanel title="Tags" description="{secret.tagCount} tag{secret.tagCount === 1 ? '' : 's'}" index={2}>
    {#if tags.length}<div class="rc-tags mt-0">{#each tags as [k, v] (k)}<span class="rc-tag"><span>{k}=</span>{v}</span>{/each}</div>
    {:else}<p class="rc-note">No tags on this secret.</p>{/if}
  </RcPanel>
</div>

<style>
  .masked { display: flex; align-items: center; justify-content: space-between; width: 100%; padding: 14px 12px; border-radius: 8px; background: var(--bg-app); border: 1px dashed var(--border-subtle); text-align: left; }
  .masked:hover:not(:disabled) { border-color: var(--border-default); }
  .masked span { font: 13px var(--font-mono, ui-monospace, monospace); letter-spacing: 0.1em; color: var(--text-tertiary); }
  .masked em { font-style: normal; font-size: 11px; color: var(--text-tertiary); }
  .bar { display: flex; align-items: center; justify-content: space-between; margin-bottom: 8px; }
  .bar > span { font-size: 10.5px; letter-spacing: 0.06em; text-transform: uppercase; color: var(--text-tertiary); }
</style>
