<script lang="ts">
  // Variant A: one place at a time. The whole section becomes AWS.
  import SectionHeader from "#lib/components/sections/section-header.svelte";
  import RcListRow from "#lib/components/rack/rc-list-row.svelte";
  import AwsBar from "./aws-bar.svelte";
  import KeysPanel from "./keys-panel.svelte";
  import Items from "./items.svelte";
  import SchemaDiff from "./schema-diff.svelte";
  import { diffCount, proto, type Side } from "./store.svelte";

  let { sidebarCollapsed, onToggleSidebar }: { sidebarCollapsed: boolean; onToggleSidebar: () => void } = $props();
  const TABS = ["Schema", "Items", "Compare"] as const;
  let side = $state<Side>("local");
  let picked = $state<Record<Side, string>>({ local: "orders", aws: "" });
  let tab = $state<(typeof TABS)[number]>("Schema");

  const tables = $derived(proto.tables(side));
  const table = $derived(proto.find(side, picked[side]) ?? tables[0] ?? null);
  const local = $derived(side === "local" ? table : table && proto.localFor(table.name));
  const aws = $derived(side === "aws" ? table : table && proto.awsFor(table.name));
  const expired = $derived(side === "aws" && proto.keys === "expired");

  function go(next: Side) {
    if (next === side) return;
    const twin = next === "aws" ? aws : local;
    if (twin) picked[next] = twin.name;
    side = next;
  }
  function badge(name: string) {
    const l = side === "local" ? proto.find("local", name) : proto.localFor(name);
    const a = side === "aws" ? proto.find("aws", name) : proto.awsFor(name);
    if (!proto.account) return "";
    if (!l) return "AWS only";
    if (!a) return "local only";
    const n = diffCount(l, a);
    return n ? `${n} ${n === 1 ? "difference" : "differences"}` : "";
  }
</script>

<div class="view" class:aws-mode={side === "aws"}>
  <SectionHeader title="DynamoDB" description={side === "aws" ? "Tables in your AWS account" : "Tables in local Tarn"} {sidebarCollapsed} {onToggleSidebar}>
    {#snippet actions()}
      <div class="seg" data-side={side} role="group" aria-label="Where to look">
        <button aria-pressed={side === "local"} onclick={() => go("local")}>Local</button>
        <button aria-pressed={side === "aws"} onclick={() => go("aws")}>AWS</button>
      </div>
    {/snippet}
  </SectionHeader>

  {#if side === "aws"}<AwsBar /><KeysPanel />{/if}

  {#if table}
    <div class="layout">
      <div class="list" class:stale={expired}>
        {#each tables as t (t.name)}
          <RcListRow mono title={t.name} sub={t.sk ? `${t.pk} · ${t.sk}` : t.pk} selected={t.name === table.name} onclick={() => (picked[side] = t.name)}>
            {#snippet trailing()}<span class="badge">{badge(t.name)}</span>{/snippet}
          </RcListRow>
        {/each}
      </div>
      <div class="detail">
        <h2>{table.name}</h2>
        <div class="tabs" role="group" aria-label="Table views">
          {#each TABS as t (t)}<button aria-pressed={tab === t} onclick={() => (tab = t)}>{t}</button>{/each}
        </div>
        {#if tab === "Schema"}
          <dl class:stale={expired}>
            {#each [["Partition key", table.pk], ["Sort key", table.sk || "none"], ["Global indexes", table.gsis.join(", ") || "none"], ["TTL", table.ttl], ["Stream", table.stream], ["Stream triggers", table.triggers.join(", ") || "none"], ["Billing", table.billing]] as [k, v] (k)}
              <div><dt>{k}</dt><dd>{v}</dd></div>
            {/each}
          </dl>
        {:else if tab === "Items"}
          {#key `${side}:${table.name}`}<Items {table} {side} />{/key}
        {:else if !proto.account}
          <p class="none">Connect to AWS first to compare. <button onclick={() => go("aws")}>Open AWS</button></p>
        {:else}
          <SchemaDiff {local} {aws} />
        {/if}
      </div>
    </div>
  {/if}
</div>

<style>
  .layout { display: grid; grid-template-columns: 270px minmax(0, 1fr); gap: 28px; padding: 16px 0 130px; max-width: 1380px; align-items: start; }
  @media (max-width: 900px) { .layout { grid-template-columns: minmax(0, 1fr); } }
  .list { display: flex; flex-direction: column; gap: 2px; }
  .list, dl { transition: opacity 200ms ease; }
  .stale { opacity: 0.5; }
  .badge { font-size: 10.5px; color: var(--text-secondary); white-space: nowrap; }
  .detail { min-width: 0; }
  h2 { font: 600 14px var(--font-ui-mono); color: var(--text-primary); overflow-wrap: anywhere; }
  .tabs { display: flex; gap: 4px; margin: 12px 0 14px; }
  .tabs button, .seg button { height: 26px; padding: 0 11px; border-radius: 8px; font-size: 12px; color: var(--text-secondary); border: 1px solid transparent; cursor: pointer; transition: color 120ms ease; }
  .tabs button:hover, .seg button:hover { color: var(--text-primary); }
  .tabs [aria-pressed="true"] { color: var(--text-primary); background: var(--bg-element); border-color: var(--border-default); }
  .seg { position: relative; display: grid; grid-template-columns: 64px 64px; padding: 2px; border: 1px solid var(--border-default); border-radius: 8px; }
  .seg::before {
    content: ""; position: absolute; inset: 2px auto 2px 2px; width: 64px; border-radius: 6px;
    background: color-mix(in srgb, var(--accent-green) 12%, transparent); border: 1px solid color-mix(in srgb, var(--accent-green) 45%, transparent);
    transition: transform 240ms var(--ease-snappy);
  }
  .seg[data-side="aws"]::before { transform: translateX(64px); }
  .seg button { position: relative; padding: 0; }
  .seg [aria-pressed="true"] { color: var(--accent-green); }
  button:focus-visible { outline: 1px solid var(--border-focus); outline-offset: 2px; }
  dl div { display: grid; grid-template-columns: 150px minmax(0, 1fr); padding: 9px 0; border-top: 1px solid var(--border-subtle); font-size: 12px; }
  dt { color: var(--text-secondary); }
  dd { font: 11.5px var(--font-ui-mono); color: var(--text-primary); overflow-wrap: anywhere; }
  .none { font-size: 12px; color: var(--text-secondary); }
  .none button { color: var(--text-primary); text-decoration: underline; cursor: pointer; }
</style>
