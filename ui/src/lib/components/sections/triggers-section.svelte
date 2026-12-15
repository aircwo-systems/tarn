<script lang="ts">
  import { onMount } from "svelte";
  import { MagnifyingGlassIcon, SidebarSimpleIcon } from "phosphor-svelte";
  import ResourceSection from "./resource-section.svelte";
  import RcListRow from "#lib/components/rack/rc-list-row.svelte";
  import RcTonePill from "#lib/components/rack/rc-tone-pill.svelte";
  import TriggerDetail, { triggerStateTone, type TriggerRow } from "#lib/components/triggers/trigger-detail.svelte";
  import { matchesResourceType } from "#lib/filter-utils";
  import { hashParams, replaceHash } from "#lib/section-helpers";
  import { getDashboard, getDashboardFilters, matchesTagFilter } from "#lib/state.svelte";

  let { sidebarCollapsed = false, onToggleSidebar = () => {} }: { sidebarCollapsed?: boolean; onToggleSidebar?: () => void } = $props();

  const dashboard = getDashboard(), filters = getDashboardFilters();
  const data = $derived(matchesResourceType("trigger", filters.tagFilter) ? dashboard.data : null);
  const tag = $derived(filters.tagFilter);

  const fnName = (ep: string) => (ep.includes(":function:") ? ep.split(":function:")[1].split(":")[0] || ep : ep);
  const qName = (ep: string) => (ep.startsWith("arn:aws:sqs:") ? ep.split(":").at(-1) || ep : ep.slice(ep.lastIndexOf("/") + 1) || ep);
  const kv = (pairs: Array<[string, string]>) => pairs.map(([label, value]) => ({ label, value }));

  const triggerRows = $derived.by<TriggerRow[]>(() => {
    const hasTag = tag.trim().length > 0;
    const fns = new Map((data?.functions ?? []).filter((f) => matchesTagFilter(f.tags, tag)).map((f) => [f.name, f]));
    const qs = new Map((data?.queues ?? []).filter((q) => matchesTagFilter(q.tags, tag)).map((q) => [q.name, q]));
    const topics = new Map((data?.topics ?? []).filter((t) => matchesTagFilter(t.tags, tag)).map((t) => [t.name, t]));
    const gws = new Map((data?.gateways ?? []).filter((g) => matchesTagFilter(g.tags, tag)).map((g) => [g.apiId, g]));

    const mappings = (data?.eventSourceMappings ?? []).filter((m) => !hasTag || fns.has(m.functionName) || qs.has(m.queueName) || (m.sourceType === "dynamodb-stream" && !!m.sourceName));
    const sqs: TriggerRow[] = mappings.filter((m) => (m.sourceType ?? "sqs") !== "dynamodb-stream").map((m) => {
      const q = qs.get(m.queueName), srcArn = m.eventSourceArn ?? q?.arn ?? q?.url ?? "";
      return {
        id: m.uuid, type: "SQS", sourceName: m.queueName, sourceArn: q?.arn ?? q?.url ?? m.queueName,
        targetName: m.functionName, targetArn: fns.get(m.functionName)?.arn ?? m.functionName,
        state: m.state, detail: `Batch ×${m.batchSize}`, detailLabel: "sqs", lastResult: m.lastResult,
        detailFields: kv([["Source", m.queueName], ["Target", m.functionName], ["State", m.state], ["Batch Size", String(m.batchSize)], ["Mapping UUID", m.uuid], ["Source ARN", srcArn]]),
      };
    });
    const ddb: TriggerRow[] = mappings.filter((m) => m.sourceType === "dynamodb-stream").map((m) => {
      const src = m.sourceName || m.queueName || m.eventSourceArn || "--";
      return {
        id: `dynamodb-${m.uuid}`, type: "DYNAMODB", sourceName: src, sourceArn: m.eventSourceArn ?? src,
        targetName: m.functionName, targetArn: fns.get(m.functionName)?.arn ?? m.functionName,
        state: m.state, detail: `Stream mapping · Batch ×${m.batchSize}`, detailLabel: "stream", lastResult: m.lastResult,
        detailFields: kv([["Source", src], ["Target", m.functionName], ["State", m.state], ["Batch Size", String(m.batchSize)], ["Mapping UUID", m.uuid], ["Stream ARN", m.eventSourceArn ?? ""]]),
      };
    });
    const sns: TriggerRow[] = (data?.subscriptions ?? []).filter((s) => !hasTag || topics.has(s.topicName)).map((s) => {
      const p = s.protocol.toLowerCase();
      const targetName = p === "lambda" ? fnName(s.endpoint) : p === "sqs" ? qName(s.endpoint) : s.endpoint;
      const targetArn = p === "lambda" ? (fns.get(targetName)?.arn ?? s.endpoint) : p === "sqs" ? (qs.get(targetName)?.arn ?? qs.get(targetName)?.url ?? s.endpoint) : s.endpoint;
      return {
        id: `sns-${s.subscriptionArn}`, type: "SNS", sourceName: s.topicName, sourceArn: topics.get(s.topicName)?.arn ?? s.topicArn,
        targetName, targetArn, state: "Configured", detail: `${s.protocol.toUpperCase()} subscription${s.filterPolicy ? " · filter" : ""}`, detailLabel: "sns", lastResult: s.filterPolicy,
        detailFields: kv([["Topic", s.topicName], ["Protocol", s.protocol.toUpperCase()], ["Endpoint", s.endpoint], ["Raw Delivery", String(!!s.rawMessageDelivery)], ["Filter Scope", s.filterPolicyScope ?? ""], ["Subscription ARN", s.subscriptionArn]]),
      };
    });
    const eb: TriggerRow[] = (data?.eventBridgeRules ?? []).flatMap((r) => {
      const ts = r.targets ?? [];
      if (!ts.length || (hasTag && !ts.some((t) => fns.has(fnName(t.arn))))) return [];
      return ts.map((t) => {
        const tn = fnName(t.arn);
        return {
          id: `eventbridge-${r.name}-${t.id}`, type: "EVENTBRIDGE" as const, sourceName: r.name, sourceArn: r.arn,
          targetName: tn, targetArn: fns.get(tn)?.arn ?? t.arn, state: r.state, detail: `${r.scheduleExpression} · target ${t.id}`, detailLabel: "rule", lastResult: t.lastResult ?? r.lastResult,
          detailFields: kv([["Rule", r.name], ["Target", tn], ["State", r.state], ["Schedule", r.scheduleExpression], ["Target ID", t.id], ["Rule ARN", r.arn]]),
        };
      });
    });
    const api: TriggerRow[] = (data?.connections ?? []).filter((c) => c.targetKind === "apigw-lambda" || c.targetKind === "apigw-sqs").flatMap((c) => {
      const gw = gws.get(c.sourceFunction);
      if (!gw) return [];
      const tn = c.targetId || c.targetName, isL = c.targetKind === "apigw-lambda", ep = gw.apiEndpoint || gw.invokeUrl || gw.arn, integ = isL ? "AWS_PROXY" : "AWS(SQS)";
      return [{
        id: `api-${c.source}-${tn}`, type: "API" as const, sourceName: gw.name, sourceArn: ep, targetName: tn,
        targetArn: isL ? (fns.get(tn)?.arn ?? tn) : (qs.get(tn)?.arn ?? qs.get(tn)?.url ?? tn),
        state: "Configured", detail: `Integration ${integ} · Stage ${gw.defaultStage}`, detailLabel: "api",
        detailFields: kv([["Gateway", gw.name], ["Target", tn], ["Integration", integ], ["Stage", gw.defaultStage], ["Endpoint", ep]]),
      }];
    });
    return [...sqs, ...ddb, ...sns, ...eb, ...api];
  });

  type TypeFilter = "ALL" | TriggerRow["type"];
  let typeFilter = $state<TypeFilter>("ALL"), query = $state(""), selectedTriggerID = $state<string | null>(null);
  const cnt = (t: TriggerRow["type"]) => triggerRows.filter((r) => r.type === t).length;
  const sqsCount = $derived(cnt("SQS")), snsCount = $derived(cnt("SNS")), ddbCount = $derived(cnt("DYNAMODB")), ebCount = $derived(cnt("EVENTBRIDGE")), apiCount = $derived(cnt("API"));
  const typeOptions = $derived<Array<{ id: TypeFilter; label: string; count: number }>>([
    { id: "ALL", label: "All", count: triggerRows.length }, { id: "SQS", label: "SQS", count: sqsCount }, { id: "SNS", label: "SNS", count: snsCount },
    { id: "DYNAMODB", label: "DDB", count: ddbCount }, { id: "EVENTBRIDGE", label: "EB", count: ebCount }, { id: "API", label: "API", count: apiCount },
  ]);

  const visible = $derived.by(() => {
    const q = query.trim().toLowerCase(), base = typeFilter === "ALL" ? triggerRows : triggerRows.filter((t) => t.type === typeFilter);
    return q ? base.filter((t) => `${t.sourceName} ${t.targetName} ${t.type} ${t.state}`.toLowerCase().includes(q)) : base;
  });
  const selected = $derived(visible.find((t) => t.id === selectedTriggerID) ?? visible[0] ?? null);
  const select = (id: string) => { selectedTriggerID = id; replaceHash("triggers", { id }); };

  onMount(() => { const id = hashParams().get("id"); if (id) selectedTriggerID = id; });
</script>

<ResourceSection title="Triggers" description="{triggerRows.length} mappings · {sqsCount} sqs · {snsCount} sns · {ddbCount} ddb · {ebCount} eb · {apiCount} api" chipTitle={(t) => `${t.sourceName} → ${t.targetName} (${t.type} · ${t.state})`} slug="triggers" {sidebarCollapsed} {onToggleSidebar} items={visible} totalCount={triggerRows.length} empty={!triggerRows.length} selectedId={selected?.id ?? null} getId={(t) => t.id} onSelect={(id) => select(id)} bind:query searchPlaceholder="Filter triggers..." listLabel="Trigger list" overviewLabel="Triggers overview" switcherLabel="Trigger switcher" skeletonCount={6}>
  {#snippet emptyState()}<h2>No triggers yet</h2><p>Wire a queue, topic, rule or route to a function and the mapping appears here.</p>{/snippet}
  {#snippet toolbarStats()}
    {#each [["green", sqsCount, "sqs", "SQS"], ["red", snsCount, "sns", "SNS"], ["purple", ddbCount, "ddb", "DynamoDB"], ["blue", apiCount, "api", "API"]] as const as [dot, n, short, full] (short)}
      <span class="toolbar-stat" title="{n} {full} triggers"><span class="status-dot {dot}"></span><span>{n} {short}</span></span>
    {/each}
  {/snippet}
  {#snippet chip(t)}
    {@const tone = triggerStateTone(t.state)}
    <span class="chip-dot" style:background={tone === "green" ? "var(--accent-green, #10b981)" : tone === "amber" ? "var(--accent-amber, #f59e0b)" : tone === "red" ? "var(--accent-red, #fb7185)" : "var(--text-tertiary)"}></span>
    <span class="chip-name">{t.sourceName} → {t.targetName}</span><span class="chip-badge">{t.type}</span>
  {/snippet}
  {#snippet list({ onKeydown, toggleListCollapse })}
    <div class="flex gap-1 p-[3px] rounded-lg bg-[var(--bg-element)] border border-[var(--border-subtle)] mb-2" role="group" aria-label="Trigger type filter">
      {#each typeOptions as opt (opt.id)}
        <button type="button" class="flex-1 inline-flex items-center justify-center gap-1 h-[26px] rounded-md text-[11px] font-medium cursor-pointer {typeFilter === opt.id ? 'bg-white dark:bg-[var(--bg-surface,#1e1e24)] text-[var(--text-primary)] shadow-xs dark:shadow-none' : 'text-[var(--text-secondary)]'}" onclick={() => (typeFilter = opt.id)} aria-pressed={typeFilter === opt.id}>{opt.label}<span class="text-[10px] tabular-nums opacity-70">{opt.count}</span></button>
      {/each}
    </div>
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div class="sec-list" onkeydown={onKeydown}>
      <div class="search-row">
        <label class="sec-search"><MagnifyingGlassIcon size={12} /><input placeholder="Filter triggers" bind:value={query} aria-label="Filter triggers" /><span class="count">{visible.length}</span></label>
        <button type="button" class="collapse-list-btn" onclick={toggleListCollapse} title="Collapse trigger list" aria-label="Collapse trigger list"><SidebarSimpleIcon size={13} /></button>
      </div>
      <div class="sec-rows">
        {#each visible as t (t.id)}
          <RcListRow mono title="{t.sourceName} → {t.targetName}" sub="{t.type} · {t.detail}" selected={t.id === selected?.id} onclick={() => select(t.id)}>
            {#snippet trailing()}<RcTonePill tone={triggerStateTone(t.state)}>{t.state.toLowerCase()}</RcTonePill>{/snippet}
          </RcListRow>
        {:else}<p class="sec-none">No match for “{query}”</p>{/each}
      </div>
    </div>
  {/snippet}
  {#snippet detail()}
    {#if selected}{#key selected.id}<TriggerDetail trigger={selected} />{/key}
    {:else}<div class="sec-blank"><h2>Nothing selected</h2><p>No {typeFilter === "ALL" ? "" : `${typeFilter.toLowerCase()} `}triggers match. Pick another type.</p></div>{/if}
  {/snippet}
</ResourceSection>
