<script lang="ts">
  import { ArrowClockwiseIcon, LockSimpleIcon, LockSimpleOpenIcon } from "phosphor-svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import { WRITE_MINUTES, clock, proto } from "./store.svelte";
  const expired = $derived(proto.keys === "expired");
</script>

{#if proto.account}
  <div class="bar">
    <span class="label" class:expired>AWS · {proto.account.label} · {proto.account.id} · {proto.account.region}</span>
    <span class="meta">
      {proto.busy || (expired ? `Expired · as of ${clock(proto.asOf)}` : `As of ${clock(proto.asOf)} · key …${proto.keySuffix}`)}
    </span>
    <span class="end">
      {#if !proto.account.nonProd}
        <span class="meta" title="Mark the account as non-prod in Settings to allow edits">
          <LockSimpleIcon size={12} /> Read-only: not marked non-prod
        </span>
      {:else if proto.writesOn}
        <RcButton small variant="primary" onclick={proto.lockWrites} title="Return to read-only">
          <LockSimpleOpenIcon size={12} /> Edits on · {proto.writeLeft} · Lock
        </RcButton>
      {:else}
        <span class="meta"><LockSimpleIcon size={12} /> Read-only</span>
        <RcButton small disabled={expired} onclick={() => proto.unlockWrites()}>Allow edits for {WRITE_MINUTES} min</RcButton>
      {/if}
      <RcButton small disabled={expired || !!proto.busy} onclick={proto.refresh} title="Refresh from AWS"><ArrowClockwiseIcon size={12} /> Refresh</RcButton>
    </span>
  </div>
{/if}

<style>
  .bar { display: flex; flex-wrap: wrap; align-items: center; gap: 8px 12px; padding: 12px 0; min-height: 49px; }
  .label {
    padding: 3px 9px; border-radius: 8px; font: 11px var(--font-ui-mono); color: var(--accent-aws);
    border: 1px solid color-mix(in srgb, var(--accent-aws) 45%, transparent);
    background: color-mix(in srgb, var(--accent-aws) 10%, transparent);
  }
  .label.expired { color: var(--text-secondary); border-color: var(--border-default); background: transparent; }
  .meta { display: inline-flex; align-items: center; gap: 5px; font-size: 11.5px; color: var(--text-secondary); font-variant-numeric: tabular-nums; }
  .end { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin-left: auto; }
</style>
