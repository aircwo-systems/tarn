<script lang="ts">
  import { proto } from "./store.svelte";
  let { variant, onswitch }: { variant: "A" | "B"; onswitch: () => void } = $props();

  function keyboard(event: KeyboardEvent) {
    if (event.target instanceof Element && event.target.closest("input, textarea, select, button, a, [contenteditable]")) return;
    if (event.key === "ArrowLeft" || event.key === "ArrowRight") {
      event.preventDefault();
      onswitch();
    }
  }
  const status = $derived(
    { none: "no keys", live: "keys live", dead: "keys dead, Tarn doesn't know yet: refresh, read items or save", expired: "expired, waiting for keys" }[proto.keys],
  );
</script>

<svelte:window onkeydown={keyboard} />
<nav aria-label="Prototype controls">
  <div>
    <button onclick={onswitch} aria-label="Previous variant">←</button>
    <b>{variant} · {variant === "A" ? "Switch to AWS" : "Side by side"}</b>
    <button onclick={onswitch} aria-label="Next variant">→</button>
    <i></i>
    <button disabled={proto.keys !== "live"} onclick={() => proto.expireKeys()}>Expire keys</button>
    <button aria-pressed={proto.nextPaste === "different"} disabled={!proto.account} onclick={() => (proto.nextPaste = proto.nextPaste === "same" ? "different" : "same")}>Next paste: other account</button>
    <button aria-pressed={proto.conflictNext} disabled={!proto.account} onclick={() => (proto.conflictNext = !proto.conflictNext)}>Next save: conflict</button>
    <button onclick={() => proto.reset()}>Reset</button>
  </div>
  <small>Fake data · {status}</small>
</nav>

<style>
  nav { position: fixed; bottom: 14px; left: 50%; transform: translateX(-50%); z-index: 90; max-width: calc(100vw - 24px); padding: 5px 8px 7px; border-radius: 10px; background: var(--text-primary); color: var(--bg-stage); font-size: 12px; text-align: center; }
  div { display: flex; flex-wrap: wrap; align-items: center; justify-content: center; gap: 2px; }
  b { font-weight: 600; min-width: 118px; }
  i { width: 1px; height: 16px; margin: 0 6px; background: currentColor; opacity: 0.25; }
  button { height: 28px; padding: 0 9px; border-radius: 6px; cursor: pointer; }
  button:hover:not(:disabled) { background: #8883; }
  button[aria-pressed="true"] { background: #8886; }
  button:disabled { opacity: 0.4; cursor: not-allowed; }
  button:focus-visible { outline: 2px solid currentColor; }
  small { font-size: 11px; opacity: 0.75; }
</style>
