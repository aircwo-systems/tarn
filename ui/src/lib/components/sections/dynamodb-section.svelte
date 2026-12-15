<script lang="ts">
  import { onMount } from "svelte";
  import { matchesResourceFilter } from "#lib/filter-utils";
  import { ArrowSquareOutIcon, DatabaseIcon, MagnifyingGlassIcon, SidebarSimpleIcon } from "phosphor-svelte";
  import ResourceSection from "./resource-section.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import RcListRow from "#lib/components/rack/rc-list-row.svelte";
  import DynamoTableDetail, { type DynamoSubTab } from "#lib/components/dynamodb/dynamodb-table-detail.svelte";
  import { hashParams, replaceHash } from "#lib/section-helpers";
  import { getAccountSettings, getDashboard, getDashboardFilters } from "#lib/state.svelte";

  let { sidebarCollapsed = false, popout = false, onToggleSidebar = () => {}, onNavigate = (_tab: string) => {} }: {
    sidebarCollapsed?: boolean;
    popout?: boolean;
    onToggleSidebar?: () => void;
    onNavigate?: (tab: string) => void;
  } = $props();

  const dashboard = getDashboard();
  const filters = getDashboardFilters();
  const accountSettings = getAccountSettings();

  const tables = $derived((dashboard.data?.dynamodbTables ?? []).filter(() => matchesResourceFilter("dynamodb", filters.tagFilter)));
  const streams = $derived((dashboard.data?.dynamodbStreams ?? []).filter(() => matchesResourceFilter("dynamodb", filters.tagFilter)));
  const config = $derived(dashboard.data?.config ?? null);
  const streamEnabledCount = $derived(tables.filter((t) => t.streamEnabled).length);
  const totalItems = $derived(tables.reduce((acc, t) => acc + (t.itemCount ?? 0), 0));

  let selectedTableName = $state<string | null>(null);
  let activeSubTab = $state<DynamoSubTab>("overview");
  let query = $state("");

  const selected = $derived(tables.find((t) => t.name === selectedTableName) ?? tables[0] ?? null);
  const visible = $derived.by(() => {
    const q = query.trim().toLowerCase();
    return q ? tables.filter((t) => [t.name, t.status, t.keySchema, t.billingMode ?? ""].join(" ").toLowerCase().includes(q)) : tables;
  });
  const selectedStreams = $derived(selected ? streams.filter((s) => s.tableName === selected.name) : []);

  const normalizeSubTab = (raw: string | null): DynamoSubTab => (raw === "items" || raw === "streams" || raw === "integrations" ? raw : "overview");

  function hashSuffix(): string {
    const sp = new URLSearchParams();
    const name = selected?.name ?? selectedTableName;
    if (name) sp.set("table", name);
    if (activeSubTab !== "overview") sp.set("tab", activeSubTab);
    return sp.toString() ? `?${sp.toString()}` : "";
  }

  function syncHash(name: string | null, tab: DynamoSubTab) {
    if (name) replaceHash("dynamodb", { table: name, tab: tab !== "overview" ? tab : null });
  }

  function select(name: string) {
    selectedTableName = name;
    syncHash(name, activeSubTab);
  }

  function selectSubTab(tab: DynamoSubTab) {
    activeSubTab = tab;
    syncHash(selected?.name ?? selectedTableName, tab);
  }

  function openPopout() {
    const params = new URLSearchParams({ popout: "dynamodb", account: accountSettings.activeAccountId });
    const url = `${window.location.pathname}?${params.toString()}#dynamodb${hashSuffix()}`;
    window.open(url, `tarn-dynamodb-${accountSettings.activeAccountId}`, "popup=yes,width=1280,height=860,menubar=no,toolbar=no,location=yes,resizable=yes,scrollbars=yes")?.focus();
  }

  function indexLabel(table: { localIndexes: number; globalIndexes: number }) {
    const total = table.localIndexes + table.globalIndexes;
    return total === 0 ? "no indexes" : `${total} index${total === 1 ? "" : "es"}`;
  }

  function readRouteFromHash() {
    const qs = hashParams();
    const table = qs.get("table");
    if (table) selectedTableName = table;
    activeSubTab = normalizeSubTab(qs.get("tab"));
  }

  onMount(() => {
    readRouteFromHash();
    window.addEventListener("hashchange", readRouteFromHash);
    return () => window.removeEventListener("hashchange", readRouteFromHash);
  });
</script>

{#snippet emptyContent()}
  <h2>No DynamoDB tables yet</h2>
  <p>Create one with the AWS SDK, AWS CLI, or your IaC, and it shows up here.</p>
{/snippet}

{#snippet detailView()}
  {#if selected}
    {#key selected.name}
      <DynamoTableDetail table={selected} streams={selectedStreams} {config} {activeSubTab} {popout} onSelectSubTab={selectSubTab} onPopout={openPopout} {onNavigate} />
    {/key}
  {/if}
{/snippet}

{#if popout}
  <div class="sec-shell popout">
    <header class="popout-bar">
      <div class="popout-brand">
        <DatabaseIcon size={15} />
        <span class="popout-title">DynamoDB Viewer</span>
        <span class="account-badge" title="Active Tarn account">{accountSettings.activeAccountId}</span>
      </div>
      <div class="popout-controls">
        {#if tables.length > 0}
          <label class="popout-select">
            <span>Table</span>
            <select value={selected?.name ?? ""} onchange={(e) => select((e.currentTarget as HTMLSelectElement).value)}>
              {#each tables as t (t.name)}<option value={t.name}>{t.name} ({t.itemCount.toLocaleString("en-GB")} items)</option>{/each}
            </select>
          </label>
        {/if}
        <RcButton small variant="ghost" onclick={() => onNavigate(`dynamodb${hashSuffix()}`)}><ArrowSquareOutIcon size={12} /> Full dashboard</RcButton>
      </div>
    </header>
    {#if dashboard.loading && !dashboard.data}
      <div class="layout popout-layout"><div class="sec-skeleton">{#each Array(5) as _, i (i)}<span style:--i={i}></span>{/each}</div></div>
    {:else if tables.length === 0}
      <div class="sec-blank">{@render emptyContent()}</div>
    {:else}
      <div class="layout popout-layout">{@render detailView()}</div>
    {/if}
  </div>
{:else}
  <ResourceSection
    class="dynamo-sec"
    title="DynamoDB"
    description="{tables.length} table{tables.length === 1 ? '' : 's'} · {streams.length} stream{streams.length === 1 ? '' : 's'} · {streamEnabledCount} streaming"
    chipTitle={(t) => `${t.name} (${t.status} · ${t.itemCount.toLocaleString("en-GB")} items)`} slug="dynamodb"
    {sidebarCollapsed}
    {onToggleSidebar}
    items={visible}
    totalCount={tables.length}
    empty={tables.length === 0}
    selectedId={selected?.name ?? null}
    getId={(t) => t.name}
    onSelect={(name) => select(name)}
    bind:query
    searchPlaceholder="Filter tables..."
    showTagFilter={false}
    listLabel="Table list"
    overviewLabel="Tables overview"
    switcherLabel="Table switcher"
    skeletonCount={5}
  >
    {#snippet headerActions()}
      <RcButton small onclick={openPopout} title="Open DynamoDB viewer in a pop-out window"><ArrowSquareOutIcon size={12} />Pop out</RcButton>
    {/snippet}

    {#snippet toolbarStats()}
      <span class="toolbar-stat" title="{totalItems.toLocaleString('en-GB')} total items"><span class="status-dot green"></span><span>{totalItems.toLocaleString("en-GB")} items</span></span>
      {#if streamEnabledCount > 0}
        <span class="toolbar-stat" title="{streamEnabledCount} streaming tables"><span class="status-dot purple"></span><span>{streamEnabledCount} streaming</span></span>
      {/if}
    {/snippet}

    {#snippet chip(table)}
      <span class="chip-dot" style:background={table.status.toLowerCase() === "active" ? "var(--accent-green, #10b981)" : "var(--accent-amber, #f59e0b)"}></span>
      <span class="chip-name">{table.name}</span>
      <span class="chip-badge">{table.itemCount.toLocaleString("en-GB")} items</span>
    {/snippet}

    {#snippet list({ onKeydown, toggleListCollapse })}
      <!-- svelte-ignore a11y_no_static_element_interactions -->
      <div class="sec-list" onkeydown={onKeydown}>
        <div class="list-intro">
          <div><span class="eyebrow">Tables</span><p>Keys, indexes, and stream state.</p></div>
          <span class="list-count">{tables.length}</span>
        </div>
        <div class="search-row">
          <label class="sec-search">
            <MagnifyingGlassIcon size={12} />
            <input placeholder="Filter tables" bind:value={query} aria-label="Filter tables" />
            <span class="count">{visible.length}</span>
          </label>
          <button type="button" class="collapse-list-btn" onclick={toggleListCollapse} title="Collapse table list" aria-label="Collapse table list">
            <SidebarSimpleIcon size={13} />
          </button>
        </div>
        <div class="sec-rows">
          {#each visible as table (table.name)}
            <RcListRow mono title={table.name} sub={`${table.keySchema} · ${indexLabel(table)}`} selected={table.name === selected?.name} onclick={() => select(table.name)}>
              {#snippet trailing()}
                <span class="row-meta">
                  <span class="status" data-state={table.status.toLowerCase()}>{table.status.toLowerCase()}</span>
                  {#if table.streamEnabled}<span class="stream-dot" role="img" aria-label="Stream enabled" title="Stream enabled"></span>{/if}
                  <span class="item-count" title={`${table.itemCount.toLocaleString("en-GB")} items`}>{table.itemCount.toLocaleString("en-GB")}</span>
                </span>
              {/snippet}
            </RcListRow>
          {:else}
            <p class="sec-none">No match for “{query}”</p>
          {/each}
        </div>
      </div>
    {/snippet}

    {#snippet emptyState()}{@render emptyContent()}{/snippet}
    {#snippet detail()}{@render detailView()}{/snippet}
  </ResourceSection>
{/if}

<style>
  :global(.dynamo-sec > .layout) { max-width: 1380px; }
  .popout-bar { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; padding: 0 0 12px; border-bottom: 1px solid var(--border-subtle); }
  .popout-brand { display: flex; align-items: center; gap: 8px; color: var(--text-primary); }
  .popout-title { font-size: 13.5px; font-weight: 600; }
  .account-badge { padding: 2px 7px; border-radius: 5px; background: var(--bg-element); border: 1px solid var(--border-subtle); font: 11px var(--font-mono, ui-monospace, monospace); color: var(--text-secondary); }
  .popout-controls { display: flex; align-items: center; gap: 10px; }
  .popout-select { display: inline-flex; align-items: center; gap: 6px; font-size: 11px; color: var(--text-tertiary); }
  .popout-select select { height: 28px; padding: 0 8px; border-radius: 6px; border: 1px solid var(--border-subtle); background: var(--bg-element); font: 11.5px var(--font-mono, ui-monospace, monospace); color: var(--text-primary); }
  .popout-layout { grid-template-columns: minmax(0, 1fr); max-width: none; padding-top: 14px; }
  .list-intro { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; padding: 1px 10px 3px; }
  .eyebrow { display: block; font-size: 10px; letter-spacing: 0.08em; text-transform: uppercase; color: var(--text-tertiary); }
  .list-intro p { margin-top: 3px; font-size: 11px; color: var(--text-secondary); }
  .list-count { font: 12px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); }
  .row-meta { display: flex; align-items: center; gap: 7px; }
  .status { font-size: 10px; color: var(--text-tertiary); text-transform: lowercase; }
  .status[data-state="active"] { color: var(--accent-green); }
  .status[data-state="creating"], .status[data-state="updating"] { color: var(--accent-amber); }
  .status[data-state="failed"], .status[data-state="error"] { color: var(--accent-red); }
  .stream-dot { width: 5px; height: 5px; border-radius: 50%; background: var(--topology-dynamodb); box-shadow: 0 0 0 2px color-mix(in srgb, var(--topology-dynamodb) 16%, transparent); }
  .item-count { font: 10.5px var(--font-mono, ui-monospace, monospace); font-variant-numeric: tabular-nums; color: var(--text-tertiary); }
</style>
