<script lang="ts">
  type Tone = "accent" | "neutral" | "danger";
  let {
    href,
    label,
    values,
    severity,
    tone = "accent",
    rows = 3,
    onclick,
  }: {
    href: string;
    label: string;
    /** Newest value last. Heights are relative to the largest value. */
    values: readonly number[];
    /** Optional 0 (ok), 1 (warning) or 2 (error) per value. */
    severity?: readonly (0 | 1 | 2)[];
    tone?: Tone;
    rows?: 3 | 4;
    onclick?: (event: MouseEvent) => void;
  } = $props();
  const peak = $derived(Math.max(1, ...values));
</script>

<a
  {href}
  class="cube"
  class:four={rows === 4}
  data-tone={tone}
  aria-label={label}
  title={label}
  {onclick}
>
  {#each values as value, index (index)}
    <span
      aria-hidden="true"
      data-severity={severity?.[index] ?? 0}
      style:opacity={value > 0 ? 0.3 + (value / peak) * 0.7 : 0.15}
    ></span>
  {/each}
</a>

<style>
  .cube {
    display: grid;
    flex-shrink: 0;
    grid-template-columns: repeat(4, minmax(0, 1fr));
    grid-template-rows: repeat(3, minmax(0, 1fr));
    gap: 2px;
    width: 28px;
    height: 28px;
    padding: 4px;
    border: 1px solid var(--line);
    border-radius: 4px;
    background: var(--control);
    transition: background var(--duration-fast);
  }
  .cube.four {
    grid-template-rows: repeat(4, minmax(0, 1fr));
  }
  .cube:hover {
    background: var(--surface-hover);
  }
  .cube:focus-visible {
    outline: 2px solid var(--focus);
    outline-offset: 2px;
  }
  span {
    background: var(--accent);
  }
  [data-tone="neutral"] span {
    background: var(--ink-secondary);
  }
  [data-tone="danger"] span {
    background: var(--danger);
  }
  span[data-severity="1"] {
    background: var(--warning);
  }
  span[data-severity="2"] {
    background: var(--danger);
  }
  @media (prefers-reduced-motion: reduce) {
    .cube {
      transition: none;
    }
  }
</style>
