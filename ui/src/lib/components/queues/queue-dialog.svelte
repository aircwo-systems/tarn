<script lang="ts">
  import type { Snippet } from "svelte";
  import { XIcon } from "phosphor-svelte";

  let {
    title,
    titleId,
    pill,
    width = "34rem",
    maxHeight = "86vh",
    accent = "green",
    onclose,
    badge,
    children,
    footer,
  }: {
    title: string;
    titleId: string;
    pill: string;
    width?: string;
    maxHeight?: string;
    accent?: "green" | "blue";
    onclose: () => void;
    badge?: Snippet;
    children: Snippet;
    footer: Snippet;
  } = $props();

  const accentVar = $derived(accent === "blue" ? "var(--accent-blue, #60a5fa)" : "var(--accent-green, #10b981)");
</script>

<svelte:window onkeydown={(e) => e.key === "Escape" && onclose()} />

<div class="q-overlay" onclick={onclose} role="presentation"></div>

<div class="q-dialog" role="dialog" aria-modal="true" aria-labelledby={titleId} style:--w={width} style:--mh={maxHeight} style:--q-accent={accentVar}>
  <div class="q-head">
    <div class="q-title">
      <h2 id={titleId}>{title}</h2>
      <span class="q-pill">{pill}</span>
      {@render badge?.()}
    </div>
    <button type="button" class="q-close" onclick={onclose} aria-label="Close dialog"><XIcon size={14} /></button>
  </div>
  <div class="q-body">{@render children()}</div>
  <div class="q-foot">{@render footer()}</div>
</div>

<style>
  .q-overlay { position: fixed; inset: 0; z-index: 70; background: rgb(0 0 0 / 0.45); backdrop-filter: blur(1px); }
  .q-dialog { position: fixed; z-index: 75; left: 50%; top: 50%; transform: translate(-50%, -50%); width: min(var(--w), 94vw); max-height: var(--mh); display: flex; flex-direction: column; border-radius: 12px; border: 1px solid var(--border-default); background: var(--bg-app); box-shadow: 0 24px 64px rgb(0 0 0 / 0.4); }
  .q-head { display: flex; align-items: center; justify-content: space-between; padding: 12px 16px; border-bottom: 1px solid var(--border-subtle); }
  .q-title { display: flex; align-items: center; gap: 8px; min-width: 0; }
  .q-head h2 { font-size: 14px; font-weight: 600; color: var(--text-primary); }
  .q-pill { font-family: var(--font-mono, ui-monospace, monospace); font-size: 11px; color: var(--text-secondary); background: var(--bg-element); padding: 2px 7px; border-radius: 6px; border: 1px solid var(--border-subtle); }
  .q-close { display: inline-flex; align-items: center; justify-content: center; height: 28px; width: 28px; border-radius: 8px; color: var(--text-tertiary); transition: color 120ms ease, background 120ms ease; }
  .q-close:hover { color: var(--text-primary); background: var(--bg-element-hover); }
  .q-body { display: flex; flex-direction: column; gap: 12px; padding: 16px; overflow-y: auto; }
  .q-foot { display: flex; align-items: center; justify-content: flex-end; gap: 8px; padding: 12px 16px; border-top: 1px solid var(--border-subtle); }

  .q-dialog :global(.description) { font-size: 12px; color: var(--text-secondary); line-height: 1.5; }
  .q-dialog :global(.field) { display: flex; flex-direction: column; gap: 6px; min-width: 0; }
  .q-dialog :global(.field-label) { font-size: 11.5px; color: var(--text-secondary); }
  .q-dialog :global(.field-label .dim) { color: var(--text-tertiary); }
  .q-dialog :global(.field-label .req) { color: var(--accent-red, #fb7185); }
  .q-dialog :global(input[type="number"]), .q-dialog :global(input[type="text"]), .q-dialog :global(select), .q-dialog :global(textarea) { border-radius: 8px; border: 1px solid var(--border-subtle); background: var(--bg-element); color: var(--text-primary); font-size: 12px; padding: 7px 9px; outline: none; width: 100%; transition: border-color 120ms ease; }
  .q-dialog :global(textarea) { font-family: var(--font-mono, ui-monospace, monospace); font-size: 11.5px; line-height: 1.5; resize: vertical; }
  .q-dialog :global(input:focus-visible), .q-dialog :global(select:focus-visible), .q-dialog :global(textarea:focus-visible) { outline: 1px solid var(--border-focus); outline-offset: 1px; border-color: var(--border-focus); }
  .q-dialog :global(.status-box) { display: flex; align-items: flex-start; gap: 8px; padding: 8px 12px; border-radius: 8px; font-size: 11.5px; }
  .q-dialog :global(.status-box.err) { background: color-mix(in srgb, var(--accent-red, #fb7185) 12%, transparent); border: 1px solid color-mix(in srgb, var(--accent-red, #fb7185) 30%, transparent); color: var(--accent-red, #fb7185); }
  .q-dialog :global(.status-box.ok) { background: color-mix(in srgb, var(--accent-green, #10b981) 12%, transparent); border: 1px solid color-mix(in srgb, var(--accent-green, #10b981) 30%, transparent); color: var(--accent-green, #10b981); }
  .q-dialog :global(.status-content) { display: flex; flex-direction: column; gap: 2px; }
  .q-dialog :global(.status-title) { font-weight: 600; }
  .q-dialog :global(.status-detail code) { font-family: var(--font-mono, ui-monospace, monospace); font-size: 11px; }
  .q-dialog :global(.btn) { display: inline-flex; align-items: center; gap: 6px; height: 28px; padding: 0 12px; border-radius: 8px; border: 1px solid var(--border-subtle); font-size: 11.5px; color: var(--text-secondary); transition: color 120ms ease, background 120ms ease, border-color 120ms ease, transform 120ms ease; }
  .q-dialog :global(.btn:hover:not(:disabled)) { color: var(--text-primary); border-color: var(--border-default); background: var(--bg-element-hover); }
  .q-dialog :global(.btn:active:not(:disabled)) { transform: scale(0.96); }
  .q-dialog :global(.btn:disabled) { opacity: 0.5; cursor: not-allowed; }
  .q-dialog :global(.btn.primary:not(:disabled)) { color: var(--q-accent); border-color: color-mix(in srgb, var(--q-accent) 40%, transparent); background: color-mix(in srgb, var(--q-accent) 10%, transparent); }
  .q-dialog :global(.btn.ghost) { border-color: transparent; }
  .q-dialog :global(.btn.ghost:hover:not(:disabled)) { border-color: var(--border-subtle); }
</style>
