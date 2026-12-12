<script lang="ts">
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  let { variant }: { variant: string } = $props();
  function switchVariant() {
    const url = new URL(page.url.href);
    url.searchParams.set("variant", variant === "A" ? "B" : "A");
    void goto(url, { replace: true, reset: false });
  }
  function keyboard(event: KeyboardEvent) {
    if (event.target instanceof Element && event.target.closest('input, textarea, select, button, [contenteditable], [role="listbox"]')) return;
    if (event.key === "ArrowLeft" || event.key === "ArrowRight") {
      event.preventDefault();
      switchVariant();
    }
  }
</script>

<svelte:window onkeydown={keyboard} />
<nav class="prototype-switcher" aria-label="Log prototype variants">
  <button onclick={switchVariant} aria-label="Previous variant">←</button>
  <span>POC {variant} · {variant === "A" ? "Activity pulse" : "Group focus"}</span>
  <button onclick={switchVariant} aria-label="Next variant">→</button>
</nav>

<style>
  .prototype-switcher { position:fixed; bottom:18px; left:50%; transform:translateX(-50%); z-index:90; display:flex; align-items:center; gap:8px; background:var(--text-primary); color:var(--bg-stage); border-radius:10px; padding:4px 8px; box-shadow:0 6px 25px #0003; font-size:12px; white-space:nowrap; }
  button { height:36px; width:36px; border-radius:6px; cursor:pointer; color:inherit; background:transparent; border:0; }
  button:hover { background:#8883; }
  button:focus-visible { outline:2px solid var(--accent-amber); }
</style>
