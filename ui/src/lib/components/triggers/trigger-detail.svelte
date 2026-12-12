<script lang="ts" module>
  export interface TriggerRow {
    id: string; type: "SQS" | "SNS" | "API" | "EVENTBRIDGE" | "DYNAMODB";
    sourceName: string; sourceArn: string; targetName: string; targetArn: string;
    state: string; detail: string; detailLabel: string;
    detailFields: Array<{ label: string; value: string }>; lastResult?: string;
  }
  export function triggerStateTone(state: string): "green" | "amber" | "red" | "neutral" {
    const s = state.toLowerCase();
    return ["enabled", "active", "configured"].includes(s) ? "green" : ["creating", "updating", "pending"].includes(s) ? "amber" : s.includes("fail") || s === "disabled" ? "red" : "neutral";
  }
</script>

<script lang="ts">
  import { ArrowUpRightIcon } from "phosphor-svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcKv from "#lib/components/rack/rc-kv.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import RcTonePill from "#lib/components/rack/rc-tone-pill.svelte";
  import FormattedMessageViewer from "#lib/components/common/formatted-message-viewer.svelte";
  import { formatJSONForViewer } from "#lib/json-format";

  let { trigger }: { trigger: TriggerRow } = $props();

  const payload = $derived(trigger.lastResult ? formatJSONForViewer(trigger.lastResult) : null);
  const fnName = $derived(trigger.targetArn.includes(":function:") ? trigger.targetArn.split(":function:")[1].split(":")[0] || null : null);
  const summary = $derived([
    { label: "Type", value: trigger.type, mono: true }, { label: "State", value: trigger.state, mono: true },
    { label: "Source ARN", value: trigger.sourceArn, mono: true, dim: true }, { label: "Target ARN", value: trigger.targetArn, mono: true, dim: true },
  ]);
</script>

<div class="detail rc-detail">
  <header class="rc-hero">
    <div class="identity">
      <div class="title-row">
        <h1 title="{trigger.sourceName} → {trigger.targetName}">{trigger.sourceName} → {trigger.targetName}</h1>
        <RcTonePill tone="neutral">{trigger.type.toLowerCase()}</RcTonePill>
        <RcTonePill tone={triggerStateTone(trigger.state)}>{trigger.state.toLowerCase()}</RcTonePill>
      </div>
      <p class="subline"><span>{trigger.detailLabel}</span><i></i><span>{trigger.detail}</span></p>
    </div>
    {#if fnName}<div class="hero-actions"><RcButton href="#functions?fn={encodeURIComponent(fnName)}">Function<ArrowUpRightIcon size={11} /></RcButton></div>{/if}
  </header>

  <RcPanel title="Summary" index={0}><RcKv items={summary} /></RcPanel>
  <RcPanel title="Mapping details" index={1}><RcKv items={trigger.detailFields.map((f) => ({ ...f, mono: true }))} /></RcPanel>
  <RcPanel title="Payload" description={trigger.lastResult ? "Last captured payload or result." : "No payload or result details were captured for this trigger."} index={2}>
    {#if trigger.lastResult}
      {#if payload}
        <FormattedMessageViewer raw={trigger.lastResult} formatted={payload.formatted} formattedHtml={payload.formattedHtml} formattedLabel="Formatted" rawLabel="Raw" formattedOpenByDefault rawOpenByDefault={false} formattedContentClass="text-[11px] text-foreground" rawContentClass="text-[11px] text-muted-foreground" formattedMaxHeightClass="max-h-[24rem]" rawMaxHeightClass="max-h-[20rem]" />
      {:else}<pre class="rc-code">{trigger.lastResult}</pre>{/if}
    {:else}<p class="rc-empty">Invoke the source or wait for the next delivery to capture a payload.</p>{/if}
  </RcPanel>
</div>
