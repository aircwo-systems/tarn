<script lang="ts">
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcStat from "#lib/components/rack/rc-stat.svelte";
  import RcKv from "#lib/components/rack/rc-kv.svelte";
  import RcTonePill, { type Tone } from "#lib/components/rack/rc-tone-pill.svelte";
  import RcListRow from "#lib/components/rack/rc-list-row.svelte";
  import FormattedMessageViewer from "#lib/components/common/formatted-message-viewer.svelte";
  import ExecutionHistory from "./execution-history.svelte";
  import { formatJSONForViewer } from "#lib/json-format";
  import type { StateMachineSummary } from "#lib/types";

  let { machine }: { machine: StateMachineSummary } = $props();

  const fmt = new Intl.NumberFormat("en-GB");
  const executions = $derived(machine.executions ?? []);
  let selectedExecArn = $state<string | null>(null);
  const selected = $derived(executions.find((e) => e.arn === selectedExecArn) ?? executions[0] ?? null);
  const succeeded = $derived(executions.filter((e) => e.status === "SUCCEEDED").length);
  const failed = $derived(executions.filter((e) => ["FAILED", "TIMED_OUT", "ABORTED"].includes(e.status)).length);
  const running = $derived(executions.filter((e) => e.status === "RUNNING").length);
  const defFormatted = $derived(machine.definition ? formatJSONForViewer(machine.definition) : null);

  const fmtTime = (v?: string, fb = "—") => { if (!v) return fb; const d = new Date(v); return Number.isNaN(d.getTime()) ? v : d.toLocaleString(); };
  const execTone = (s: string): Tone => (s === "SUCCEEDED" ? "green" : s === "RUNNING" ? "amber" : ["FAILED", "TIMED_OUT", "ABORTED"].includes(s) ? "red" : "neutral");
</script>

<div class="detail rc-detail">
  <header class="rc-hero">
    <div class="identity">
      <div class="title-row">
        <h1 title={machine.name}>{machine.name}</h1>
        <RcTonePill tone="neutral">{machine.type.toLowerCase()}</RcTonePill>
        <RcTonePill tone={machine.status === "ACTIVE" ? "green" : machine.status === "DELETING" ? "amber" : "neutral"}>{machine.status.toLowerCase()}</RcTonePill>
      </div>
      <p class="subline"><span>{executions.length} execution{executions.length === 1 ? "" : "s"}</span><i></i><span>created {fmtTime(machine.createdAt)}</span></p>
    </div>
  </header>

  <div class="rc-stats">
    <RcStat label="Executions" value={fmt.format(executions.length)} sub="total runs" />
    <RcStat label="Succeeded" value={fmt.format(succeeded)} sub="completed" tone={succeeded ? "green" : undefined} />
    <RcStat label="Failed" value={fmt.format(failed)} sub="failed · timed out · aborted" tone={failed ? "red" : undefined} />
    <RcStat label="Running" value={fmt.format(running)} sub="in progress" tone={running ? "amber" : undefined} />
  </div>

  <RcPanel title="Executions" description={executions.length ? "Select a run to inspect its history." : "Start one with the CLI or SDK."} index={0}>
    {#if !executions.length}<p class="rc-empty">No executions yet.</p>
    {:else}
      <div class="rc-rows mb-1">
        {#each executions as ex (ex.arn)}
          <RcListRow mono title={ex.name} sub={fmtTime(ex.startDate, "")} selected={ex.arn === selected?.arn} onclick={() => (selectedExecArn = ex.arn)}>
            {#snippet trailing()}<RcTonePill tone={execTone(ex.status)}>{ex.status.toLowerCase()}</RcTonePill>{/snippet}
          </RcListRow>
        {/each}
      </div>
      {#if selected}{#key selected.arn}<div class="mt-3 border-t border-[var(--border-subtle)] pt-1 max-h-[32rem] overflow-y-auto"><ExecutionHistory execution={selected} /></div>{/key}{/if}
    {/if}
  </RcPanel>

  <RcPanel title="Definition" index={1}>
    {#if machine.definition}
      <FormattedMessageViewer raw={machine.definition} formatted={defFormatted?.formatted} formattedHtml={defFormatted?.formattedHtml} formattedLabel="JSON" rawLabel="Raw" formattedContentClass="text-[11px] text-foreground" rawContentClass="text-[11px] text-muted-foreground" formattedMaxHeightClass="max-h-[20rem]" rawMaxHeightClass="max-h-[20rem]" />
    {:else}<p class="rc-empty">Definition not available.</p>{/if}
  </RcPanel>

  <RcPanel title="Configuration" index={2}>
    <RcKv items={[{ label: "Type", value: machine.type, mono: true }, { label: "Status", value: machine.status, mono: true }, { label: "Created", value: fmtTime(machine.createdAt), mono: true }, ...(machine.roleArn ? [{ label: "Role", value: machine.roleArn, mono: true, dim: true }] : []), { label: "ARN", value: machine.arn, mono: true, dim: true }]} />
  </RcPanel>
</div>
