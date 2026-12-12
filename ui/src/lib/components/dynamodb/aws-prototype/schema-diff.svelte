<script lang="ts">
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import { compare, proto, type Table } from "./store.svelte";

  let { local, aws }: { local: Table | null; aws: Table | null } = $props();
  const rows = $derived(local && aws ? compare(local, aws) : []);
  const differs = $derived(rows.some((r) => r.state === "diff"));
  const free = $derived(aws ? proto.local.filter((t) => !proto.awsFor(t.name)) : proto.aws.filter((t) => !proto.pairs[t.name]));

  function choose(event: Event) {
    const value = (event.currentTarget as HTMLSelectElement).value;
    if (aws) proto.pair(aws.name, value);
    else if (local) proto.pair(value, local.name);
  }
</script>

{#if local && aws}
  <div class="grid head"><span></span><span class="l">Local · {local.name}</span><span class="a">AWS · {aws.name}</span></div>
  {#each rows as row (row.label)}
    <div class="grid" data-state={row.state}>
      <span class="name">{row.label}</span>
      <code class="l">{row.local}</code>
      <code class="a">{row.aws}</code>
      {#if row.why}<p>{row.why}</p>{/if}
    </div>
  {/each}
  {#if differs}
    <div class="row">
      <RcButton onclick={() => proto.matchLocal(aws.name)}>Update local to match AWS</RcButton>
      <span>Changes the local table only.</span>
    </div>
  {/if}
{:else}
  <p class="lone">{aws ? `${aws.name} has no matching local table.` : `${local?.name} has no matching AWS table.`}</p>
  <div class="row">
    {#if aws}<RcButton variant="primary" onclick={() => proto.createLocal(aws.name)}>Create locally from this schema</RcButton>{/if}
    {#if free.length}
      <select onchange={choose} aria-label="Pair with an existing table">
        <option value="">Pair with {aws ? "a local" : "an AWS"} table…</option>
        {#each free as table (table.name)}<option value={table.name}>{table.name}</option>{/each}
      </select>
    {/if}
    {#if aws}<span>Copies keys, indexes, TTL and stream settings. No items.</span>{/if}
  </div>
{/if}

<style>
  .grid { display: grid; grid-template-columns: 130px minmax(0, 1fr) minmax(0, 1fr); gap: 2px 16px; padding: 9px 0; border-top: 1px solid var(--border-subtle); font-size: 12px; }
  .head { border-top: 0; font-size: 11.5px; padding-top: 2px; }
  .head .l { color: var(--accent-local); }
  .head .a { color: var(--accent-aws); }
  .head span { overflow-wrap: anywhere; }
  .name { color: var(--text-secondary); }
  code { font: 11.5px var(--font-ui-mono); color: var(--text-tertiary); overflow-wrap: anywhere; }
  [data-state="diff"] .name { color: var(--text-primary); font-weight: 500; }
  [data-state="diff"] .l { color: var(--accent-local); }
  [data-state="diff"] .a { color: var(--accent-aws); }
  .grid p { grid-column: 2 / -1; font-size: 11.5px; color: var(--text-secondary); }
  .row { display: flex; flex-wrap: wrap; align-items: center; gap: 10px; padding-top: 12px; }
  .row span, .lone { font-size: 11.5px; color: var(--text-secondary); }
  select { height: 28px; padding: 0 8px; border-radius: 8px; border: 1px solid var(--border-subtle); background: var(--bg-stage); color: var(--text-primary); font-size: 11.5px; }
</style>
