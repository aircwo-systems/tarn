<script lang="ts">
  // Variant B: both at once. Differences first, no mode to switch.
  import { CaretRightIcon } from "phosphor-svelte";
  import SectionHeader from "#lib/components/sections/section-header.svelte";
  import AwsBar from "./aws-bar.svelte";
  import KeysPanel from "./keys-panel.svelte";
  import Items from "./items.svelte";
  import SchemaDiff from "./schema-diff.svelte";
  import { compare, proto, type Table } from "./store.svelte";

  let { sidebarCollapsed, onToggleSidebar }: { sidebarCollapsed: boolean; onToggleSidebar: () => void } = $props();
  let open = $state<string | null>(null);

  type Row = { id: string; local: Table | null; aws: Table | null; summary: string };
  const rows = $derived.by(() => {
    const out: Row[] = proto.aws.map((aws) => {
      const local = proto.localFor(aws.name);
      const diffs = local ? compare(local, aws).filter((r) => r.state === "diff") : [];
      return { id: `aws:${aws.name}`, local, aws, summary: local ? diffs.map((d) => d.label).join(", ") : "" };
    });
    for (const local of proto.local) if (!proto.awsFor(local.name)) out.push({ id: `local:${local.name}`, local, aws: null, summary: "" });
    return out;
  });
  const groups = $derived(
    !proto.account
      ? [{ title: "Local tables", rows }]
      : [
          { title: "Different", rows: rows.filter((r) => r.local && r.aws && r.summary) },
          { title: "Only in AWS", rows: rows.filter((r) => !r.local) },
          { title: "Only local", rows: rows.filter((r) => !r.aws) },
          { title: "Matching", rows: rows.filter((r) => r.local && r.aws && !r.summary) },
        ].filter((g) => g.rows.length),
  );
</script>

<SectionHeader title="DynamoDB" description="Local tables beside your AWS account" {sidebarCollapsed} {onToggleSidebar} />
<AwsBar />
<KeysPanel />

<div class="rows">
  {#each groups as group (group.title)}
    <section>
      <h2>{group.title} <span>{group.rows.length}</span></h2>
      {#each group.rows as row (row.id)}
        <div class="entry">
          <button class="line" aria-expanded={open === row.id} onclick={() => (open = open === row.id ? null : row.id)}>
            <CaretRightIcon size={11} />
            <code class="l" class:missing={!row.local}>{row.local?.name ?? "not local"}</code>
            <span class="sum">{row.summary}</span>
            {#if proto.account}<code class="a" class:missing={!row.aws}>{row.aws?.name ?? "not in AWS"}</code>{/if}
          </button>
          {#if open === row.id}
            <div class="body">
              {#if proto.account}<div class="schema"><SchemaDiff local={row.local} aws={row.aws} /></div>{/if}
              <div class="panes">
                {#if row.local}<div class="pane local"><h3>Local items</h3><Items table={row.local} side="local" /></div>{/if}
                {#if row.aws}<div class="pane aws-mode"><h3>AWS items</h3><Items table={row.aws} side="aws" /></div>{/if}
              </div>
            </div>
          {/if}
        </div>
      {/each}
    </section>
  {/each}
</div>

<style>
  .rows { padding: 6px 0 130px; max-width: 1380px; }
  section { padding: 10px 0 18px; }
  h2 { font-size: 12.5px; font-weight: 600; color: var(--text-primary); padding-bottom: 6px; }
  h2 span { margin-left: 4px; font-weight: 400; color: var(--text-tertiary); }
  .entry { border-top: 1px solid var(--border-subtle); }
  .line { display: grid; grid-template-columns: 14px minmax(0, 1fr) minmax(0, 1.2fr) minmax(0, 1fr); gap: 12px; align-items: center; width: 100%; padding: 10px 4px; text-align: left; cursor: pointer; color: var(--text-tertiary); transition: background 120ms ease; }
  .line:hover { background: var(--bg-element-hover); }
  .line:focus-visible { outline: 1px solid var(--border-focus); }
  .line :global(svg) { transition: transform 200ms var(--ease-snappy); }
  .line[aria-expanded="true"] :global(svg) { transform: rotate(90deg); }
  code { font: 12px var(--font-ui-mono); overflow-wrap: anywhere; }
  .l { color: var(--accent-local); }
  .a { color: var(--accent-aws); }
  .missing { color: var(--text-tertiary); font-family: var(--font-ui-sans); }
  .sum { font-size: 12px; color: var(--text-primary); }
  .body { padding: 4px 4px 24px 30px; }
  .schema { max-width: 860px; }
  .panes { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 420px), 1fr)); gap: 28px; padding-top: 22px; }
  .pane { min-width: 0; }
  h3 { font-size: 12px; font-weight: 600; padding-bottom: 6px; color: var(--accent-green); }
</style>
