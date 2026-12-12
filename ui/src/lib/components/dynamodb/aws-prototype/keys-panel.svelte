<script lang="ts">
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import { FAKE_KEYS, clock, proto } from "./store.svelte";

  let text = $state("");
  const expired = $derived(proto.keys === "expired");

  async function submit(value = text) {
    text = "";
    await proto.paste(value);
  }
  function onpaste(event: ClipboardEvent) {
    const value = event.clipboardData?.getData("text") ?? "";
    event.preventDefault();
    void submit(value);
  }
</script>

{#if proto.keys === "none" || expired}
  <section class="keys" aria-live="polite">
    {#if proto.mismatch && proto.account}
      <h2>These keys are for a different account</h2>
      <p>
        You were viewing <b>{proto.account.label} · {proto.account.id}</b>. The new keys open
        <b>{proto.mismatch.label} · {proto.mismatch.id}</b>.
        {#if proto.draft?.side === "aws"}Switching discards your unsaved edit.{/if}
      </p>
      <div class="row">
        <RcButton onclick={() => proto.acceptMismatch()}>Switch to {proto.mismatch.label}</RcButton>
        <RcButton variant="ghost" onclick={() => (proto.mismatch = null)}>Paste different keys</RcButton>
      </div>
    {:else}
      <h2>{expired ? "Session expired, paste new keys" : "Paste your AWS portal keys"}</h2>
      <p>
        {#if expired}
          Showing {proto.account?.label} as of {clock(proto.asOf)}. Copy a fresh set from the portal and you'll carry on from here.
        {:else}
          Copy the block with all three values. Tarn opens the account read-only.
        {/if}
      </p>
      <!-- svelte-ignore a11y_autofocus -->
      <textarea
        bind:value={text}
        {onpaste}
        autofocus
        rows="3"
        spellcheck="false"
        autocomplete="off"
        aria-label="AWS keys"
        placeholder={'export AWS_ACCESS_KEY_ID="…"\nexport AWS_SECRET_ACCESS_KEY="…"\nexport AWS_SESSION_TOKEN="…"'}
      ></textarea>
      {#if proto.pasteError}<p class="error">{proto.pasteError}</p>{/if}
      <div class="row">
        <RcButton variant="primary" disabled={!!proto.busy} onclick={() => submit(FAKE_KEYS)}>
          {proto.busy || "Use fake keys"}
        </RcButton>
        <span class="hint">Prototype: use the fake keys. Nothing pasted here is stored or sent.</span>
      </div>
    {/if}
  </section>
{/if}

<style>
  .keys { padding: 16px 2px 20px; max-width: 620px; }
  h2 { font-size: 13px; font-weight: 600; color: var(--text-primary); }
  p { margin-top: 3px; font-size: 12px; line-height: 1.5; color: var(--text-secondary); }
  b { font-weight: 500; color: var(--text-primary); }
  textarea {
    display: block; width: 100%; margin-top: 12px; padding: 9px 11px; border-radius: 8px; resize: none;
    border: 1px solid var(--border-default); background: var(--code-bg); color: var(--text-primary);
    font: 11.5px/1.6 var(--font-ui-mono); outline: none;
  }
  textarea:focus { border-color: var(--accent-aws); }
  textarea::placeholder { color: var(--text-tertiary); }
  .error { color: var(--accent-red); }
  .row { display: flex; flex-wrap: wrap; align-items: center; gap: 10px; margin-top: 12px; }
  .hint { font-size: 11px; color: var(--text-tertiary); }
</style>
