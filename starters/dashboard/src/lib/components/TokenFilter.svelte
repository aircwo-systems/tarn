<script lang="ts">
  import { MagnifyingGlassIcon, XIcon } from "phosphor-svelte";
  let {
    tokens = $bindable([]),
    label = "Filter",
    placeholder = "Filter…",
  }: {
    tokens?: string[];
    label?: string;
    placeholder?: string;
  } = $props();
  let draft = $state("");

  function commit() {
    const next = draft
      .split(/[\s,]+/)
      .map((token) => token.trim().toLowerCase())
      .filter((token) => token && !tokens.includes(token));
    if (next.length) tokens = [...tokens, ...next];
    draft = "";
  }
  function remove(token: string) {
    tokens = tokens.filter((item) => item !== token);
  }
  function keydown(event: KeyboardEvent) {
    if (event.key === "Enter" || event.key === ",") {
      event.preventDefault();
      commit();
    } else if (event.key === "Backspace" && !draft && tokens.length) {
      tokens = tokens.slice(0, -1);
    } else if (event.key === "Escape" && (draft || tokens.length)) {
      draft = "";
      tokens = [];
    }
  }
</script>

<div class="filter" role="group" aria-label={label}>
  <MagnifyingGlassIcon size={12} aria-hidden="true" />
  <div class="tokens">
    {#each tokens as token (token)}
      <button
        type="button"
        class="token"
        onclick={() => remove(token)}
        aria-label={`Remove filter ${token}`}
        title={`Remove filter ${token}`}
        ><span>{token}</span><span aria-hidden="true">×</span></button
      >
    {/each}
    <input
      type="text"
      aria-label={label}
      {placeholder}
      bind:value={draft}
      onkeydown={keydown}
      onblur={commit}
    />
  </div>
  {#if draft || tokens.length}
    <button
      type="button"
      class="clear"
      aria-label="Clear filters"
      title="Clear filters"
      onclick={() => {
        draft = "";
        tokens = [];
      }}><XIcon size={10} /></button
    >
  {/if}
</div>

<style>
  .filter {
    display: flex;
    align-items: center;
    gap: 6px;
    min-width: 0;
    min-height: 28px;
    padding: 3px 8px;
    border: 1px solid var(--line);
    border-radius: var(--radius-control);
    background: var(--control);
    color: var(--ink-tertiary);
  }
  .filter:focus-within {
    border-color: var(--line-strong);
    outline: 1px solid var(--focus);
    outline-offset: 1px;
  }
  .tokens {
    display: flex;
    flex: 1;
    flex-wrap: wrap;
    align-items: center;
    gap: 4px;
    min-width: 0;
  }
  .token {
    display: inline-flex;
    border: 0;
    align-items: center;
    gap: 4px;
    min-height: 20px;
    max-width: 100%;
    padding: 0 6px;
    border-radius: 4px;
    background: var(--surface-raised);
    color: var(--ink);
    font: 10.5px var(--font-data);
  }
  .token span:first-child {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .token:hover {
    background: var(--surface-hover);
  }
  .token:focus-visible,
  .clear:focus-visible {
    outline: 2px solid var(--focus);
    outline-offset: 1px;
  }
  input {
    flex: 1 1 88px;
    min-width: 0;
    border: 0;
    outline: 0;
    background: transparent;
    color: var(--ink);
    font-size: 11px;
  }
  input::placeholder {
    color: var(--ink-tertiary);
  }
  .clear {
    display: grid;
    border: 0;
    background: transparent;
    place-items: center;
    width: 18px;
    height: 18px;
    border-radius: 4px;
    color: var(--ink-tertiary);
  }
  .clear:hover {
    background: var(--hover-fill);
    color: var(--ink);
  }
</style>
