<script lang="ts">
  import { onMount, type Snippet } from "svelte";

  let { storageKey, defaultWidth = 260, min = 220, max = 560, wideWidth = 420, collapsible = false, onToggleCollapse, children }: {
    storageKey: string; defaultWidth?: number; min?: number; max?: number; wideWidth?: number;
    collapsible?: boolean; onToggleCollapse?: () => void; children?: Snippet;
  } = $props();

  let width = $state(260), dragging = $state(false), releaseToCollapse = $state(false), handleY = $state<number | null>(null);
  const clamp = (w: number) => Math.round(Math.min(max, Math.max(min, w)));
  const expanded = $derived(width > defaultWidth + 8);
  const commit = (w: number) => { width = clamp(w); localStorage.setItem(storageKey, String(width)); };
  const toggle = () => commit(expanded ? defaultWidth : wideWidth);

  onMount(() => {
    width = clamp(Number(localStorage.getItem(storageKey)) || defaultWidth);
    return () => document.body.classList.remove("is-resizing");
  });

  function onPointerDown(e: PointerEvent) {
    if (e.button !== 0) return;
    e.preventDefault();
    const h = e.currentTarget as HTMLElement, startX = e.clientX, startW = width;
    h.setPointerCapture(e.pointerId);
    dragging = true; releaseToCollapse = false; document.body.classList.add("is-resizing");
    const move = (ev: PointerEvent) => {
      const next = startW + ev.clientX - startX;
      if (collapsible && next < min - 40) releaseToCollapse = true;
      else { releaseToCollapse = false; width = clamp(next); }
    };
    const up = () => {
      dragging = false; document.body.classList.remove("is-resizing");
      if (collapsible && releaseToCollapse) { releaseToCollapse = false; onToggleCollapse?.(); } else commit(width);
      h.removeEventListener("pointermove", move); h.removeEventListener("pointerup", up); h.removeEventListener("pointercancel", up);
    };
    h.addEventListener("pointermove", move); h.addEventListener("pointerup", up); h.addEventListener("pointercancel", up);
  }

  function trackHandle(e: PointerEvent) {
    const r = (e.currentTarget as HTMLElement).getBoundingClientRect(), inset = Math.min(28, r.height / 2);
    handleY = Math.max(inset, Math.min(r.height - inset, e.clientY - r.top));
  }

  function onKeydown(e: KeyboardEvent) {
    const step = e.shiftKey ? 60 : 20;
    if (e.key === "ArrowLeft") { if (collapsible && width <= min) onToggleCollapse?.(); else commit(width - step); }
    else if (e.key === "ArrowRight") commit(width + step);
    else if (e.key === "Enter" || e.key === " ") toggle();
    else return;
    e.preventDefault();
  }
</script>

<aside class="rc-aside" class:dragging style:--aside-w="{width}px">
  <div class="body">{@render children?.()}</div>
  <!-- svelte-ignore a11y_no_noninteractive_tabindex, a11y_no_noninteractive_element_interactions -->
  <div class="handle" role="separator" aria-orientation="vertical" aria-label="Resize list. Use arrow keys to resize, Enter or Space to {expanded ? 'collapse' : 'expand'}." aria-valuenow={width} aria-valuemin={min} aria-valuemax={max} aria-valuetext="{width}px" tabindex="0" title="Drag to resize · double-click to {expanded ? 'collapse' : 'expand'}" onpointerdown={onPointerDown} onpointermove={trackHandle} ondblclick={toggle} onkeydown={onKeydown}>
    <div class="line"></div>
    <div class="pill" style:top={handleY === null ? undefined : `${handleY}px`}></div>
    {#if dragging}<div class="badge" class:collapse-hint={releaseToCollapse} style:top={handleY === null ? undefined : `${handleY}px`}>{releaseToCollapse ? "Release to collapse" : `${width}px`}</div>{/if}
  </div>
</aside>

<style>
  .rc-aside { position: sticky; top: 0; align-self: start; display: flex; width: var(--aside-w); max-height: calc(100vh - 140px); transition: width 180ms var(--ease-snappy); }
  .body { flex: 1; min-width: 0; overflow-y: auto; padding-right: 2px; }
  .handle { position: absolute; top: 0; bottom: 0; right: -11px; width: 22px; cursor: col-resize; z-index: 10; touch-action: none; }
  .dragging { transition: none; user-select: none; }
  .line { position: absolute; top: 8px; bottom: 8px; left: 14px; width: 1px; background: transparent; pointer-events: none; transition: background 120ms ease; }
  .handle:hover .line { background: var(--border-default); }
  .dragging .line { background: var(--text-tertiary); }
  .handle:focus-visible { outline: none; }
  .handle:focus-visible .line { background: var(--border-focus); }
  .pill { position: absolute; left: 7px; top: 50%; transform: translateY(-50%) scale(0.95); width: 4px; height: 44px; border-radius: 9999px; background: var(--text-tertiary); opacity: 0; pointer-events: none; transition: opacity 140ms ease, transform 140ms ease; }
  .handle:hover .pill, .dragging .pill, .handle:focus-visible .pill { opacity: 1; transform: translateY(-50%) scale(1); }
  .dragging .pill { background: var(--text-primary); }
  .badge { position: absolute; left: 24px; top: 50%; transform: translateY(-50%); background: var(--bg-element); border: 1px solid var(--border-default); color: var(--text-primary); font: 10.5px var(--font-mono, ui-monospace, monospace); padding: 2px 7px; border-radius: 6px; pointer-events: none; white-space: nowrap; z-index: 10; }
  .badge.collapse-hint { background: var(--accent-red, #fb7185); color: #ffffff; border-color: var(--accent-red, #fb7185); font-weight: 500; }
  @media (max-width: 900px) { .rc-aside { position: static; width: auto; max-height: 260px; } .handle { display: none; } }
</style>
