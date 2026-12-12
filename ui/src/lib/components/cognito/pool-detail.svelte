<script lang="ts">
  import { tick } from "svelte";
  import { CheckIcon, CopyIcon } from "phosphor-svelte";
  import RcStat from "#lib/components/rack/rc-stat.svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import { fetchCognitoPool } from "#lib/api";
  import { createCopier } from "#lib/clipboard.svelte";
  import type { CognitoPoolDetail, CognitoPoolSummary } from "#lib/types";
  import { timeAgo } from "#lib/utils";
  import CodesPanel from "./codes-panel.svelte";
  import UsersPanel from "./users-panel.svelte";
  import ClientsPanel from "./clients-panel.svelte";
  import TokensPanel from "./tokens-panel.svelte";
  import SettingsPanel from "./settings-panel.svelte";

  let { summary, refreshKey }: { summary: CognitoPoolSummary; refreshKey: string | undefined } = $props();

  type View = "users" | "clients" | "groups" | "tokens" | "settings";
  const views: { id: View; label: string }[] = [
    { id: "users", label: "Users" }, { id: "clients", label: "Clients" }, { id: "groups", label: "Groups" },
    { id: "tokens", label: "Tokens" }, { id: "settings", label: "Settings" },
  ];
  let view = $state<View>("users"), mintUser = $state(""), detail = $state<CognitoPoolDetail | null>(null), error = $state("");
  const copier = createCopier();
  let controller: AbortController | undefined;

  async function load() {
    controller?.abort();
    controller = new AbortController();
    try { detail = await fetchCognitoPool(summary.id, controller.signal); error = ""; }
    catch (err) { if ((err as Error).name !== "AbortError") error = err instanceof Error ? err.message : "Failed to load user pool"; }
  }
  $effect(() => { void refreshKey; void load(); });

  let tabEls = $state<HTMLButtonElement[]>([]), pill = $state({ left: 0, width: 0 }), pillReady = $state(false);
  $effect(() => {
    const el = tabEls[views.findIndex((v) => v.id === view)];
    if (!el) return;
    pill = { left: el.offsetLeft, width: el.offsetWidth };
    tick().then(() => (pillReady = true));
  });

  const users = $derived(detail?.userList ?? []), clients = $derived(detail?.clientList ?? []), groups = $derived(detail?.groupList ?? []), codes = $derived(detail?.codes ?? []);
  const unconfirmed = $derived(users.filter((u) => u.status === "UNCONFIRMED").length);
</script>

<div class="detail rc-detail">
  <header class="rc-hero">
    <div class="identity">
      <h1 class="!font-sans" title={summary.name}>{summary.name}</h1>
      <div class="subline">
        <span>User pool</span><i></i>
        {#each [["id", summary.id, "Copy pool ID"], ["iss", summary.issuer, "Copy issuer"]] as const as [k, val, title], idx (k)}
          {#if idx > 0}<i></i>{/if}
          <button type="button" class="rc-copyable" {title} onclick={() => copier.copy(val, k)}>
            <span>{val}</span>{#if copier.copied === k}<CheckIcon size={11} />{:else}<CopyIcon size={11} />{/if}
          </button>
        {/each}
      </div>
    </div>
  </header>

  <div class="rc-stats">
    <RcStat label="Users" value={summary.users} sub={unconfirmed ? `${unconfirmed} unconfirmed` : "all confirmed"} tone={unconfirmed ? "amber" : undefined} />
    <RcStat label="Pending codes" value={summary.pendingCodes} sub="never sent" tone={summary.pendingCodes ? "amber" : undefined} />
    <RcStat label="Clients" value={summary.clients} sub="{summary.groups} group{summary.groups === 1 ? '' : 's'}" />
    <RcStat label="MFA" value={summary.mfaMode.toLowerCase()} sub={summary.triggers?.length ? `${summary.triggers.length} trigger${summary.triggers.length === 1 ? '' : 's'}` : "no triggers"} />
  </div>

  {#if error}<p class="rc-note err">{error}</p>
  {:else if !detail}<div class="flex flex-col gap-2.5"><span class="h-[120px] rounded-xl bg-[var(--bg-element)] animate-pulse"></span><span class="h-[120px] rounded-xl bg-[var(--bg-element)] animate-pulse"></span></div>
  {:else}
    <CodesPanel {codes} {users} fixedCode={detail.tarn.fixedCode} index={0} />
    <div class="switcher" role="tablist" aria-label="Pool views">
      <span class="pill" class:ready={pillReady} style:transform="translateX({pill.left}px)" style:width="{pill.width}px"></span>
      {#each views as v, i (v.id)}
        <button type="button" role="tab" aria-selected={view === v.id} class:on={view === v.id} bind:this={tabEls[i]} onclick={() => (view = v.id)}>
          {v.label}{#if v.id === "users"}<em>{detail.usersTotal}</em>{:else if v.id === "clients"}<em>{clients.length}</em>{:else if v.id === "groups"}<em>{groups.length}</em>{/if}
        </button>
      {/each}
    </div>

    {#if view === "users"}<UsersPanel poolId={summary.id} {users} total={detail.usersTotal} omitted={detail.usersOmitted} onChanged={load} onMint={(u) => { mintUser = u; view = "tokens"; }} index={1} />
    {:else if view === "clients"}<ClientsPanel poolId={summary.id} {clients} index={1} />
    {:else if view === "groups"}
      <RcPanel title="Groups" description="Ordered by name. Lower precedence wins when a user is in several." index={1}>
        {#if groups.length}
          <div class="rc-rows">
            {#each groups as g (g.name)}
              <div class="group">
                <span class="font-mono text-[12px] text-[var(--text-primary)] truncate">{g.name}</span>
                <span class="text-[11.5px] text-[var(--text-secondary)] truncate">{g.description || "No description"}</span>
                <span class="gmeta">{g.precedence ?? "--"}<b>precedence</b></span>
                <span class="gmeta">{g.members}<b>member{g.members === 1 ? "" : "s"}</b></span>
                <span class="text-[10.5px] text-[var(--text-tertiary)] text-right">{timeAgo(g.created)}</span>
              </div>
            {/each}
          </div>
        {:else}<p class="rc-note">No groups. Members' groups appear in the <code>cognito:groups</code> claim.</p>{/if}
      </RcPanel>
    {:else if view === "tokens"}<TokensPanel poolId={summary.id} {clients} {users} bind:username={mintUser} index={1} />
    {:else}<SettingsPanel pool={detail} index={1} />{/if}
  {/if}
</div>

<style>
  .switcher { position: relative; display: inline-flex; align-self: flex-start; gap: 2px; padding: 3px; border-radius: 8px; border: 1px solid var(--border-subtle); }
  .switcher button { position: relative; z-index: 1; display: inline-flex; align-items: center; gap: 6px; height: 26px; padding: 0 11px; border-radius: 6px; font-size: 12px; color: var(--text-tertiary); }
  .switcher button:hover, .switcher button.on { color: var(--text-primary); }
  .switcher em { font-style: normal; font-size: 10.5px; color: var(--text-tertiary); font-variant-numeric: tabular-nums; }
  .pill { position: absolute; top: 3px; left: 0; height: 26px; border-radius: 6px; background: var(--bg-element); border: 1px solid var(--border-default); }
  .pill.ready { transition: transform 240ms var(--ease-snappy), width 240ms var(--ease-snappy); }
  .group { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1.5fr) 6.5rem 6rem 4.5rem; align-items: center; gap: 12px; padding: 8px 10px; border-radius: 8px; }
  .group:hover { background: var(--bg-element-hover); }
  .gmeta { font: 12px var(--font-mono, ui-monospace, monospace); color: var(--text-primary); }
  .gmeta b { margin-left: 5px; font: 400 10.5px var(--font-sans, inherit); color: var(--text-tertiary); }
</style>
