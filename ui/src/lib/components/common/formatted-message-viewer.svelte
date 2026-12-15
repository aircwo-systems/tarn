<script lang="ts">
  import { CaretDownIcon, CheckIcon, CopySimpleIcon } from "phosphor-svelte";
  import VirtualizedCode from "#lib/components/common/virtualized-code.svelte";
  import { createCopier } from "#lib/clipboard.svelte";
  import { highlightSearchText } from "#lib/json-format";

  let {
    raw, formatted = null, formattedHtml = null, formattedLabel = "Formatted", rawLabel = "Raw",
    formattedOpenByDefault = true, rawOpenByDefault = false, variant = "expanders",
    formattedContentClass = "text-[12px] text-foreground", rawContentClass = "text-[11px] text-muted-foreground",
    formattedMaxHeightClass = "max-h-[55vh]", rawMaxHeightClass = "max-h-[40vh]", highlightPattern = "",
  }: {
    raw: string; formatted?: string | null; formattedHtml?: string | null; formattedLabel?: string; rawLabel?: string;
    formattedOpenByDefault?: boolean; rawOpenByDefault?: boolean; variant?: "expanders" | "tabs";
    formattedContentClass?: string; rawContentClass?: string; formattedMaxHeightClass?: string; rawMaxHeightClass?: string;
    highlightPattern?: string;
  } = $props();

  const copier = createCopier();
  let formattedExpanded = $state(true);
  let rawExpanded = $state(false);
  let activeView = $state<"formatted" | "raw">("formatted");

  const hasFormatted = $derived(!!((formattedHtml && formattedHtml.trim()) || (formatted && formatted.trim())));
  const rawHtml = $derived(highlightPattern.trim() ? highlightSearchText(raw, highlightPattern) : null);

  $effect(() => {
    void raw; void formatted; void formattedHtml;
    copier.reset();
    formattedExpanded = formattedOpenByDefault;
    rawExpanded = rawOpenByDefault;
    activeView = hasFormatted ? "formatted" : "raw";
  });

  const copyCurrent = () => {
    const content = variant === "tabs" && activeView === "raw" ? raw : (formatted ?? raw);
    if (content.trim()) void copier.copy(content, "content");
  };

  const tabBtnClass = (active: boolean) =>
    `relative inline-flex h-full items-center justify-center px-0 py-0.5 text-sm font-medium whitespace-nowrap transition-colors outline-none after:absolute after:inset-x-0 after:bottom-[-5px] after:h-0.5 after:bg-foreground after:transition-opacity ${
      active
        ? "text-foreground after:opacity-100"
        : "text-foreground/60 hover:text-foreground dark:text-muted-foreground dark:hover:text-foreground after:opacity-0"
    }`;
</script>

{#snippet copyBtn(titleText: string)}
  {@const ok = copier.copied === "content"}
  <button type="button" class="absolute right-2 top-2 z-10 inline-flex h-8 items-center gap-1.5 rounded-md border border-border/80 bg-background/90 px-2 text-[11px] text-muted-foreground opacity-0 shadow-sm backdrop-blur-sm transition-all duration-200 hover:bg-background-subtle hover:text-foreground group-hover:opacity-100 focus-visible:opacity-100" onclick={copyCurrent} title={ok ? "Copied" : titleText} aria-label="{ok ? titleText.replace('Copy', 'Copied') : titleText} content">
    <span class="relative flex h-3.5 w-3.5 items-center justify-center">
      <span class="absolute transition-all duration-200 {ok ? 'scale-75 opacity-0' : 'scale-100 opacity-100'}"><CopySimpleIcon size={13} /></span>
      <span class="absolute transition-all duration-200 {ok ? 'scale-100 opacity-100' : 'scale-75 opacity-0'}"><CheckIcon size={13} /></span>
    </span>
    <span>{ok ? "Copied" : "Copy"}</span>
  </button>
{/snippet}

{#if variant === "tabs"}
  <div class="overflow-hidden rounded-md border border-border/70">
    {#if hasFormatted}
      <div class="border-b border-border/70 bg-background/35 px-3 py-2">
        <div role="tablist" class="inline-flex h-8 items-center gap-3">
          {#each [["formatted", formattedLabel], ["raw", rawLabel]] as const as [id, label]}
            <button
              type="button"
              role="tab"
              aria-selected={activeView === id}
              data-state={activeView === id ? "active" : "inactive"}
              class={tabBtnClass(activeView === id)}
              onclick={() => (activeView = id)}
            >{label}</button>
          {/each}
        </div>
      </div>
    {/if}
    <div class="group relative">
      {@render copyBtn("Copy")}
      {#if !hasFormatted || activeView === "raw"}
        <VirtualizedCode text={raw} html={rawHtml} contentClass={rawContentClass} maxHeightClass={rawMaxHeightClass} />
      {:else}
        <VirtualizedCode text={formatted ?? raw} html={formattedHtml} contentClass={formattedContentClass} maxHeightClass={formattedMaxHeightClass} />
      {/if}
    </div>
  </div>
{:else}
  {#if hasFormatted}
    <div class="mb-2 overflow-hidden rounded-md border border-border/70">
      <button type="button" onclick={() => (formattedExpanded = !formattedExpanded)} class="flex w-full items-center justify-between bg-background/35 px-3 py-2 text-[11px] text-muted-foreground transition-colors hover:bg-background-subtle hover:text-foreground">
        <span class="flex items-center gap-2 font-medium"><span class="h-1.5 w-1.5 rounded-full bg-accent/80 shrink-0"></span>{formattedLabel}</span>
        <CaretDownIcon size={11} class="transition-transform duration-150 {formattedExpanded ? 'rotate-180' : ''}" />
      </button>
      {#if formattedExpanded}
        <div class="group relative border-t border-border">
          {@render copyBtn("Copy formatted")}
          <VirtualizedCode text={formatted ?? raw} html={formattedHtml} contentClass={formattedContentClass} maxHeightClass={formattedMaxHeightClass} />
        </div>
      {/if}
    </div>
  {/if}
  <div class="rounded-md border border-border overflow-hidden">
    <button type="button" onclick={() => (rawExpanded = !rawExpanded)} class="flex w-full items-center justify-between bg-background/35 px-3 py-2 text-[11px] text-muted-foreground transition-colors hover:bg-background-subtle hover:text-foreground">
      <span class="flex items-center gap-2 font-medium"><span class="h-1.5 w-1.5 rounded-full bg-text-faint/50 shrink-0"></span>{rawLabel}</span>
      <CaretDownIcon size={11} class="transition-transform duration-150 {rawExpanded ? 'rotate-180' : ''}" />
    </button>
    {#if rawExpanded}
      <div class="border-t border-border"><VirtualizedCode text={raw} html={rawHtml} contentClass={rawContentClass} maxHeightClass={rawMaxHeightClass} /></div>
    {/if}
  </div>
{/if}
