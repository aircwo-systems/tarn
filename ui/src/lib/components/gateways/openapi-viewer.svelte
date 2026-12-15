<script lang="ts" module>
  export type JSONSchema = { type?: string; properties?: Record<string, JSONSchema>; required?: string[]; items?: JSONSchema };
  type Parameter = { name: string; in: string; required?: boolean };
  type Operation = {
    operationId?: string; summary?: string; tags?: string[]; parameters?: Parameter[];
    requestBody?: { required?: boolean; content?: Record<string, { schema?: JSONSchema; example?: unknown }> };
    "x-tarn-integration"?: { type?: string; target?: string };
  };
  export type OpenAPIDoc = { openapi: string; info: { title: string; version: string; description?: string }; servers?: Array<{ url: string; description?: string }>; paths: Record<string, Record<string, Operation>> };
  const ANY_METHOD = "x-amazon-apigateway-any-method";
  const METHOD_ORDER = ["get", "post", "put", "patch", "delete", "head", "options", ANY_METHOD];
</script>

<script lang="ts">
  import { CaretRightIcon, CheckIcon, CopySimpleIcon, DownloadSimpleIcon } from "phosphor-svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import RcTonePill, { type Tone } from "#lib/components/rack/rc-tone-pill.svelte";
  import FormattedMessageViewer from "#lib/components/common/formatted-message-viewer.svelte";
  import OpenAPITry from "./openapi-try.svelte";
  import { createCopier } from "#lib/clipboard.svelte";
  import { fetchOpenAPI } from "#lib/api";
  import { formatJSONForViewer } from "#lib/json-format";
  import { downloadJSON, parseTarget, slugify } from "#lib/postman";
  import type { GatewaySummary } from "#lib/types";

  let { gateway, index = 0 }: { gateway: GatewaySummary; index?: number } = $props();

  const copier = createCopier();
  let doc = $state<OpenAPIDoc | null>(null), loading = $state(false), error = $state<string | null>(null), view = $state<"docs" | "json">("docs"), open = $state<Record<string, boolean>>({});
  const fingerprint = $derived(`${gateway.apiId}|${(gateway.routeDetails ?? []).map((d) => d.routeKey).join(",")}`);

  $effect(() => {
    const apiId = gateway.apiId; void fingerprint;
    const ctrl = new AbortController();
    loading = true; error = null;
    fetchOpenAPI(apiId, ctrl.signal).then((d) => { doc = d as OpenAPIDoc; })
      .catch((err) => { if (!ctrl.signal.aborted) error = err instanceof Error ? err.message : String(err); })
      .finally(() => { if (!ctrl.signal.aborted) loading = false; });
    return () => ctrl.abort();
  });

  const operations = $derived(doc ? Object.entries(doc.paths).sort(([a], [b]) => a.localeCompare(b)).flatMap(([path, item]) => Object.entries(item).sort(([a], [b]) => METHOD_ORDER.indexOf(a) - METHOD_ORDER.indexOf(b)).map(([method, op]) => ({ key: `${method} ${path}`, method, path, op }))) : []);
  const json = $derived(doc ? JSON.stringify(doc, null, 2) : "");
  const jsonView = $derived(json ? formatJSONForViewer(json) : null);
  const methodLabel = (m: string) => (m === ANY_METHOD ? "ANY" : m.toUpperCase());
  const methodTone = (m: string): Tone => { const u = methodLabel(m); return u === "GET" ? "green" : u === "DELETE" ? "red" : ["POST", "PUT", "PATCH"].includes(u) ? "amber" : "neutral"; };
  const schemaType = (s: JSONSchema | undefined): string => (!s?.type ? "any" : s.type === "array" ? `${schemaType(s.items)}[]` : s.type);
</script>

{#snippet schemaRows(schema: JSONSchema | undefined, depth: number)}
  {#if schema?.type === "object" && schema.properties}
    {#each Object.entries(schema.properties) as [name, child] (name)}
      <div class="field" style:--depth={depth}><span class="text-[var(--text-primary)]">{name}</span><span class="text-[var(--text-tertiary)]">{schemaType(child)}</span>{#if schema.required?.includes(name)}<span class="ml-auto text-[10px] text-[var(--accent-amber)]">required</span>{/if}</div>
      {@render schemaRows(child.type === "array" ? child.items : child, depth + 1)}
    {/each}
  {/if}
{/snippet}

<RcPanel title="API spec" description="Generated OpenAPI 3.1 for this gateway." {index}>
  {#snippet actions()}
    <div class="segmented" role="radiogroup" aria-label="Spec view">
      <span class="segmented-pill" style="transform: translateX({view === 'docs' ? 0 : 100}%)"></span>
      <button type="button" role="radio" aria-checked={view === "docs"} class:on={view === "docs"} onclick={() => (view = "docs")}>Docs</button>
      <button type="button" role="radio" aria-checked={view === "json"} class:on={view === "json"} onclick={() => (view = "json")}>JSON</button>
    </div>
    <RcButton onclick={() => copier.copy(json, "spec")} disabled={!doc} title="Copy JSON" label="Copy spec JSON">{#if copier.copied === "spec"}<CheckIcon size={12} class="rc-ok" />{:else}<CopySimpleIcon size={12} />{/if}</RcButton>
    <RcButton onclick={() => doc && downloadJSON(`${slugify(gateway.name)}.openapi.json`, doc)} disabled={!doc} title="Download .openapi.json" label="Download spec"><DownloadSimpleIcon size={12} /></RcButton>
  {/snippet}

  {#if error}<p class="text-[11.5px] text-[var(--accent-red)]">{error}</p>
  {:else if !doc}<p class="rc-empty">{loading ? "Generating spec…" : "No spec available."}</p>
  {:else if view === "json"}
    {#if jsonView}<FormattedMessageViewer raw={json} formatted={jsonView.formatted} formattedHtml={jsonView.formattedHtml} formattedOpenByDefault rawOpenByDefault={false} formattedContentClass="text-[11px] text-foreground" formattedMaxHeightClass="max-h-[36rem]" />{/if}
  {:else}
    <div class="flex items-center flex-wrap gap-2 mb-2.5 text-[11px] text-[var(--text-tertiary)]">
      <span>OpenAPI {doc.openapi}</span><span>·</span><span>{doc.info.version}</span>
      {#each doc.servers ?? [] as server (server.url)}<span>·</span><span class="font-mono">{server.url}</span>{/each}
    </div>
    {#if !operations.length}<p class="rc-empty">No operations — this gateway has no routes yet.</p>
    {:else}
      <div class="flex flex-col divide-y divide-[var(--border-subtle)]">
        {#each operations as { key, method, path, op } (key)}
          {@const isOpen = !!open[key]}
          {@const params = op.parameters ?? []}
          {@const media = op.requestBody?.content?.["application/json"]}
          {@const target = op["x-tarn-integration"]?.target ? parseTarget(op["x-tarn-integration"].target) : null}
          <div class="overflow-hidden" class:open={isOpen}>
            <button type="button" class="op-head" aria-expanded={isOpen} onclick={() => (open[key] = !isOpen)}>
              <CaretRightIcon size={10} class="caret" />
              <RcTonePill tone={methodTone(method)}>{methodLabel(method)}</RcTonePill>
              <span class="flex-1 min-w-0 truncate font-mono text-[12px] text-[var(--text-primary)]">{path}</span>
              {#if target}<span class="shrink-0 max-w-[40%] truncate font-mono text-[10.5px] text-[var(--text-tertiary)]">{target.kind} {target.name}</span>{/if}
            </button>
            {#if isOpen}
              <div class="border-t border-[var(--border-subtle)] p-2.5 flex flex-col gap-1.5">
                {#if op.operationId}<div class="flex gap-2 text-[11px]"><span class="text-[var(--text-tertiary)]">operationId</span><span class="font-mono text-[var(--text-secondary)]">{op.operationId}</span></div>{/if}
                {#if params.length}
                  <p class="mt-1.5 font-mono text-[10px] text-[var(--text-tertiary)]">Parameters</p>
                  <div class="fields">{#each params as p (p.in + p.name)}<div class="field"><span class="text-[var(--text-primary)]">{p.name}</span><span class="text-[var(--text-tertiary)]">{p.in}</span>{#if p.required}<span class="ml-auto text-[10px] text-[var(--accent-amber)]">required</span>{/if}</div>{/each}</div>
                {/if}
                {#if media}
                  <p class="mt-1.5 font-mono text-[10px] text-[var(--text-tertiary)]">Request body · application/json{op.requestBody?.required ? "" : " · optional"}</p>
                  {#if media.schema?.properties}<div class="fields">{@render schemaRows(media.schema, 0)}</div>
                  {:else}<p class="rc-empty">{schemaType(media.schema)} — no example to infer fields from.</p>{/if}
                  {#if media.example !== undefined}
                    {@const ex = JSON.stringify(media.example, null, 2)}
                    {@const exView = formatJSONForViewer(ex)}
                    <p class="mt-1.5 font-mono text-[10px] text-[var(--text-tertiary)]">Example</p>
                    {#if exView}<FormattedMessageViewer raw={ex} formatted={exView.formatted} formattedHtml={exView.formattedHtml} formattedContentClass="text-[11px] text-foreground" formattedMaxHeightClass="max-h-[18rem]" />{/if}
                  {/if}
                {/if}
                {#if !params.length && !media}<p class="rc-empty">No parameters or request body.</p>{/if}
                <OpenAPITry apiId={gateway.apiId} method={methodLabel(method)} {path} {params} hasBody={!!media} example={media?.example} />
              </div>
            {/if}
          </div>
        {/each}
      </div>
    {/if}
  {/if}
</RcPanel>

<style>
  .segmented { position: relative; display: inline-grid; grid-template-columns: repeat(2, 56px); padding: 2px; border-radius: 8px; border: 1px solid var(--border-subtle); background: var(--bg-app); }
  .segmented-pill { position: absolute; top: 2px; bottom: 2px; left: 2px; width: 56px; border-radius: 6px; background: var(--bg-stage); border: 1px solid var(--border-default); transition: transform 280ms var(--ease-snappy); }
  .segmented button { position: relative; height: 22px; font-size: 11.5px; color: var(--text-tertiary); }
  .segmented button.on { color: var(--text-primary); }
  .op-head { display: flex; align-items: center; gap: 8px; width: 100%; padding: 7px 2px; min-width: 0; text-align: left; }
  .op-head :global(.caret) { flex-shrink: 0; color: var(--text-tertiary); transition: transform 200ms var(--ease-snappy); }
  .open .op-head :global(.caret) { transform: rotate(90deg); }
  .fields { display: flex; flex-direction: column; border: 1px solid var(--border-subtle); border-radius: 8px; overflow: hidden; }
  .field { display: flex; align-items: center; gap: 10px; padding: 5px 10px 5px calc(10px + var(--depth, 0) * 14px); font: 11px var(--font-mono, ui-monospace, monospace); }
  .field + .field { border-top: 1px solid var(--border-subtle); }
</style>
