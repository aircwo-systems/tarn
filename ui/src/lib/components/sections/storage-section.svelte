<script lang="ts">
  import { onMount } from "svelte";
  import ResourceSection from "./resource-section.svelte";
  import RcListRow from "#lib/components/rack/rc-list-row.svelte";
  import BucketDetail from "#lib/components/s3/bucket-detail.svelte";
  import { matchesResourceFilter } from "#lib/filter-utils";
  import { hashParams, replaceHash } from "#lib/section-helpers";
  import { getDashboard, getDashboardFilters } from "#lib/state.svelte";
  import { formatBytes } from "#lib/utils";

  let { sidebarCollapsed = false, onToggleSidebar = () => {} }: { sidebarCollapsed?: boolean; onToggleSidebar?: () => void } = $props();

  const dashboard = getDashboard(), filters = getDashboardFilters();
  const buckets = $derived((dashboard.data?.buckets ?? []).filter(() => matchesResourceFilter("bucket", filters.tagFilter)));
  let selectedName = $state<string | null>(null), prefix = $state(""), objectKey = $state<string | null>(null), query = $state("");

  const selected = $derived(buckets.find((b) => b.name === selectedName) ?? buckets[0] ?? null);
  const totalObjects = $derived(buckets.reduce((a, b) => a + (b.objects ?? 0), 0));
  const totalSize = $derived(buckets.reduce((a, b) => a + (b.totalSize ?? 0), 0));
  const visible = $derived.by(() => { const q = query.trim().toLowerCase(); return q ? buckets.filter((b) => b.name.toLowerCase().includes(q)) : buckets; });

  const syncHash = () => replaceHash("storage", { bucket: selected?.name, prefix, key: objectKey });
  const select = (name: string) => { selectedName = name; prefix = ""; objectKey = null; syncHash(); };
  const navigate = (nextPrefix: string, key: string | null) => { selectedName = selected?.name ?? null; prefix = nextPrefix; objectKey = key; syncHash(); };

  onMount(() => {
    const qs = hashParams();
    selectedName = qs.get("bucket"); prefix = qs.get("prefix") ?? ""; objectKey = qs.get("key");
  });
</script>

<ResourceSection title="S3 Storage" description="{buckets.length} bucket{buckets.length === 1 ? '' : 's'} · {totalObjects.toLocaleString('en-GB')} objects · {formatBytes(totalSize)}" chipTitle={(b) => `${b.name} (${b.objects.toLocaleString("en-GB")} objects · ${formatBytes(b.totalSize)})`} slug="storage" {sidebarCollapsed} {onToggleSidebar} showTagFilter={false} items={visible} totalCount={buckets.length} empty={!buckets.length} selectedId={selected?.name ?? null} getId={(b) => b.name} onSelect={(name) => select(name)} bind:query searchPlaceholder="Filter buckets..." listLabel="Bucket list" overviewLabel="Buckets overview" switcherLabel="Bucket switcher">
  {#snippet emptyState()}
    <h2>No buckets yet</h2>
    <p>Create one with <code>tarn s3 mb --name my-bucket</code>, or deploy through your IaC, and it appears here.</p>
  {/snippet}
  {#snippet toolbarStats()}
    <span class="toolbar-stat" title="{totalObjects.toLocaleString('en-GB')} objects"><span class="status-dot blue"></span><span>{totalObjects.toLocaleString('en-GB')} objects</span></span>
    <span class="toolbar-stat" title="{formatBytes(totalSize)} total size"><span class="status-dot green"></span><span>{formatBytes(totalSize)}</span></span>
  {/snippet}
  {#snippet chip(b)}
    <span class="chip-dot" style:background="var(--accent-blue, #3b82f6)"></span>
    <span class="chip-name">{b.name}</span>
    <span class="chip-badge">{formatBytes(b.totalSize)}</span>
  {/snippet}
  {#snippet row(b, isSelected)}
    <RcListRow mono title={b.name} sub="{b.objects.toLocaleString('en-GB')} object{b.objects === 1 ? '' : 's'}" selected={isSelected} onclick={() => select(b.name)}>
      {#snippet trailing()}<span class="font-mono text-[10.5px] tabular-nums text-[var(--text-tertiary)]">{formatBytes(b.totalSize)}</span>{/snippet}
    </RcListRow>
  {/snippet}
  {#snippet detail()}{#if selected}{#key selected.name}<BucketDetail bucket={selected} {prefix} selectedKey={objectKey} onnavigate={navigate} />{/key}{/if}{/snippet}
</ResourceSection>
