<script lang="ts">
  let { text, html = null, contentClass = "", maxHeightClass = "" }: {
    text: string; html?: string | null; contentClass?: string; maxHeightClass?: string;
  } = $props();

  const LINE_HEIGHT = 18;
  const VIRTUALIZE_LINES = 400;
  const HUGE_CHARS = 50_000;
  const OVERSCAN = 12;
  const baseClass = "overflow-auto focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring bg-[var(--code-bg)] font-mono leading-relaxed";

  const lines = $derived(text ? text.split("\n") : [""]);
  const htmlLines = $derived(html ? html.split("\n") : null);
  const lineCount = $derived(lines.length);
  const virtualize = $derived(lineCount > VIRTUALIZE_LINES);
  const hugePlain = $derived(!virtualize && text.length > HUGE_CHARS);
  const scrollerMaxH = $derived(virtualize || hugePlain ? maxHeightClass || "max-h-[60vh]" : maxHeightClass);
  const staticClass = $derived(`${baseClass} px-3 py-3 ${hugePlain ? "whitespace-pre" : "whitespace-pre-wrap break-all"} ${contentClass} ${scrollerMaxH}`);

  let scrollEl = $state<HTMLDivElement | null>(null);
  let viewportH = $state(0);
  let scrollTop = $state(0);

  const visibleRows = $derived(Math.max(1, Math.ceil((viewportH || 360) / LINE_HEIGHT)));
  const startIndex = $derived(Math.max(0, Math.floor(scrollTop / LINE_HEIGHT) - OVERSCAN));
  const endIndex = $derived(Math.min(lineCount, startIndex + visibleRows + OVERSCAN * 2));
  const windowLines = $derived(lines.slice(startIndex, endIndex));

  let ticking = false;
  function onScroll() {
    if (ticking || !scrollEl) return;
    ticking = true;
    requestAnimationFrame(() => { if (scrollEl) scrollTop = scrollEl.scrollTop; ticking = false; });
  }
</script>

{#if virtualize}
  <div class="relative">
    <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
    <div bind:this={scrollEl} bind:clientHeight={viewportH} onscroll={onScroll} tabindex="0" role="region" aria-label="Code viewer" class="{baseClass} {contentClass} {scrollerMaxH}">
      <div class="relative" style="height:{lineCount * LINE_HEIGHT}px">
        <div class="absolute left-0 top-0 will-change-transform" style="transform:translateY({startIndex * LINE_HEIGHT}px)">
          {#each windowLines as line, i (startIndex + i)}
            <div class="whitespace-pre px-3" style="height:{LINE_HEIGHT}px;line-height:{LINE_HEIGHT}px">{#if htmlLines && htmlLines[startIndex + i] !== undefined}{@html htmlLines[startIndex + i]}{:else}{line}{/if}</div>
          {/each}
        </div>
      </div>
    </div>
    <div class="pointer-events-none absolute bottom-1.5 right-2 rounded border border-border/60 bg-background/80 px-1.5 py-0.5 text-[10px] font-mono text-muted-foreground/70 backdrop-blur-sm">
      {lineCount.toLocaleString()} lines{html ? "" : " · plain"}
    </div>
  </div>
{:else if html}
  <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
  <div tabindex="0" role="region" aria-label="Code viewer" class={staticClass}>{@html html}</div>
{:else}
  <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
  <pre tabindex="0" role="region" aria-label="Code viewer" class={staticClass}>{text}</pre>
{/if}
