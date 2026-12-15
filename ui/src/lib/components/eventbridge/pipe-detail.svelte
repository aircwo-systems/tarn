<script lang="ts">
  import { ArrowRightIcon, ArrowUpRightIcon, CheckIcon, CopyIcon, PauseIcon, PlayIcon, TrashIcon } from "phosphor-svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcKv from "#lib/components/rack/rc-kv.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import RcTonePill from "#lib/components/rack/rc-tone-pill.svelte";
  import { createCopier } from "#lib/clipboard.svelte";
  import { formatDate, timeAgo } from "#lib/utils";
  import type { EventBridgePipeSummary } from "#lib/types";

  let { pipe, ontoggle, ondelete }: {
    pipe: EventBridgePipeSummary;
    ontoggle: () => Promise<void>;
    ondelete: () => Promise<void>;
  } = $props();

  const copier = createCopier();
  const running = $derived(pipe.currentState === "RUNNING");
  let toggling = $state(false), confirmDelete = $state(false);

  async function toggle() {
    toggling = true;
    try { await ontoggle(); } finally { toggling = false; }
  }

  const enrichmentName = $derived(pipe.enrichment ? (pipe.enrichment.split(":").at(-1) ?? pipe.enrichment) : null);
  const stages = $derived([
    { role: "Source", label: pipe.sourceTable ?? pipe.source, sub: `DynamoDB Stream · ${pipe.startingPosition ?? "LATEST"}`, href: pipe.sourceTable ? `#dynamodb?table=${encodeURIComponent(pipe.sourceTable)}` : undefined },
    ...(pipe.filterPatterns?.length ? [{ role: "Filter", label: `${pipe.filterPatterns.length} pattern${pipe.filterPatterns.length === 1 ? "" : "s"}`, sub: `${pipe.filteredCount} filtered`, href: undefined }] : []),
    ...(enrichmentName ? [{ role: "Enrichment", label: enrichmentName, sub: "Lambda", href: `#functions?fn=${encodeURIComponent(enrichmentName)}` }] : []),
    { role: "Target", label: pipe.targetBus ?? pipe.target, sub: `EventBridge Bus · ${pipe.deliveredCount} delivered`, href: undefined },
  ]);
</script>

<div class="detail rc-detail">
  <header class="rc-hero pb-2.5">
    <div class="identity">
      <div class="title-row">
        <h1 title={pipe.name}>{pipe.name}</h1>
        <RcTonePill tone={running ? "green" : "neutral"}>{pipe.currentState.toLowerCase()}</RcTonePill>
      </div>
      <p class="subline">
        <span>{pipe.sourceTable ? `ddb:${pipe.sourceTable}` : "DynamoDB Stream"}</span>
        <i></i>
        <span>bus:{pipe.targetBus ?? "default"}</span>
        <i></i>
        <span>batch {pipe.batchSize || 1}{pipe.maxBatchingWindow ? ` / ${pipe.maxBatchingWindow}s` : ""}</span>
      </p>
    </div>
    <div class="hero-actions">
      <RcButton onclick={toggle} disabled={toggling}>
        {#if running}<PauseIcon size={12} />Stop{:else}<PlayIcon size={12} />Start{/if}
      </RcButton>
    </div>
  </header>

  <RcPanel title="Pipeline" description="Source → filter → enrichment → target delivery flow." index={0}>
    <div class="flex flex-wrap items-center gap-2">
      {#each stages as stage, idx (stage.role)}
        {#if idx > 0}<ArrowRightIcon size={13} class="text-[var(--text-tertiary)] shrink-0" />{/if}
        <div class="flex flex-col gap-0.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-element)] px-3 py-2 min-w-[140px]">
          <span class="text-[10px] font-medium uppercase tracking-wide text-[var(--text-tertiary)]">{stage.role}</span>
          {#if stage.href}
            <a href={stage.href} class="inline-flex items-center gap-1 font-mono text-[12px] text-[var(--text-primary)] hover:underline">{stage.label}<ArrowUpRightIcon size={10} /></a>
          {:else}
            <span class="font-mono text-[12px] text-[var(--text-primary)]">{stage.label}</span>
          {/if}
          <span class="text-[10.5px] text-[var(--text-secondary)]">{stage.sub}</span>
        </div>
      {/each}
    </div>

    <div class="grid grid-cols-4 gap-2 mt-3">
      {#each [
        { label: "Received", val: pipe.receivedCount, tone: "" },
        { label: "Filtered", val: pipe.filteredCount, tone: "" },
        { label: "Delivered", val: pipe.deliveredCount, tone: "text-[var(--accent-green)]" },
        { label: "Failed", val: pipe.failedCount, tone: pipe.failedCount > 0 ? "text-[var(--accent-red)]" : "" },
      ] as stat (stat.label)}
        <div class="rounded-lg border border-[var(--border-subtle)] px-2.5 py-2">
          <div class="text-[10px] uppercase tracking-wide text-[var(--text-tertiary)]">{stat.label}</div>
          <div class="font-mono text-[14px] font-semibold mt-0.5 {stat.tone || 'text-[var(--text-primary)]'}">{stat.val.toLocaleString()}</div>
        </div>
      {/each}
    </div>

    {#if pipe.lastError}
      <div class="mt-3 rounded-lg border border-[color-mix(in_srgb,var(--accent-red)_40%,transparent)] bg-[color-mix(in_srgb,var(--accent-red)_8%,transparent)] px-3 py-2 font-mono text-[11px] text-[var(--accent-red)]">
        Last error: {pipe.lastError}
      </div>
    {/if}
  </RcPanel>

  {#if pipe.filterPatterns?.length || pipe.inputTemplate}
    <RcPanel title="Filtering & Transformation" index={1}>
      {#if pipe.filterPatterns?.length}
        <div class="mb-3">
          <div class="text-[10.5px] font-medium uppercase tracking-wide text-[var(--text-tertiary)] mb-1.5">Filter patterns (OR)</div>
          <div class="space-y-1.5">
            {#each pipe.filterPatterns as pat, i (i)}
              <pre class="overflow-x-auto rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-element)] p-2.5 font-mono text-[11px] text-[var(--text-primary)]">{pat}</pre>
            {/each}
          </div>
        </div>
      {/if}
      {#if pipe.inputTemplate}
        <div>
          <div class="text-[10.5px] font-medium uppercase tracking-wide text-[var(--text-tertiary)] mb-1.5">Input template</div>
          <pre class="overflow-x-auto rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-element)] p-2.5 font-mono text-[11px] text-[var(--text-primary)]">{pipe.inputTemplate}</pre>
        </div>
      {/if}
    </RcPanel>
  {/if}

  <RcPanel title="Configuration" index={2}>
    {#snippet actions()}
      <RcButton variant="ghost" small onclick={() => copier.copy(pipe.arn, "arn")}>
        {#if copier.copied === "arn"}<CheckIcon size={11} />Copied{:else}<CopyIcon size={11} />ARN{/if}
      </RcButton>
    {/snippet}
    <RcKv items={[
      ...(pipe.description ? [{ label: "Description", value: pipe.description }] : []),
      { label: "Source ARN", value: pipe.source, mono: true },
      { label: "Target ARN", value: pipe.target, mono: true },
      { label: "Target source", value: pipe.targetSource || `Pipe ${pipe.name}`, mono: true },
      { label: "Detail type", value: pipe.targetDetailType || "Event from aws:dynamodb", mono: true },
      ...(pipe.deadLetterArn ? [{ label: "Dead-letter queue", value: pipe.deadLetterArn, mono: true }] : []),
      ...(pipe.logGroup ? [{ label: "Log group", value: `${pipe.logGroup} (${pipe.logLevel ?? "INFO"})`, mono: true }] : []),
      ...(pipe.lastDeliveredAt ? [{ label: "Last delivered", value: `${timeAgo(pipe.lastDeliveredAt)} · ${formatDate(pipe.lastDeliveredAt)}` }] : []),
      { label: "Modified", value: formatDate(pipe.lastModifiedTime) },
      { label: "ARN", value: pipe.arn, mono: true, dim: true },
    ]} />
    <div class="flex items-center justify-end gap-1.5 mt-3.5 text-[11.5px] text-[var(--text-secondary)]">
      {#if pipe.logGroup}
        <a href="#logs?group={encodeURIComponent(pipe.logGroup)}" class="mr-auto inline-flex items-center gap-1 text-[11.5px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:underline">
          View pipe logs<ArrowUpRightIcon size={11} />
        </a>
      {/if}
      {#if confirmDelete}
        <span class="mr-auto">Delete pipe <code class="font-mono text-[11px]">{pipe.name}</code>?</span>
        <RcButton variant="ghost" small onclick={() => (confirmDelete = false)}>Keep</RcButton>
        <RcButton variant="danger" small onclick={ondelete}><TrashIcon size={11} />Delete</RcButton>
      {:else}
        <RcButton variant="ghost" small onclick={() => (confirmDelete = true)}><TrashIcon size={11} />Delete pipe</RcButton>
      {/if}
    </div>
  </RcPanel>
</div>
