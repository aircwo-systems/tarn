<script lang="ts">
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcKv from "#lib/components/rack/rc-kv.svelte";
  import type { CognitoPoolDetail } from "#lib/types";
  import { functionName } from "./cognito-ui.svelte";

  let { pool, index = 0 }: { pool: CognitoPoolDetail; index?: number } = $props();

  const s = $derived(pool.settings), pp = $derived(s.passwordPolicy);
  const signIn = $derived(s.usernameAttributes?.length ? `${s.usernameAttributes.join(" or ")} (as username)` : s.aliasAttributes?.length ? `username, or verified ${s.aliasAttributes.join(", ")}` : "username");
  const passwordRules = $derived(pp ? [`${pp.MinimumLength ?? 8}+ characters`, pp.RequireUppercase && "uppercase", pp.RequireLowercase && "lowercase", pp.RequireNumbers && "number", pp.RequireSymbols && "symbol"].filter(Boolean).join(", ") : "--");
  const mfa = $derived(s.mfaMode === "OFF" ? "Off: users are never challenged, whatever their preference" : `${s.mfaMode === "ON" ? "Required" : "Optional"} · ${[s.smsMfa && "SMS", s.emailMfa && "email"].filter(Boolean).join(" and ") || "no factor configured"}`);
  const triggers = $derived(Object.entries(pool.lambdaConfig).sort(([a], [b]) => a.localeCompare(b)));
  const customSender = $derived("CustomEmailSender" in pool.lambdaConfig || "CustomSMSSender" in pool.lambdaConfig);
</script>

<RcPanel title="Sign-in" {index}>
  <RcKv labelWidth="11rem" items={[
    { label: "Sign in with", value: signIn }, { label: "Usernames", value: s.caseSensitive ? "Case sensitive" : "Case insensitive" },
    { label: "Auto-verified", value: s.autoVerifiedAttributes?.join(", ") || "None: sign-ups get no code and need an admin to confirm", dim: !s.autoVerifiedAttributes?.length },
    { label: "Password", value: passwordRules }, { label: "Temporary passwords", value: pp ? `Valid ${pp.TemporaryPasswordValidityDays} days` : "--" },
    { label: "MFA", value: mfa, dim: s.mfaMode === "OFF" }, { label: "Self sign-up", value: s.adminCreateOnly ? "Disabled (admins create users)" : "Allowed" },
    { label: "Required attributes", value: s.requiredAttributes?.join(", ") || "None", dim: !s.requiredAttributes?.length },
    { label: "Custom attributes", value: s.customAttributes?.join(", ") || "None", mono: !!s.customAttributes?.length, dim: !s.customAttributes?.length },
  ]} />
</RcPanel>

<RcPanel title="Lambda triggers" description={pool.tarn.triggers ? "Run on Tarn's Lambda service" : "Configured but not run: no Lambda invoker"} index={index + 1}>
  {#if triggers.length}
    <RcKv labelWidth="11rem" items={triggers.map(([name, arn]) => ({
      label: name, mono: true,
      value: name === "PreTokenGeneration" && pool.preTokenGenerationVersion
        ? `${functionName(arn)} · ${pool.preTokenGenerationVersion === "V1_0" ? "V1_0, changes the ID token only" : `${pool.preTokenGenerationVersion}, changes ID and access tokens`}`
        : functionName(arn),
    }))} />
    {#if customSender}
      {#if pool.kmsKeyId}
        <a class="flex items-center gap-2 mt-3 px-2.5 py-2 rounded-lg border border-[var(--border-subtle)] hover:border-[var(--border-default)] hover:bg-[var(--bg-element-hover)] text-[11.5px] text-[var(--text-tertiary)] min-w-0" href="#kms?{new URLSearchParams({ key: pool.kmsKeyId })}">
          <span>Codes are encrypted with</span><code class="flex-1 min-w-0 font-mono text-[11px] text-[var(--text-primary)] truncate" title={pool.kmsKeyId}>{pool.kmsKeyId}</code><em class="not-italic text-[var(--text-secondary)] whitespace-nowrap">Open in KMS</em>
        </a>
      {:else}<p class="rc-note mt-3 !text-[var(--accent-amber)]">Custom senders are skipped: the pool has no KMSKeyID.</p>{/if}
    {/if}
  {:else}<p class="rc-note">No triggers configured.</p>{/if}
</RcPanel>

<RcPanel title="Tokens and Tarn" description="Where tokens come from and the local settings that change behaviour" index={index + 2}>
  <RcKv labelWidth="11rem" items={[
    { label: "Issuer", value: pool.issuer, mono: true }, { label: "JWKS", value: pool.jwksUrl, mono: true },
    { label: "Issuer mode", value: `${pool.tarn.issuerMode} (TARN_COGNITO_ISSUER)` },
    { label: "Codes", value: `${pool.tarn.fixedCode ? "Fixed (TARN_COGNITO_FIXED_CODE)" : "Random 6-digit"}${customSender && pool.kmsKeyId ? ", sent encrypted to the custom sender" : ", never sent"}` },
    { label: "Token lifetime", value: pool.tarn.tokenTtl ? `${pool.tarn.tokenTtl} for every client (TARN_COGNITO_TOKEN_TTL)` : "Per app client" },
    ...(pool.resourceServerScopes?.length ? [{ label: "Resource scopes", value: pool.resourceServerScopes.join(" "), mono: true }] : []),
    ...(pool.domain ? [{ label: "Domain", value: pool.domain, mono: true }] : []),
    { label: "Deletion protection", value: s.deletionProtection === "ACTIVE" ? "Active" : "Inactive" }, { label: "ARN", value: pool.arn, mono: true, dim: true },
  ]} />
</RcPanel>
