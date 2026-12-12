<script lang="ts">
  import type { Snippet } from "svelte";

  let { title, description = "", id, index = 0, actions, children }: {
    title?: string; description?: string; id?: string; index?: number; actions?: Snippet; children?: Snippet;
  } = $props();
</script>

<section {id} class="rc-panel" style:--i={index}>
  {#if title || actions}
    <header>
      <div class="head">{#if title}<h2>{title}</h2>{/if}{#if description}<p>{description}</p>{/if}</div>
      {#if actions}<div class="actions">{@render actions()}</div>{/if}
    </header>
  {/if}
  {@render children?.()}
</section>

<style>
  .rc-panel { scroll-margin-top: 12px; padding: 6px 2px 22px; animation: tarnFadeUp 320ms var(--ease-snappy) both; animation-delay: calc(var(--i, 0) * 30ms); }
  header { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; margin-bottom: 12px; }
  .head { min-width: 0; }
  h2 { font-size: 13px; font-weight: 600; color: var(--text-primary); letter-spacing: -0.01em; }
  p { margin-top: 2px; font-size: 11.5px; color: var(--text-secondary); }
  .actions { display: flex; align-items: center; gap: 6px; flex-shrink: 0; }

  /* Shared detail-view primitives (used by service detail panels) */
  :global(.rc-detail) { display: flex; flex-direction: column; gap: 14px; min-width: 0; }
  :global(.rc-hero) { display: flex; align-items: flex-end; justify-content: space-between; gap: 16px; flex-wrap: wrap; padding: 4px 2px 2px; }
  :global(.rc-hero .identity) { min-width: 0; }
  :global(.rc-hero .title-row) { display: flex; align-items: center; gap: 8px; min-width: 0; flex-wrap: wrap; }
  :global(.rc-hero h1) { font: 600 19px var(--font-mono, ui-monospace, monospace); letter-spacing: -0.02em; color: var(--text-primary); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; min-width: 0; }
  :global(.rc-hero .subline) { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; margin-top: 4px; font-size: 11.5px; color: var(--text-tertiary); min-width: 0; }
  :global(.rc-hero .subline i) { width: 3px; height: 3px; border-radius: 1px; background: var(--border-default); flex-shrink: 0; }
  :global(.rc-hero .hero-actions) { display: flex; gap: 6px; }
  :global(.rc-copyable) { display: inline-flex; align-items: center; gap: 6px; min-width: 0; padding: 1px 4px; margin-left: -4px; border-radius: 6px; font: 11px var(--font-mono, ui-monospace, monospace); color: var(--text-tertiary); }
  :global(.rc-copyable span) { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  :global(.rc-copyable:hover) { color: var(--text-primary); background: var(--bg-element-hover); }
  :global(.rc-stats) { display: grid; grid-template-columns: repeat(var(--cols, 4), minmax(0, 1fr)); gap: 16px; padding: 14px 2px 10px; }
  @media (max-width: 1100px) { :global(.rc-stats) { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
  :global(.rc-split) { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px; }
  :global(.rc-split.single) { grid-template-columns: minmax(0, 1fr); }
  @media (max-width: 1100px) { :global(.rc-split) { grid-template-columns: minmax(0, 1fr); } }
  :global(.rc-empty) { font-size: 11.5px; color: var(--text-tertiary); }
  :global(.rc-note) { padding: 14px 12px; border-radius: 8px; background: var(--bg-app); font-size: 11.5px; color: var(--text-tertiary); }
  :global(.rc-note.err) { color: var(--accent-red); }
  :global(.rc-note code) { font-family: var(--font-mono, ui-monospace, monospace); color: var(--text-secondary); }
  :global(.rc-code) { max-height: 24rem; overflow: auto; padding: 10px 12px; border-radius: 8px; background: var(--bg-app); font: 11.5px/1.6 var(--font-mono, ui-monospace, monospace); color: var(--text-secondary); white-space: pre-wrap; word-break: break-word; }
  :global(.rc-rows) { display: flex; flex-direction: column; gap: 2px; }
  :global(.rc-tags) { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 14px; }
  :global(.rc-tag) { display: inline-flex; align-items: center; gap: 6px; height: 22px; padding: 0 8px; border-radius: 8px; background: var(--bg-element); font: 11px var(--font-mono, ui-monospace, monospace); color: var(--text-primary); }
  :global(.rc-tag span) { color: var(--text-tertiary); }
  :global(.rc-modes) { display: inline-flex; gap: 2px; }
  :global(.rc-modes button) { height: 22px; padding: 0 8px; border-radius: 6px; font-size: 11px; color: var(--text-tertiary); }
  :global(.rc-modes button:hover) { color: var(--text-primary); }
  :global(.rc-modes button.on) { color: var(--text-primary); background: var(--bg-element); }
  :global(.rc-ok) { color: var(--accent-green); }
</style>
