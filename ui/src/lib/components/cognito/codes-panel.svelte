<script lang="ts">
  import { CheckIcon, CopyIcon } from "phosphor-svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import type { CognitoPendingCode, CognitoUser } from "#lib/types";
  import { timeAgo } from "#lib/utils";
  import { createCopier } from "#lib/clipboard.svelte";
  import { displayName, expiresIn, purposeLabel } from "./cognito-ui.svelte";

  let { codes, users = [], fixedCode = false, index = 0 }: {
    codes: CognitoPendingCode[]; users?: CognitoUser[]; fixedCode?: boolean; index?: number;
  } = $props();

  const names = $derived(new Map(users.map((u) => [u.username, displayName(u)])));
  const copier = createCopier();
  const key = (c: CognitoPendingCode) => `${c.username}:${c.purpose}:${c.created}`;
</script>

<RcPanel title="Pending codes" description={fixedCode ? "TARN_COGNITO_FIXED_CODE is set, so every code is the fixed value" : "Codes Cognito would email or text. Nothing is sent; click a code to copy it."} {index}>
  {#if !codes.length}<p class="rc-note">No codes waiting. Sign-up, password reset, verification and MFA codes appear here as soon as they're issued.</p>
  {:else}
    <div class="flex flex-col gap-1">
      {#each codes as c (key(c))}
        <button type="button" class="code-row" onclick={() => copier.copy(c.code, key(c))} title="Copy code">
          <span class="flex flex-col gap-px min-w-0">
            <span class="font-mono text-[12px] text-[var(--text-primary)] truncate" title={c.username}>{names.get(c.username) ?? c.username}</span>
            <span class="text-[10.5px] text-[var(--text-tertiary)]">{purposeLabel(c.purpose, c.attribute)}{c.attribute ? ` · ${c.attribute}` : ""}</span>
          </span>
          <span class="font-mono font-semibold text-[var(--text-primary)] tabular-nums {c.purpose === 'invite' ? 'text-[13px] tracking-normal' : 'text-[17px] tracking-[0.12em]'}">{c.code}</span>
          <span class="flex flex-col items-end text-[10.5px] text-[var(--text-tertiary)]"><span>{timeAgo(c.created)}</span><span class="opacity-80">expires {expiresIn(c.expires)}</span></span>
          <span class="flex text-[var(--text-tertiary)]">{#if copier.copied === key(c)}<CheckIcon size={12} />{:else}<CopyIcon size={12} />{/if}</span>
        </button>
      {/each}
    </div>
  {/if}
</RcPanel>

<style>
  .code-row { display: grid; grid-template-columns: minmax(0, 1fr) auto 7.5rem 16px; align-items: center; gap: 14px; padding: 8px 10px; border-radius: 8px; border: 1px solid var(--border-subtle); text-align: left; }
  .code-row:hover { background: var(--bg-element-hover); border-color: var(--border-default); }
</style>
