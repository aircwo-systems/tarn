<script lang="ts">
  import { CheckIcon, CopyIcon, DownloadSimpleIcon } from "phosphor-svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcStat from "#lib/components/rack/rc-stat.svelte";
  import RcKv from "#lib/components/rack/rc-kv.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import RcTonePill, { type Tone } from "#lib/components/rack/rc-tone-pill.svelte";
  import { createCopier } from "#lib/clipboard.svelte";
  import type { GatewaySummary } from "#lib/types";
  import { slugify, normalizeTemplate, parseTarget, buildPostmanCollection, buildPostmanEnvironment, downloadJSON } from "#lib/postman";
  import OpenAPIViewer from "./openapi-viewer.svelte";

  let { gateway }: { gateway: GatewaySummary } = $props();

  const fmt = new Intl.NumberFormat("en-GB"), copier = createCopier();
  const INTEG: Record<string, string> = { AWS_PROXY: "Lambda Proxy", AWS: "AWS", HTTP_PROXY: "HTTP Proxy", HTTP: "HTTP", MOCK: "Mock" };

  function routeParts(key: string) {
    if (key === "$default") return { method: "$default", path: "/" };
    const i = key.indexOf(" ");
    return i === -1 ? { method: "ANY", path: key } : { method: key.slice(0, i), path: key.slice(i + 1) || "/" };
  }
  const methodTone = (m: string): Tone => { const u = m.toUpperCase(); return u === "GET" ? "green" : u === "DELETE" ? "red" : ["POST", "PUT", "PATCH"].includes(u) ? "amber" : "neutral"; };
  const tags = $derived(Object.entries(gateway.tags ?? {}));
</script>

<div class="detail rc-detail">
  <header class="rc-hero">
    <div class="identity">
      <div class="title-row">
        <h1 class="!font-sans" title={gateway.name}>{gateway.name}</h1>
        <RcTonePill tone="neutral">{gateway.protocolType}</RcTonePill>
        <RcTonePill tone="neutral">{gateway.version}</RcTonePill>
      </div>
      <p class="subline">
        {#if gateway.defaultStage}<span>stage: {gateway.defaultStage}</span><i></i>{/if}
        <span class="font-mono truncate max-w-[32rem]" title={gateway.invokeUrl}>{gateway.invokeUrl}</span>
        <button type="button" class="inline-flex text-[var(--text-tertiary)] hover:text-[var(--text-primary)]" onclick={() => copier.copy(gateway.invokeUrl, "url")} aria-label="Copy invoke URL">
          {#if copier.copied === "url"}<CheckIcon size={11} class="rc-ok" />{:else}<CopyIcon size={11} />{/if}
        </button>
      </p>
    </div>
    <div class="hero-actions">
      <RcButton onclick={() => downloadJSON(`${slugify(gateway.name)}.postman_collection.json`, buildPostmanCollection(gateway))}><DownloadSimpleIcon size={12} />Collection</RcButton>
      <RcButton onclick={() => downloadJSON(`${slugify(gateway.name)}.postman_environment.json`, buildPostmanEnvironment(gateway))}><DownloadSimpleIcon size={12} />Env</RcButton>
    </div>
  </header>

  <div class="rc-stats" style:--cols="3">
    <RcStat label="Routes" value={fmt.format(gateway.routeDetails?.length ?? gateway.routes)} sub="route handlers" />
    <RcStat label="Integrations" value={fmt.format(gateway.integrations)} sub="backend targets" tone={gateway.integrations ? "green" : undefined} />
    <RcStat label="Stages" value={fmt.format(gateway.stages)} sub="deployed" />
  </div>

  <RcPanel title="Routes & integrations" description="Methods, targets and request shapes on this gateway." index={0}>
    {#if gateway.routeDetails?.length}
      <div class="flex flex-col divide-y divide-[var(--border-subtle)]">
        {#each gateway.routeDetails as d (d.routeKey)}
          {@const target = d.integrationTarget ? parseTarget(d.integrationTarget) : null}
          <div class="overflow-hidden">
            <div class="flex items-center gap-2 py-2 px-0.5 min-w-0">
              <RcTonePill tone={methodTone(d.method ?? "")}>{d.method ?? "—"}</RcTonePill>
              <span class="flex-1 min-w-0 truncate font-mono text-[12px] text-[var(--text-primary)]">{d.path ?? d.routeKey}</span>
              {#if d.integrationType}<span class="shrink-0 font-mono text-[10.5px] text-[var(--text-tertiary)]">{INTEG[d.integrationType] ?? d.integrationType}</span>{/if}
            </div>
            {#if target}<div class="flex items-center gap-2 border-t border-[var(--border-subtle)] py-1.5 px-0.5 min-w-0"><span class="shrink-0 border border-[var(--border-subtle)] rounded-md bg-[var(--bg-stage)] px-1.5 py-px font-mono text-[10px] text-[var(--text-secondary)]">{target.kind}</span><span class="truncate font-mono text-[11px] text-[var(--text-secondary)]">{target.name}</span></div>{/if}
            {#each Object.entries(d.requestTemplates ?? {}) as [ct, tpl] (ct)}
              <div class="border-t border-[var(--border-subtle)] py-2 px-0.5"><p class="font-mono text-[10px] text-[var(--text-tertiary)] mb-1.5">{ct} · template</p><pre class="overflow-x-auto font-mono text-[11px] leading-relaxed text-[var(--text-secondary)] whitespace-pre">{normalizeTemplate(tpl)}</pre></div>
            {/each}
            {#if Object.keys(d.requestParameters ?? {}).length}
              <div class="border-t border-[var(--border-subtle)] py-2 px-0.5">
                <p class="font-mono text-[10px] text-[var(--text-tertiary)] mb-1.5">parameters</p>
                <div class="flex flex-col gap-1">{#each Object.entries(d.requestParameters!) as [k, v] (k)}<div class="flex gap-2 font-mono text-[11px]"><span class="text-[var(--text-tertiary)] shrink-0">{k}</span><span class="text-[var(--text-secondary)] break-all">{v}</span></div>{/each}</div>
              </div>
            {/if}
          </div>
        {/each}
      </div>
    {:else if gateway.routeKeys?.length}
      <div class="flex flex-col divide-y divide-[var(--border-subtle)]">
        {#each gateway.routeKeys as rk (rk)}
          {@const r = routeParts(rk)}
          <div class="flex items-center gap-2 py-2 px-0.5 min-w-0"><RcTonePill tone={methodTone(r.method)}>{r.method}</RcTonePill><span class="flex-1 min-w-0 truncate font-mono text-[12px] text-[var(--text-primary)]">{r.path}</span></div>
        {/each}
      </div>
    {:else}<p class="rc-empty">No routes configured for this gateway.</p>{/if}
  </RcPanel>

  {#key gateway.apiId}<OpenAPIViewer {gateway} index={1} />{/key}

  <RcPanel title="Configuration" index={2}>
    <RcKv items={[{ label: "API ID", value: gateway.apiId, mono: true }, { label: "Endpoint", value: gateway.apiEndpoint || gateway.invokeUrl, mono: true }, { label: "Stage", value: gateway.defaultStage || "--", mono: true, dim: !gateway.defaultStage }, ...(gateway.description ? [{ label: "Description", value: gateway.description }] : []), { label: "ARN", value: gateway.arn, mono: true, dim: true }]} />
    {#if tags.length}<div class="rc-tags">{#each tags as [k, v] (k)}<span class="rc-tag"><span>{k}</span>{v}</span>{/each}</div>{/if}
  </RcPanel>
</div>
