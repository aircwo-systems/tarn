<script lang="ts">
  import { CheckIcon, CopyIcon } from "phosphor-svelte";
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcKv from "#lib/components/rack/rc-kv.svelte";
  import RcButton from "#lib/components/rack/rc-button.svelte";
  import RcTonePill, { type Tone } from "#lib/components/rack/rc-tone-pill.svelte";
  import { createCopier } from "#lib/clipboard.svelte";
  import { formatJSONForViewer } from "#lib/json-format";
  import type { SubscriptionSummary } from "#lib/types";

  let { subscription }: { subscription: SubscriptionSummary } = $props();

  const copier = createCopier();
  const policy = $derived(subscription.filterPolicy ? formatJSONForViewer(subscription.filterPolicy) : null);
  let filterView = $state<"formatted" | "raw">("formatted");
  const protocolTone = (p: string): Tone => (p.toLowerCase() === "lambda" ? "green" : p.toLowerCase() === "sqs" ? "amber" : "neutral");

  const config = $derived([
    { label: "Topic", value: subscription.topicName, mono: true }, { label: "Protocol", value: subscription.protocol, mono: true },
    { label: "Endpoint", value: subscription.endpoint, mono: true }, { label: "Delivery", value: subscription.rawMessageDelivery ? "Raw" : "Envelope", mono: true },
    { label: "Filter scope", value: subscription.filterPolicyScope ?? "--", mono: true, dim: !subscription.filterPolicyScope },
    { label: "Filter", value: subscription.filterPolicy ? "Configured" : "None", mono: true, dim: !subscription.filterPolicy },
    { label: "Topic ARN", value: subscription.topicArn, mono: true, dim: true }, { label: "Subscription ARN", value: subscription.subscriptionArn, mono: true, dim: true },
  ]);
</script>

<div class="detail rc-detail">
  <header class="rc-hero">
    <div class="identity">
      <div class="title-row">
        <h1 title={subscription.endpoint}>{subscription.endpoint}</h1>
        <RcTonePill tone={protocolTone(subscription.protocol)}>{subscription.protocol}</RcTonePill>
        <RcTonePill tone="neutral">{subscription.rawMessageDelivery ? "raw" : "envelope"}</RcTonePill>
      </div>
      <p class="subline"><span>{subscription.topicName}</span><i></i><span>{subscription.filterPolicy ? "filter configured" : "no filter"}</span></p>
    </div>
  </header>

  <RcPanel title="Filter policy" description={subscription.filterPolicy ? "Inspect the active subscription filter." : "No filter policy on this subscription."} index={0}>
    {#snippet actions()}
      {#if subscription.filterPolicy}
        <div class="rc-modes" role="group" aria-label="Filter view">
          <button type="button" class:on={filterView === "formatted"} onclick={() => (filterView = "formatted")}>Formatted</button>
          <button type="button" class:on={filterView === "raw"} onclick={() => (filterView = "raw")}>Raw</button>
        </div>
        <RcButton small variant="ghost" onclick={() => copier.copy(filterView === "formatted" ? (policy?.formatted ?? subscription.filterPolicy!) : subscription.filterPolicy!, "f")}>
          {#if copier.copied === "f"}<CheckIcon size={11} class="rc-ok" />Copied{:else}<CopyIcon size={11} />Copy{/if}
        </RcButton>
      {/if}
    {/snippet}
    {#if !subscription.filterPolicy}<p class="rc-empty">Every message on {subscription.topicName} is delivered to this endpoint.</p>
    {:else if filterView === "formatted" && policy}<pre class="rc-code">{@html policy.formattedHtml}</pre>
    {:else}<pre class="rc-code">{subscription.filterPolicy}</pre>{/if}
  </RcPanel>

  <RcPanel title="Configuration" index={1}><RcKv items={config} /></RcPanel>
</div>
