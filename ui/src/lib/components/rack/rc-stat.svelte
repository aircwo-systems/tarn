<script lang="ts">
  import type { Tone } from "./rc-tone-pill.svelte";

  let { label, value, sub = "", tone }: { label: string; value: string | number; sub?: string; tone?: Tone } = $props();
</script>

<div class="rc-stat">
  <span class="label">{label}</span>
  <span class="value" style:color={tone && tone !== "neutral" ? `var(--accent-${tone})` : undefined}>{value}</span>
  {#if sub}<span class="sub">{sub}</span>{/if}
</div>

<style>
  .rc-stat { display: flex; flex-direction: column; gap: 3px; min-width: 0; }
  .label { font-size: 10.5px; letter-spacing: 0.06em; text-transform: uppercase; color: var(--text-tertiary); }
  .value { font: 600 20px var(--font-mono, ui-monospace, monospace); letter-spacing: -0.02em; font-variant-numeric: tabular-nums; color: var(--text-primary); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .sub { font-size: 11px; color: var(--text-tertiary); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
</style>
