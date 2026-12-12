<script lang="ts">
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import { proto, type Side, type Table } from "./store.svelte";

  let { table, side }: { table: Table; side: Side } = $props();
  let key = $state("");

  const loaded = $derived(side === "local" || proto.loaded[`aws:${table.name}`]);
  const columns = $derived([...new Set(table.items.flatMap((item) => Object.keys(item)))]);
  const pk = $derived(table.pk.split(" ")[0]);
  const rows = $derived(
    table.items.map((item, index) => ({ item, index })).filter(({ item }) => !key.trim() || String(item[pk]).includes(key.trim())),
  );
  const draft = $derived(proto.draft?.side === side && proto.draft.table === table.name ? proto.draft : null);
  const canEdit = $derived(side === "local" || proto.writesOn);
  const expired = $derived(side === "aws" && proto.keys === "expired");
  const lines = $derived.by(() => {
    if (!draft || draft.stage !== "review") return [];
    const before = JSON.parse(draft.original) as Record<string, unknown>;
    const after = JSON.parse(draft.text) as Record<string, unknown>;
    return [...new Set([...Object.keys(before), ...Object.keys(after)])]
      .filter((k) => JSON.stringify(before[k]) !== JSON.stringify(after[k]))
      .map((k) => ({ k, before: JSON.stringify(before[k]) ?? "not set", after: JSON.stringify(after[k]) ?? "removed" }));
  });
</script>

{#if !loaded}
  <div class="empty">
    <p>Items aren't read until you ask. This reads up to 25 items and uses table read capacity.</p>
    <RcButton variant="primary" disabled={!!proto.busy || expired} onclick={() => proto.scan(side, table.name)}>Read 25 items</RcButton>
  </div>
{:else}
  {#if draft}
    <div class="draft">
      <h3>{draft.stage === "edit" ? "Edit item" : "Review change"} <span>{side === "aws" ? `AWS · ${proto.account?.label}` : "Local"}</span></h3>
      {#if draft.stage === "edit"}
        <textarea bind:value={draft.text} rows="8" spellcheck="false" aria-label="Item JSON"></textarea>
      {:else}
        {#each lines as line (line.k)}
          <div class="change"><code>{line.k}</code><del>{line.before}</del><ins>{line.after}</ins></div>
        {:else}<p>No changes.</p>{/each}
        {#if side === "aws" && table.triggers.length}
          <p>Saving sends a stream event that will run <b>{table.triggers.join(" and ")}</b> in AWS.</p>
        {/if}
      {/if}
      {#if draft.error}<p class="error" role="alert">{draft.error}</p>{/if}
      <div class="row">
        {#if draft.conflict}
          <RcButton onclick={() => proto.edit(side, table.name, draft.index)}>Load latest version</RcButton>
        {:else if draft.stage === "edit"}
          <RcButton variant="primary" disabled={draft.text === draft.original} onclick={() => proto.review()}>Review change</RcButton>
        {:else}
          <RcButton variant="primary" disabled={!canEdit || !lines.length || !!proto.busy} onclick={() => proto.save()}>
            {proto.busy || (side === "aws" ? `Save to ${proto.account?.label}` : "Save locally")}
          </RcButton>
          <RcButton onclick={() => (draft.stage = "edit")}>Back</RcButton>
        {/if}
        <RcButton variant="ghost" onclick={() => (proto.draft = null)}>Discard</RcButton>
        {#if !canEdit}<span class="hint">{expired ? "Paste new keys, then allow edits to save." : "Allow edits to save."}</span>{/if}
      </div>
    </div>
  {/if}

  <div class="results" class:stale={expired}>
    <input class="filter" bind:value={key} placeholder={`Find by ${pk}`} aria-label={`Find by ${pk}`} />
    <div class="scroll">
      <table>
        <thead><tr>{#each columns as col (col)}<th>{col}</th>{/each}<th></th></tr></thead>
        <tbody>
          {#each rows as { item, index } (index)}
            <tr>
              {#each columns as col (col)}<td>{item[col] ?? ""}</td>{/each}
              <td class="act">
                {#if canEdit}<button onclick={() => proto.edit(side, table.name, index)}>Edit</button>{/if}
              </td>
            </tr>
          {:else}<tr><td colspan={columns.length + 1}>No items.</td></tr>{/each}
        </tbody>
      </table>
    </div>
  </div>
{/if}

<style>
  .empty { padding: 14px 0; }
  p, .empty p { font-size: 12px; color: var(--text-secondary); margin-bottom: 10px; }
  b { font-weight: 500; color: var(--text-primary); }
  .results { transition: opacity 200ms ease; }
  .stale { opacity: 0.5; }
  .filter {
    width: 240px; max-width: 100%; height: 30px; padding: 0 10px; margin: 4px 0 10px; border-radius: 8px; outline: none;
    border: 1px solid var(--border-subtle); background: transparent; font-size: 12px; color: var(--text-primary);
  }
  .filter:focus { border-color: var(--border-focus); }
  .scroll { overflow-x: auto; }
  table { width: 100%; border-collapse: collapse; font: 11.5px var(--font-ui-mono); }
  th { text-align: left; font-weight: 400; color: var(--text-tertiary); padding: 6px 14px 6px 0; white-space: nowrap; }
  td { padding: 7px 14px 7px 0; border-top: 1px solid var(--border-subtle); color: var(--text-primary); white-space: nowrap; }
  tbody tr:hover { background: var(--bg-element-hover); }
  .act { text-align: right; padding-right: 6px; }
  .act button { font: 11px var(--font-ui-sans); color: var(--text-secondary); cursor: pointer; }
  .act button:hover, .act button:focus-visible { color: var(--text-primary); text-decoration: underline; }
  .draft { padding: 4px 0 18px; margin-bottom: 10px; border-bottom: 1px solid var(--border-subtle); }
  h3 { font-size: 12.5px; font-weight: 600; margin-bottom: 10px; color: var(--text-primary); }
  h3 span { margin-left: 6px; font-weight: 400; color: var(--accent-green); }
  textarea {
    width: 100%; padding: 10px 12px; border-radius: 8px; border: 1px solid var(--border-default); background: var(--code-bg);
    color: var(--text-primary); font: 11.5px/1.6 var(--font-ui-mono); outline: none; resize: vertical;
  }
  textarea:focus { border-color: var(--border-focus); }
  .change { display: flex; flex-wrap: wrap; gap: 12px; padding: 7px 0; border-top: 1px solid var(--border-subtle); font: 11.5px var(--font-ui-mono); }
  .change code { min-width: 90px; color: var(--text-secondary); }
  del { color: var(--text-tertiary); }
  ins { color: var(--text-primary); text-decoration: none; }
  .change + p { margin-top: 10px; }
  .error { color: var(--accent-red); margin-top: 10px; }
  .row { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin-top: 10px; }
  .hint { font-size: 11px; color: var(--text-secondary); }
</style>
