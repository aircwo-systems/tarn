<script lang="ts">
  import { DownloadSimpleIcon, XIcon, CopyIcon, CheckIcon } from "phosphor-svelte";
  import type { GatewaySummary } from "#lib/types";
  import {
    slugify, normalizeTemplate, parseTarget,
    buildPostmanCollection, buildPostmanEnvironment, downloadJSON,
  } from "#lib/postman";

  let { gateway, onClose, showClose = true }: {
    gateway: GatewaySummary;
    onClose?: (() => void) | undefined;
    showClose?: boolean;
  } = $props();

  let urlCopied = $state(false);
  const INTEGRATION_LABELS: Record<string, string> = {
    AWS_PROXY: "Lambda Proxy", AWS: "AWS", HTTP_PROXY: "HTTP Proxy", HTTP: "HTTP", MOCK: "Mock",
  };

  function copyInvokeUrl() {
    navigator.clipboard.writeText(gateway.invokeUrl).then(() => {
      urlCopied = true;
      setTimeout(() => { urlCopied = false; }, 1500);
    });
  }

  function routeParts(routeKey: string) {
    if (routeKey === "$default") return { method: "$default", path: "/" };
    const i = routeKey.indexOf(" ");
    return i === -1
      ? { method: "ANY", path: routeKey }
      : { method: routeKey.slice(0, i), path: routeKey.slice(i + 1) || "/" };
  }

  type BadgeVariant = "default" | "secondary" | "amber" | "outline" | "destructive";
  const BADGE_BASE = "inline-flex h-5 w-fit shrink-0 items-center justify-center overflow-hidden rounded-4xl border border-transparent px-2 py-0.5 text-xs font-medium whitespace-nowrap transition-colors";
  const BADGE_VARIANT: Record<BadgeVariant, string> = {
    default: "bg-primary text-primary-foreground",
    secondary: "bg-secondary text-secondary-foreground",
    destructive: "bg-destructive/10 text-destructive dark:bg-destructive/20",
    amber: "bg-amber/10 text-amber dark:bg-amber/20",
    outline: "border-border text-foreground",
  };
  const badgeClass = (variant: BadgeVariant, extra = "") => `${BADGE_BASE} ${BADGE_VARIANT[variant]} ${extra}`;

  function methodBadgeVariant(method: string): BadgeVariant {
    const m = method.toUpperCase();
    if (m === "GET") return "default";
    if (m === "POST" || m === "PUT" || m === "PATCH") return "amber";
    if (m === "DELETE") return "destructive";
    return m === "$DEFAULT" ? "secondary" : "outline";
  }

  const attributes = $derived([
    { label: "API ID", value: gateway.apiId, cls: "font-mono text-foreground break-all" },
    { label: "Endpoint", value: gateway.apiEndpoint || gateway.invokeUrl, cls: "font-mono text-foreground break-all" },
    { label: "Routes", value: String(gateway.routes), cls: "font-mono text-foreground" },
    { label: "Integrations", value: String(gateway.integrations), cls: "font-mono text-foreground" },
    { label: "Stages", value: String(gateway.stages), cls: "font-mono text-foreground" },
    ...(gateway.description ? [{ label: "Description", value: gateway.description, cls: "text-foreground break-words" }] : []),
    { label: "ARN", value: gateway.arn, cls: "font-mono text-[11px] text-muted-foreground/70 break-all" },
  ]);
</script>

<section class="flex h-full min-h-0 flex-col overflow-hidden rounded-lg border border-border/70 bg-background/60">
  <div class="flex items-center justify-between border-b border-border px-3 py-2 shrink-0">
    <div class="min-w-0">
      <div class="flex items-center gap-2 min-w-0">
        <p class="truncate text-sm font-semibold text-foreground">{gateway.name}</p>
        <span class={badgeClass("secondary")}>{gateway.protocolType}</span>
        <span class={badgeClass("outline", "text-[10px] px-1 py-0 font-mono")}>{gateway.version}</span>
      </div>
      {#if gateway.defaultStage}
        <p class="mt-0.5 font-mono text-[10px] text-muted-foreground/70">stage: {gateway.defaultStage}</p>
      {/if}
    </div>
    {#if showClose}
      <button
        type="button" onclick={() => onClose?.()} aria-label="Close gateway panel"
        class="ml-2 flex h-7 w-7 shrink-0 items-center justify-center rounded-md text-muted-foreground transition-colors hover:bg-background-subtle hover:text-foreground"
      >
        <XIcon size={14} />
      </button>
    {/if}
  </div>

  <div class="flex items-center gap-2 border-b border-border px-3 py-2 shrink-0">
    <span class="font-mono text-[10px] uppercase tracking-wide text-muted-foreground/70 shrink-0">Invoke</span>
    <code class="flex-1 truncate font-mono text-[11px] text-muted-foreground">{gateway.invokeUrl}</code>
    <button
      type="button" onclick={copyInvokeUrl} aria-label="Copy invoke URL" title={urlCopied ? "Copied!" : "Copy invoke URL"}
      class="flex h-6 w-6 shrink-0 items-center justify-center rounded text-muted-foreground/70 hover:text-foreground transition-colors"
    >
      {#if urlCopied}<CheckIcon size={12} class="text-primary" />{:else}<CopyIcon size={12} />{/if}
    </button>
  </div>

  <div class="flex-1 overflow-y-auto px-3 py-3 space-y-2">
    <p class="text-[10px] font-mono uppercase tracking-wide text-muted-foreground/70">
      Routes &amp; Integrations
      <span class="ml-1 text-muted-foreground">{gateway.routeDetails?.length ?? gateway.routes}</span>
    </p>

    {#if gateway.routeDetails?.length}
      {#each gateway.routeDetails as detail (detail.routeKey)}
        {@const target = detail.integrationTarget ? parseTarget(detail.integrationTarget) : null}
        {@const templates = Object.entries(detail.requestTemplates ?? {})}
        {@const params = Object.entries(detail.requestParameters ?? {})}
        <div class="overflow-hidden rounded-md border border-border bg-background-subtle/70">
          <div class="flex items-center gap-2 px-2.5 py-2">
            <span class={badgeClass(methodBadgeVariant(detail.method ?? ""))}>{detail.method ?? "—"}</span>
            <span class="flex-1 truncate font-mono text-xs text-foreground">{detail.path ?? detail.routeKey}</span>
            {#if detail.integrationType}
              <span class="shrink-0 font-mono text-[10px] text-muted-foreground/70">
                {INTEGRATION_LABELS[detail.integrationType] ?? detail.integrationType}
              </span>
            {/if}
          </div>

          {#if target}
            <div class="flex items-center gap-2 border-t border-border/60 px-2.5 py-1.5">
              <span class="shrink-0 rounded border border-border bg-background px-1.5 py-0.5 font-mono text-[10px] text-muted-foreground">{target.kind}</span>
              <span class="truncate font-mono text-[11px] text-muted-foreground">{target.name}</span>
            </div>
          {/if}

          {#each templates as [contentType, template] (contentType)}
            <div class="border-t border-border/60 overflow-hidden">
              <div class="flex items-center justify-between border-b border-border/40 px-2.5 py-1">
                <span class="font-mono text-[10px] text-muted-foreground/70">{contentType}</span>
                <span class="font-mono text-[10px] tracking-widest text-muted-foreground/70/60">template</span>
              </div>
              <pre class="overflow-x-auto p-2.5 font-mono text-[11px] leading-relaxed text-muted-foreground whitespace-pre">{normalizeTemplate(template)}</pre>
            </div>
          {/each}

          {#if params.length}
            <div class="border-t border-border/60 overflow-hidden">
              <div class="border-b border-border/40 px-2.5 py-1">
                <span class="font-mono text-[10px] text-muted-foreground/70">parameters</span>
              </div>
              <div class="space-y-1 p-2.5">
                {#each params as [key, value] (key)}
                  <div class="flex items-baseline gap-2 font-mono text-[11px]">
                    <span class="text-muted-foreground/70 shrink-0">{key}</span>
                    <span class="text-muted-foreground break-all">{value}</span>
                  </div>
                {/each}
              </div>
            </div>
          {/if}
        </div>
      {/each}
    {:else if gateway.routeKeys?.length}
      {#each gateway.routeKeys as routeKey (routeKey)}
        {@const route = routeParts(routeKey)}
        <div class="flex items-center gap-2 rounded-md border border-border bg-background-subtle/70 px-2.5 py-2">
          <span class={badgeClass(methodBadgeVariant(route.method))}>{route.method}</span>
          <span class="font-mono text-xs text-foreground">{route.path}</span>
        </div>
      {/each}
    {:else}
      <p class="py-2 text-xs text-muted-foreground/70">No routes configured for this gateway.</p>
    {/if}
  </div>

  <div class="border-t border-border px-3 py-3 shrink-0">
    <p class="mb-2 text-[10px] font-mono uppercase tracking-wide text-muted-foreground/70">Attributes</p>
    <div class="space-y-1.5 text-xs">
      {#each attributes as attr}
        <div class="grid grid-cols-[5.5rem_1fr] gap-2">
          <span class="text-muted-foreground/70">{attr.label}</span>
          <span class={attr.cls}>{attr.value}</span>
        </div>
      {/each}
    </div>
  </div>

  <div class="border-t border-border px-3 py-3 shrink-0">
    <div class="flex items-center justify-between gap-2">
      <div>
        <p class="text-[10px] font-mono uppercase tracking-wide text-muted-foreground/70">Postman Export</p>
        <p class="mt-0.5 text-[11px] text-muted-foreground/70">
          Use the Postman Desktop Agent for local requests. Run Chaos Probe to enrich with examples.
        </p>
      </div>
      <div class="flex gap-2 shrink-0">
        <button
          type="button"
          onclick={() => downloadJSON(`${slugify(gateway.name)}.postman_collection.json`, buildPostmanCollection(gateway))}
          class="inline-flex items-center gap-1 rounded-md border border-primary/50 bg-primary/10 px-3 py-1.5 text-xs text-primary hover:bg-primary/20"
        >
          <DownloadSimpleIcon size={12} />Collection
        </button>
        <button
          type="button"
          onclick={() => downloadJSON(`${slugify(gateway.name)}.postman_environment.json`, buildPostmanEnvironment(gateway))}
          class="inline-flex items-center gap-1 rounded-md border border-border bg-background px-3 py-1.5 text-xs text-foreground transition-colors hover:bg-background-subtle"
        >
          <DownloadSimpleIcon size={12} />Env
        </button>
      </div>
    </div>
  </div>
</section>
