<script lang="ts">
  import { CheckIcon, CopyIcon, MagnifyingGlassIcon } from "phosphor-svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import RcTonePill from "#lib/components/rack/rc-tone-pill.svelte";
  import { decodeCognitoToken, mintCognitoTokens } from "#lib/api";
  import { createCopier } from "#lib/clipboard.svelte";
  import { formatJSONForViewer } from "#lib/json-format";
  import type { CognitoClient, CognitoDecodedToken, CognitoTokens, CognitoUser } from "#lib/types";
  import { formatDate } from "#lib/utils";
  import { displayName, expiresIn } from "./cognito-ui.svelte";

  let { poolId, clients, users, username = $bindable(""), index = 0 }: {
    poolId: string; clients: CognitoClient[]; users: CognitoUser[]; username?: string; index?: number;
  } = $props();

  const copier = createCopier();
  let clientId = $state(""), minting = $state(false), mintError = $state(""), tokens = $state<CognitoTokens | null>(null);
  let raw = $state(""), decoded = $state<CognitoDecodedToken | null>(null), decodeError = $state(""), decodeTimer: ReturnType<typeof setTimeout> | undefined;

  $effect(() => {
    if (!clients.some((c) => c.clientId === clientId)) clientId = clients[0]?.clientId ?? "";
    if (!users.some((u) => u.username === username)) username = users[0]?.username ?? "";
  });

  async function mint() {
    minting = true; mintError = "";
    try { tokens = await mintCognitoTokens(poolId, clientId, username); decode(tokens.IdToken); }
    catch (err) { mintError = err instanceof Error ? err.message : "Failed to mint tokens"; tokens = null; }
    finally { minting = false; }
  }

  function decode(token: string) {
    raw = token; clearTimeout(decodeTimer);
    decodeTimer = setTimeout(async () => {
      const t = raw.trim(); decodeError = "";
      if (!t) { decoded = null; return; }
      try { decoded = await decodeCognitoToken(t); }
      catch (err) { decodeError = err instanceof Error ? err.message : "Failed to decode"; }
    }, 150);
  }

  const claimsJson = $derived(decoded?.claims ? formatJSONForViewer(JSON.stringify(decoded.claims)) : null);
  const headerJson = $derived(decoded?.header ? formatJSONForViewer(JSON.stringify(decoded.header)) : null);
  const tokenUse = $derived(decoded?.claims?.token_use as string | undefined);
  const curl = $derived(tokens ? `curl -H "Authorization: Bearer ${tokens.AccessToken}" "$API_URL"` : "");
  const minted = $derived(tokens ? [
    { key: "access", label: "Access token", value: tokens.AccessToken },
    { key: "id", label: "ID token", value: tokens.IdToken },
    ...(tokens.RefreshToken ? [{ key: "refresh", label: "Refresh token", value: tokens.RefreshToken }] : []),
  ] : []);
</script>

<RcPanel title="Mint tokens" description="Tarn-only: issue real tokens for a user without their password, for curl and API testing. Pre token generation still runs." {index}>
  {#if !clients.length || !users.length}<p class="rc-note">Minting needs at least one app client and one user.</p>
  {:else}
    <form class="flex items-end gap-2.5 flex-wrap" onsubmit={(e) => { e.preventDefault(); void mint(); }}>
      <label class="flex flex-col gap-1 min-w-0 flex-1 basis-[220px]"><span class="k">Client</span><select class="h-7 px-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-app)] text-[12px] text-[var(--text-primary)] outline-none" bind:value={clientId}>{#each clients as c (c.clientId)}<option value={c.clientId}>{c.name} · {c.clientId}</option>{/each}</select></label>
      <label class="flex flex-col gap-1 min-w-0 flex-1 basis-[220px]"><span class="k">User</span><select class="h-7 px-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-app)] text-[12px] text-[var(--text-primary)] outline-none" bind:value={username}>{#each users as u (u.username)}<option value={u.username} disabled={!u.enabled}>{displayName(u)}{displayName(u) !== u.username ? "" : u.email ? ` · ${u.email}` : ""}</option>{/each}</select></label>
      <RcButton type="submit" variant="primary" disabled={minting || !clientId || !username}>{minting ? "Minting…" : "Mint"}</RcButton>
    </form>
    {#if mintError}<p class="rc-note err mt-2">{mintError}</p>{/if}
    {#if tokens}
      <div class="flex flex-col gap-1 mt-3.5">
        {#each minted as t (t.key)}
          <div class="tok">
            <span class="k">{t.label}</span><span class="font-mono text-[11.5px] text-[var(--text-secondary)] truncate" title={t.value}>{t.value}</span>
            <RcButton small variant="ghost" onclick={() => copier.copy(t.value, t.key)}>{#if copier.copied === t.key}<CheckIcon size={11} />{:else}<CopyIcon size={11} />{/if}</RcButton>
            {#if t.key !== "refresh"}<RcButton small variant="ghost" onclick={() => decode(t.value)} title="Show in decoder"><MagnifyingGlassIcon size={11} /></RcButton>{/if}
          </div>
        {/each}
        <button type="button" class="flex items-center gap-2 mt-1 px-2.5 py-1.5 rounded-lg border border-dashed border-[var(--border-subtle)] hover:border-[var(--border-default)] text-left text-[var(--text-tertiary)] hover:text-[var(--text-primary)]" onclick={() => copier.copy(curl, "curl")} title="Copy curl command">
          <span class="flex-1 min-w-0 font-mono text-[11px] truncate">{curl}</span>{#if copier.copied === "curl"}<CheckIcon size={11} />{:else}<CopyIcon size={11} />{/if}
        </button>
        <p class="mt-0.5 text-[10.5px] text-[var(--text-tertiary)]">Expires in {Math.round(tokens.ExpiresIn / 60)} minutes.</p>
      </div>
    {/if}
  {/if}
</RcPanel>

<RcPanel title="Decode a token" description="Paste any JWT. Tarn checks it against this account's pool keys." index={index + 1}>
  <textarea class="w-full min-h-[76px] resize-y px-2.5 py-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-app)] outline-none font-mono text-[11.5px] text-[var(--text-primary)] break-all" placeholder="eyJraWQiOi…" spellcheck="false" value={raw} oninput={(e) => decode((e.currentTarget as HTMLTextAreaElement).value)} aria-label="JWT to decode"></textarea>
  {#if decodeError || decoded?.error}<p class="rc-note err mt-2">{decodeError || decoded?.error}</p>
  {:else if decoded}
    <div class="flex flex-wrap items-center gap-1.5 my-2.5">
      {#if !decoded.knownPool}<RcTonePill tone="amber">not from a Tarn pool in this account</RcTonePill>
      {:else if decoded.signatureValid}<RcTonePill tone="green">signature verified</RcTonePill>
      {:else}<RcTonePill tone="red">signature invalid</RcTonePill>{/if}
      {#if decoded.expiresAt}<RcTonePill tone={decoded.expired ? "red" : "neutral"}>{decoded.expired ? `expired ${formatDate(decoded.expiresAt)}` : `expires ${expiresIn(decoded.expiresAt)}`}</RcTonePill>{/if}
      {#if tokenUse}<RcTonePill>{tokenUse} token</RcTonePill>{/if}
      {#if decoded.poolId}<span class="font-mono text-[11px] text-[var(--text-tertiary)]">{decoded.poolId}</span>{/if}
    </div>
    <div class="json">
      <div class="flex flex-col gap-1.5 min-w-0"><span class="k">Header</span>{#if headerJson}<pre class="rc-code max-h-[420px]">{@html headerJson.formattedHtml}</pre>{/if}</div>
      <div class="flex flex-col gap-1.5 min-w-0"><span class="k">Claims</span>{#if claimsJson}<pre class="rc-code max-h-[420px]">{@html claimsJson.formattedHtml}</pre>{/if}</div>
    </div>
  {/if}
</RcPanel>

<style>
  .k { font-size: 10.5px; letter-spacing: 0.06em; text-transform: uppercase; color: var(--text-tertiary); }
  .tok { display: grid; grid-template-columns: 7rem minmax(0, 1fr) auto auto; align-items: center; gap: 6px; min-height: 30px; padding: 0 4px 0 10px; border-radius: 8px; background: var(--bg-app); }
  .json { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 2fr); gap: 12px; }
  @media (max-width: 1100px) { .json { grid-template-columns: minmax(0, 1fr); } }
</style>
