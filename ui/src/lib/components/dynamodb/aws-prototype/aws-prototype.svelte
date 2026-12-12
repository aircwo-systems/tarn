<script lang="ts">
  // PROTOTYPE, throwaway. Question: how should AWS tables sit beside local ones, and does
  // the expire / re-paste flow feel right? Two variants on /?aws-poc=1&variant=A#dynamodb.
  // All data is fake and in memory. It never calls Tarn or AWS. Dev builds only.
  import { onMount } from "svelte";
  import PrototypeBar from "./prototype-bar.svelte";
  import VariantCompare from "./variant-compare.svelte";
  import VariantSwitch from "./variant-switch.svelte";
  import { proto } from "./store.svelte";

  let { sidebarCollapsed = false, onToggleSidebar = () => {} }: { sidebarCollapsed?: boolean; onToggleSidebar?: () => void } = $props();
  let variant = $state<"A" | "B">(new URLSearchParams(window.location.search).get("variant") === "B" ? "B" : "A");

  function switchVariant() {
    variant = variant === "A" ? "B" : "A";
    const url = new URL(window.location.href);
    url.searchParams.set("variant", variant);
    window.history.replaceState(window.history.state, "", url);
  }
  $effect(() => {
    if (!proto.notice) return;
    const timer = setTimeout(() => (proto.notice = ""), 5000);
    return () => clearTimeout(timer);
  });
  onMount(() => {
    const timer = setInterval(() => (proto.now = Date.now()), 1000);
    return () => clearInterval(timer);
  });
</script>

<div class="proto">
  {#if variant === "A"}
    <VariantSwitch {sidebarCollapsed} {onToggleSidebar} />
  {:else}
    <VariantCompare {sidebarCollapsed} {onToggleSidebar} />
  {/if}
  <p class="notice" class:shown={proto.notice} aria-live="polite">{proto.notice}</p>
</div>
<PrototypeBar {variant} onswitch={switchVariant} />

<style>
  .proto { --accent-aws: #ff9d45; --accent-local: var(--accent-green); position: relative; min-height: 100%; }
  :global(.light) .proto { --accent-aws: #a84300; }
  /* AWS mode swaps Tarn's accent, so every shared control follows. */
  .proto :global(.aws-mode) { --accent-green: var(--accent-aws); }
  :global(.main-stage:has(.view.aws-mode)) { border-top-color: #e8822a !important; }
  .notice { position: fixed; right: 28px; bottom: 22px; max-width: 300px; font-size: 12px; color: var(--text-secondary); }
  .notice.shown { padding: 8px 12px; border-radius: 8px; border: 1px solid var(--border-default); background: var(--bg-stage); color: var(--text-primary); }
  @media (max-width: 1400px) { .notice { bottom: 84px; } }
</style>
