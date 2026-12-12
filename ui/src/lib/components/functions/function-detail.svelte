<script lang="ts">
  import { CheckIcon, CopyIcon, ListBulletsIcon, PathIcon, PlayIcon } from "phosphor-svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcStat from "#lib/components/rack/rc-stat.svelte";
  import RcKv from "#lib/components/rack/rc-kv.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import RcTonePill, { type Tone } from "#lib/components/rack/rc-tone-pill.svelte";
  import FunctionInvocations from "./function-invocations.svelte";
  import FunctionLinksList, { type LinkItem } from "./function-links-list.svelte";
  import FunctionLogs from "./function-logs.svelte";
  import FunctionEnvironment from "./function-environment.svelte";
  import FunctionInvoke from "./function-invoke.svelte";
  import { createCopier } from "#lib/clipboard.svelte";
  import { configuredCallers, dependencies, inputExamples, invocationsFromTraces, observedCallers, percentile, type FunctionCaller } from "#lib/function-links";
  import { functionToHcl } from "#lib/function-hcl";
  import { formatMs, spanKindLabel } from "#lib/trace-utils";
  import { formatBytes, formatDate, kmsKeyItem, timeAgo } from "#lib/utils";
  import type { FunctionSummary, OverviewResponse } from "#lib/types";

  let { fn, data }: { fn: FunctionSummary; data: OverviewResponse | null } = $props();

  const fmt = new Intl.NumberFormat("en-GB"), copier = createCopier();
  const invocations = $derived(invocationsFromTraces(fn, data?.recentTraces));
  const configured = $derived(configuredCallers(fn, data));
  const observed = $derived(observedCallers(invocations));
  const deps = $derived(dependencies(fn, data, invocations));
  const examples = $derived(inputExamples(fn, data));
  const durations = $derived(invocations.map((i) => i.durationMs));
  const errorCount = $derived(invocations.filter((i) => i.status === "error").length);
  const errorRate = $derived(invocations.length ? Math.round((errorCount / invocations.length) * 100) : 0);
  const stateTone = $derived<Tone>((() => { const s = fn.state.toLowerCase(); return s === "active" ? "green" : s === "pending" ? "amber" : s === "failed" || s === "inactive" ? "red" : "neutral"; })());

  const CALLER_TAG: Record<FunctionCaller["kind"], string> = { gateway: "API", queue: "SQS", stream: "Stream", eventbridge: "Rule", topic: "SNS", stepfunctions: "SFN", observed: "Seen" };
  const callerTone = (s: FunctionCaller["state"]): LinkItem["tone"] => (s === "error" ? "red" : s === "warn" ? "amber" : s === "off" ? "muted" : undefined);

  const callerItems = $derived<LinkItem[]>([
    ...configured.map((c) => ({ key: c.key, tag: CALLER_TAG[c.kind], label: c.label, detail: c.detail, href: c.href, tone: callerTone(c.state), trailing: c.state === "off" ? "off" : undefined })),
    ...observed.filter((o) => !configured.some((c) => o.label === c.label || o.label.endsWith(c.label))).map((o) => ({ key: o.key, tag: CALLER_TAG.observed, label: o.label, detail: o.detail })),
  ]);
  const depItems = $derived<LinkItem[]>(deps.map((d) => ({ key: d.key, tag: spanKindLabel(d.kind), label: d.name, detail: d.detail, tone: d.errors ? "red" : undefined, trailing: d.calls ? `${d.calls}×${d.errors ? ` · ${d.errors} err` : ""}` : undefined })));
  const tags = $derived(Object.entries(fn.tags ?? {}));
  const logsHref = $derived(`#logs?groups=${encodeURIComponent(`/aws/lambda/${fn.name}`)}`);
  const openTrace = (id: string) => { window.location.hash = `xray?trace=${encodeURIComponent(id)}`; };
</script>

<div class="detail rc-detail">
  <header class="rc-hero">
    <div class="identity">
      <div class="title-row"><h1 title={fn.name}>{fn.name}</h1><RcTonePill tone={stateTone}>{fn.state.toLowerCase()}</RcTonePill></div>
      <p class="subline"><span>{fn.runtime}</span><i></i><span>{fn.memoryMB} MB</span><i></i><span>{fn.timeoutSec}s timeout</span>{#if fn.lastInvokedAt}<i></i><span>invoked {timeAgo(fn.lastInvokedAt)}</span>{/if}</p>
    </div>
    <div class="hero-actions">
      <RcButton variant="primary" onclick={() => document.getElementById("invoke-panel")?.scrollIntoView({ behavior: "smooth" })}><PlayIcon size={12} weight="fill" />Test</RcButton>
      <RcButton href={logsHref}><ListBulletsIcon size={12} />Logs</RcButton>
      <RcButton href="#xray"><PathIcon size={12} />Traces</RcButton>
      <RcButton onclick={() => copier.copy(functionToHcl(fn), "hcl")}>{#if copier.copied === "hcl"}<CheckIcon size={12} class="rc-ok" />Copied{:else}<CopyIcon size={12} />Terraform{/if}</RcButton>
    </div>
  </header>

  <div class="rc-stats" style:--cols="5">
    <RcStat label="Invocations" value={fmt.format(fn.invocations ?? 0)} sub="since start" />
    <RcStat label="Messages" value={fmt.format(fn.messagesProcessed)} sub="records handled" />
    <RcStat label="p50" value={durations.length ? formatMs(percentile(durations, 50)) : "--"} sub="{invocations.length} traced" />
    <RcStat label="p95" value={durations.length ? formatMs(percentile(durations, 95)) : "--"} sub="of {fn.timeoutSec}s budget" />
    <RcStat label="Errors" value={invocations.length ? `${errorRate}%` : "--"} sub="{errorCount} of {invocations.length}" tone={errorCount ? "red" : undefined} />
  </div>

  <div id="invoke-panel">
    <FunctionInvoke functionName={fn.name} {examples} onTraceOpen={openTrace} onLogsOpen={(grp, strm) => { window.location.hash = strm ? `logs?groups=${encodeURIComponent(grp)}&stream=${encodeURIComponent(strm)}` : `logs?groups=${encodeURIComponent(grp)}`; }} />
  </div>

  <RcPanel title="Recent invocations" description="Reconstructed from recorded traces. Select one to open its trace." index={2}>
    {#if !invocations.length}<p class="rc-empty">No traced invocations yet. Invoke the function through an API route, queue, rule or the SDK.</p>
    {:else}<FunctionInvocations {invocations} timeoutSec={fn.timeoutSec} onopen={openTrace} />{/if}
  </RcPanel>

  <div class="rc-split">
    <RcPanel title="Callers" description="Configured triggers and callers seen in traces." index={1}><FunctionLinksList items={callerItems} empty="Nothing is wired to this function yet." /></RcPanel>
    <RcPanel title="Reaches" description="Resources this function talks to." index={2}><FunctionLinksList items={depItems} empty="No downstream calls observed." /></RcPanel>
  </div>

  {#if examples.length}
    <RcPanel title="Input" description="Example request bodies declared on routes that target this function." index={3}>
      <div class="flex flex-col gap-2.5">{#each examples as ex (ex.label)}<figure><figcaption class="font-mono text-[11px] text-[var(--text-secondary)] mb-1.5">{ex.label}</figcaption><pre class="rc-code max-h-[220px]">{ex.body}</pre></figure>{/each}</div>
    </RcPanel>
  {/if}

  <RcPanel title="Latest logs" index={4}>
    {#snippet actions()}<RcButton small variant="ghost" href={logsHref}>Open in Logs</RcButton>{/snippet}
    <FunctionLogs functionName={fn.name} revision={fn.invocations ?? 0} />
  </RcPanel>

  <RcPanel title="Configuration" index={5}>
    {#snippet actions()}<RcButton small variant="ghost" onclick={() => copier.copy(fn.arn, "arn")}>{#if copier.copied === "arn"}<CheckIcon size={11} class="rc-ok" />Copied{:else}<CopyIcon size={11} />ARN{/if}</RcButton>{/snippet}
    <RcKv items={[
      { label: "Runtime", value: fn.runtime, mono: true }, { label: "Memory", value: `${fn.memoryMB} MB`, mono: true },
      { label: "Timeout", value: `${fn.timeoutSec}s`, mono: true }, { label: "Code size", value: formatBytes(fn.codeSize), mono: true },
      { label: "Layers", value: fn.layers > 0 ? String(fn.layers) : "none", mono: true, dim: fn.layers === 0 },
      { label: "Version", value: fn.version, mono: true }, { label: "Modified", value: formatDate(fn.lastModified) },
      kmsKeyItem(fn.kmsKeyArn, "aws/lambda"), { label: "ARN", value: fn.arn, mono: true, dim: true },
    ]} />
    {#if tags.length}<div class="rc-tags">{#each tags as [k, v] (k)}<span class="rc-tag"><span>{k}</span>{v}</span>{/each}</div>{/if}
  </RcPanel>

  {#key fn.lastModified}<FunctionEnvironment name={fn.name} keys={fn.environmentKeys ?? []} />{/key}
</div>
