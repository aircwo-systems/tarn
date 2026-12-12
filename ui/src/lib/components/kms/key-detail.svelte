<script lang="ts">
  import { ArrowRightIcon, CheckIcon, CopyIcon } from "phosphor-svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcKv from "#lib/components/rack/rc-kv.svelte";
  import RcStat from "#lib/components/rack/rc-stat.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import RcTonePill from "#lib/components/rack/rc-tone-pill.svelte";
  import { createCopier } from "#lib/clipboard.svelte";
  import { formatJSONForViewer } from "#lib/json-format";
  import { kmsKeyName, kmsManagerLabel, kmsOperationCount, kmsReferenceLabel, kmsReferenceTarget, kmsStateLabel, kmsStateTone } from "#lib/kms";
  import type { KmsKeySummary } from "#lib/types";
  import { formatDate, timeAgo } from "#lib/utils";

  let { key, onNavigate }: { key: KmsKeySummary; onNavigate: (target: string) => void } = $props();

  const copier = createCopier();
  const name = $derived(kmsKeyName(key));
  const tags = $derived(Object.entries(key.tags ?? {}).sort(([a], [b]) => a.localeCompare(b)));
  const policy = $derived(key.policy ? formatJSONForViewer(key.policy) : null);
  const usedByKinds = $derived([...new Set(key.usedBy.map(kmsReferenceLabel))]);
  const activity = $derived.by(() => {
    const rows = [
      { label: "Decrypt", count: key.usage.decrypt }, { label: "Encrypt", count: key.usage.encrypt },
      { label: "Data keys", count: key.usage.dataKeys }, { label: "Re-encrypt", count: key.usage.reEncrypt },
    ];
    const max = Math.max(1, ...rows.map((r) => r.count));
    return rows.map((r) => ({ ...r, share: r.count / max }));
  });
</script>

<div class="detail rc-detail">
  <header class="rc-hero">
    <div class="identity">
      <div class="title-row">
        <h1 title={name}>{name}</h1>
        <RcTonePill tone={kmsStateTone(key.state)}>{kmsStateLabel(key.state)}</RcTonePill>
      </div>
      <div class="subline">
        <span>{kmsManagerLabel(key.manager)}</span><i></i>
        <button type="button" class="rc-copyable" title="Copy ARN" onclick={() => copier.copy(key.arn, "arn")}>
          <span>{key.arn}</span>{#if copier.copied === "arn"}<CheckIcon size={11} />{:else}<CopyIcon size={11} />{/if}
        </button>
      </div>
    </div>
  </header>

  {#if key.deletionDate}
    <p class="banner">Scheduled for deletion {formatDate(key.deletionDate)}. Encrypt and decrypt fail until the deletion is cancelled.</p>
  {:else if key.state === "Disabled"}
    <p class="banner amber">Disabled. Encrypt and decrypt fail until the key is enabled.</p>
  {/if}

  <div class="rc-stats">
    <RcStat label="Operations" value={kmsOperationCount(key)} sub="since Tarn started" />
    <RcStat label="Last used" value={key.usage.lastUsed ? timeAgo(key.usage.lastUsed) : "--"} sub={key.usage.lastUsed ? formatDate(key.usage.lastUsed) : "not used yet"} />
    <RcStat label="Failures" value={key.usage.failures} tone={key.usage.failures ? "red" : undefined} sub={key.usage.lastError ?? "none"} />
    <RcStat label="Used by" value={key.usedBy.length} sub={usedByKinds.join(", ") || "no resources"} />
  </div>

  <RcPanel title="Used by" description="Resources whose configuration names this key" index={0}>
    {#if key.usedBy.length}
      <div class="flex flex-col">
        {#each key.usedBy as ref (`${ref.kind}:${ref.id ?? ref.name}`)}
          <button type="button" class="ref" onclick={() => onNavigate(kmsReferenceTarget(ref))}>
            <span class="text-[11px]">{kmsReferenceLabel(ref)}</span>
            <span class="ref-name" title={ref.name}>{ref.name}</span>
            <span class="font-mono text-[10.5px]">{ref.field}</span>
            <ArrowRightIcon size={12} />
          </button>
        {/each}
      </div>
    {:else}<p class="rc-note">No resource names this key. Code can still call it directly, for example a Lambda function decrypting a Cognito code.</p>{/if}
  </RcPanel>

  <RcPanel title="Activity" description="Successful operations since Tarn started" index={1}>
    <div class="flex flex-col gap-2 py-0.5">
      {#each activity as row (row.label)}
        <div class="op">
          <span class="text-[11.5px] text-[var(--text-secondary)]">{row.label}</span>
          <span class="track"><span class="fill" style:transform="scaleX({row.share})"></span></span>
          <span class="font-mono text-[11.5px] text-[var(--text-primary)] text-right tabular-nums">{row.count}</span>
        </div>
      {/each}
    </div>
    {#if key.usage.lastError}
      <p class="mt-3 pt-2.5 border-t border-[var(--border-subtle)] flex items-center gap-2 text-[11.5px] text-[var(--text-tertiary)]">
        Last failure <b class="font-mono font-medium text-[var(--accent-red)]">{key.usage.lastError}</b>{#if key.usage.lastErrorAt}<span>{timeAgo(key.usage.lastErrorAt)}</span>{/if}
      </p>
    {/if}
  </RcPanel>

  <RcPanel title="Details" index={2}>
    <RcKv labelWidth="7rem" items={[
      { label: "Key ID", value: key.id, mono: true }, { label: "ARN", value: key.arn, mono: true, dim: true },
      { label: "Description", value: key.description || "--" }, { label: "Key spec", value: "SYMMETRIC_DEFAULT", mono: true },
      { label: "Key usage", value: "ENCRYPT_DECRYPT", mono: true }, { label: "Origin", value: "AWS_KMS · material generated by Tarn", mono: true, dim: true },
      { label: "Rotation", value: key.rotationEnabled ? `Every ${key.rotationPeriodDays ?? 365} days · recorded only` : "Off" },
      { label: "Created", value: formatDate(key.created) }, ...(key.deletionDate ? [{ label: "Deletes", value: formatDate(key.deletionDate) }] : []),
    ]} />
  </RcPanel>

  <RcPanel title="Aliases" description="{key.aliases.length} alias{key.aliases.length === 1 ? '' : 'es'}" index={3}>
    {#if key.aliases.length}
      <div class="rc-tags mt-0">
        {#each key.aliases as alias (alias)}
          <button type="button" class="rc-tag cursor-pointer border border-[var(--border-subtle)] hover:border-[var(--border-default)]" title="Copy alias" onclick={() => copier.copy(alias, alias)}>{alias}{#if copier.copied === alias}<CheckIcon size={10} />{:else}<CopyIcon size={10} />{/if}</button>
        {/each}
      </div>
    {:else}<p class="rc-note">No aliases. Refer to this key by its ID or ARN.</p>{/if}
  </RcPanel>

  <RcPanel title="Key policy" description="Stored, not enforced" index={4}>
    {#snippet actions()}
      {#if key.policy}<RcButton small variant="ghost" onclick={() => copier.copy(key.policy, "policy")}>{#if copier.copied === "policy"}<CheckIcon size={11} />Copied{:else}<CopyIcon size={11} />Copy{/if}</RcButton>{/if}
    {/snippet}
    {#if policy}<pre class="rc-code">{@html policy.formattedHtml}</pre>
    {:else if key.policy}<pre class="rc-code">{key.policy}</pre>
    {:else}<p class="rc-note">No policy.</p>{/if}
  </RcPanel>

  <RcPanel title="Tags" description="{key.tagCount} tag{key.tagCount === 1 ? '' : 's'}" index={5}>
    {#if tags.length}<div class="rc-tags mt-0">{#each tags as [k, v] (k)}<span class="rc-tag"><span>{k}=</span>{v}</span>{/each}</div>
    {:else}<p class="rc-note">No tags on this key.</p>{/if}
  </RcPanel>
</div>

<style>
  .banner { padding: 9px 12px; border-radius: 8px; font-size: 11.5px; color: var(--accent-red); border: 1px solid color-mix(in srgb, var(--accent-red) 45%, transparent); background: color-mix(in srgb, var(--accent-red) 10%, transparent); }
  .banner.amber { color: var(--accent-amber); border-color: color-mix(in srgb, var(--accent-amber) 45%, transparent); background: color-mix(in srgb, var(--accent-amber) 10%, transparent); }
  .ref { display: grid; grid-template-columns: 8.5rem minmax(0, 1fr) auto 14px; align-items: center; gap: 12px; width: 100%; padding: 8px; border-radius: 8px; text-align: left; color: var(--text-tertiary); }
  .ref + .ref { border-top: 1px solid var(--border-subtle); }
  .ref:hover { background: var(--bg-element-hover); color: var(--text-primary); }
  .ref-name { font: 12px var(--font-mono, ui-monospace, monospace); color: var(--text-primary); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .op { display: grid; grid-template-columns: 6rem minmax(0, 1fr) 3rem; align-items: center; gap: 12px; }
  .track { height: 6px; border-radius: 3px; background: var(--bg-element); overflow: hidden; }
  .fill { display: block; height: 100%; border-radius: 3px; background: var(--accent-green); transform-origin: left; transition: transform 280ms var(--ease-snappy); }
</style>
