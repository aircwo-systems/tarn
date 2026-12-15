<script lang="ts">
  import type { HTMLAttributes } from "svelte/elements";

  let {
    ref = $bindable(null),
    class: className = "",
    ...restProps
  }: Omit<HTMLAttributes<HTMLDivElement>, "children"> & { ref?: HTMLDivElement | null } = $props();
</script>

<div
  bind:this={ref}
  data-slot="skeleton"
  class="bg-muted rounded-md animate-pulse {className}"
  {...restProps}
></div>
