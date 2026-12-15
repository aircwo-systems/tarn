<script lang="ts" generics="T">
  import { onMount, type Snippet } from "svelte";
  import { MagnifyingGlassIcon, SidebarSimpleIcon } from "phosphor-svelte";
  import SectionHeader from "./section-header.svelte";
  import RcResizableAside from "#lib/components/rack/rc-resizable-aside.svelte";
  import { getDashboard, getDashboardFilters } from "#lib/state.svelte";
  import { handleArrowNav, readBoolLS, writeBoolLS } from "#lib/section-helpers";

  let {
    title,
    description,
    slug,
    sidebarCollapsed = false,
    onToggleSidebar = () => {},
    items,
    totalCount,
    selectedId,
    getId,
    onSelect,
    query = $bindable(""),
    searchPlaceholder = "Filter...",
    showHeaderFilter = true,
    showTagFilter = true,
    collapsible = true,
    listLabel = "List",
    overviewLabel = "Overview",
    switcherLabel = "Switcher",
    skeletonCount = 5,
    empty,
    loading,
    class: className = "",
    headerActions,
    toolbarStats,
    chip,
    chipTitle,
    list,
    row,
    emptyState,
    detail,
    extra,
  }: {
    title: string;
    description: string;
    slug: string;
    sidebarCollapsed?: boolean;
    onToggleSidebar?: () => void;
    items: T[];
    totalCount?: number;
    selectedId: string | null;
    getId: (item: T) => string;
    onSelect: (id: string, item: T) => void;
    query?: string;
    searchPlaceholder?: string;
    showHeaderFilter?: boolean;
    showTagFilter?: boolean;
    collapsible?: boolean;
    listLabel?: string;
    overviewLabel?: string;
    switcherLabel?: string;
    skeletonCount?: number;
    empty?: boolean;
    loading?: boolean;
    class?: string;
    headerActions?: Snippet;
    toolbarStats?: Snippet;
    chip?: Snippet<[T, boolean]>;
    chipTitle?: (item: T) => string;
    list?: Snippet<[{ onKeydown: (e: KeyboardEvent) => void; toggleListCollapse: () => void }]>;
    row?: Snippet<[T, boolean]>;
    emptyState?: Snippet;
    detail?: Snippet;
    extra?: Snippet;
  } = $props();

  const dashboard = getDashboard();
  const filters = getDashboardFilters();
  const collapseKey = $derived(`tarn-${slug}-list-collapsed`);
  const widthKey = $derived(`tarn-${slug}-list-width`);
  const isLoading = $derived(loading ?? (dashboard.loading && !dashboard.data));
  const isEmpty = $derived(empty ?? items.length === 0);
  const badgeCount = $derived(totalCount ?? items.length);

  let listCollapsed = $state(false);
  function toggleListCollapse() {
    listCollapsed = !listCollapsed;
    writeBoolLS(collapseKey, listCollapsed);
  }
  const onKeydown = (e: KeyboardEvent) => handleArrowNav(e, items, selectedId, getId, onSelect);
  const onChipKeydown = (e: KeyboardEvent) => handleArrowNav(e, items, selectedId, getId, onSelect, true);
  const filterLabel = $derived(searchPlaceholder.replace(/\.\.\.$/, ""));

  onMount(() => {
    if (collapsible) listCollapsed = readBoolLS(collapseKey);
  });
</script>

<div class="sec-shell {className}">
  <SectionHeader {title} {description} {sidebarCollapsed} {onToggleSidebar}>
    {#snippet actions()}
      {#if showHeaderFilter}
        <div class="header-filter">
          <MagnifyingGlassIcon size={12} />
          <input placeholder={searchPlaceholder} bind:value={query} aria-label={filterLabel} />
          {#if query}
            <button type="button" class="clear-query-btn" onclick={() => (query = "")} aria-label="Clear filter">&times;</button>
          {/if}
        </div>
      {/if}
      {@render headerActions?.()}
      {#if showTagFilter && filters.tagFilter}
        <span class="sec-filter" title={filters.tagFilter}>Filter <span>{filters.tagFilter}</span></span>
      {/if}
    {/snippet}
  </SectionHeader>

  {#if isLoading}
    <div class="layout">
      <div class="sec-skeleton">
        {#each Array(skeletonCount) as _, i (i)}<span style:--i={i}></span>{/each}
      </div>
    </div>
  {:else if isEmpty}
    <div class="sec-blank">
      {@render emptyState?.()}
    </div>
  {:else}
    <div class="layout" class:list-collapsed={collapsible && listCollapsed}>
      {#if collapsible && listCollapsed}
        <div class="list-toolbar" role="toolbar" aria-label={overviewLabel}>
          <div class="toolbar-leading">
            <button type="button" class="expand-list-btn" onclick={toggleListCollapse} title="Expand {listLabel.toLowerCase()}" aria-label="Expand {listLabel.toLowerCase()}" aria-expanded={false}>
              <SidebarSimpleIcon size={13} weight="fill" />
              <span class="expand-label">{listLabel}</span>
              <span class="count-badge">{badgeCount}</span>
            </button>
            {#if sidebarCollapsed && toolbarStats}
              <span class="toolbar-divider" aria-hidden="true"></span>
              <div class="toolbar-stats">{@render toolbarStats()}</div>
            {/if}
          </div>
          <div class="toolbar-trailing">
            <!-- svelte-ignore a11y_no_static_element_interactions -->
            <div class="chips-row" role="tablist" tabindex="0" aria-label={switcherLabel} onkeydown={onChipKeydown}>
              {#each items as item (getId(item))}
                {@const id = getId(item)}
                {@const isSelected = id === selectedId}
                <button type="button" role="tab" class="item-chip" class:selected={isSelected} aria-selected={isSelected} title={chipTitle?.(item)} onclick={() => onSelect(id, item)}>
                  {#if chip}
                    {@render chip(item, isSelected)}
                  {:else}
                    <span class="chip-name">{id}</span>
                  {/if}
                </button>
              {:else}
                <span class="chips-none">No match for "{query}"</span>
              {/each}
            </div>
          </div>
        </div>
      {:else}
        <RcResizableAside storageKey={widthKey} {collapsible} onToggleCollapse={toggleListCollapse}>
          {#if list}
            {@render list({ onKeydown, toggleListCollapse })}
          {:else}
            <!-- svelte-ignore a11y_no_static_element_interactions -->
            <div class="sec-list" onkeydown={onKeydown}>
              <div class="search-row">
                <label class="sec-search">
                  <MagnifyingGlassIcon size={12} />
                  <input placeholder={filterLabel} bind:value={query} aria-label={filterLabel} />
                  <span class="count">{items.length}</span>
                </label>
                {#if collapsible}
                  <button type="button" class="collapse-list-btn" onclick={toggleListCollapse} title="Collapse {listLabel.toLowerCase()}" aria-label="Collapse {listLabel.toLowerCase()}" aria-expanded={true}>
                    <SidebarSimpleIcon size={13} />
                  </button>
                {/if}
              </div>
              <div class="sec-rows">
                {#each items as item (getId(item))}
                  {@render row?.(item, getId(item) === selectedId)}
                {:else}
                  <p class="sec-none">No match for “{query}”</p>
                {/each}
              </div>
            </div>
          {/if}
        </RcResizableAside>
      {/if}

      {@render detail?.()}
    </div>
  {/if}
  {@render extra?.()}
</div>
