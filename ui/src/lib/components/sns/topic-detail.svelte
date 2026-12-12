<script lang="ts">
  import RcPanel from "#lib/components/rack/rc-panel.svelte";
  import RcStat from "#lib/components/rack/rc-stat.svelte";
  import RcKv from "#lib/components/rack/rc-kv.svelte";
  import RcTonePill from "#lib/components/rack/rc-tone-pill.svelte";
  import RcListRow from "#lib/components/rack/rc-list-row.svelte";
  import { formatUnixSeconds } from "#lib/utils";
  import type { SubscriptionSummary, TopicSummary } from "#lib/types";

  let { topic, subscriptions, onselectsubscription }: {
    topic: TopicSummary; subscriptions: SubscriptionSummary[]; onselectsubscription: (arn: string) => void;
  } = $props();

  const fmt = new Intl.NumberFormat("en-GB");
  const lambdaCount = $derived(subscriptions.filter((s) => s.protocol.toLowerCase() === "lambda").length);
  const sqsCount = $derived(subscriptions.filter((s) => s.protocol.toLowerCase() === "sqs").length);
  const config = $derived([
    { label: "Type", value: topic.fifo ? "FIFO" : "Standard", mono: true },
    { label: "Created", value: formatUnixSeconds(topic.createdTimestamp), mono: true },
    { label: "Tags", value: String(topic.tagCount), mono: true, dim: topic.tagCount === 0 },
    { label: "ARN", value: topic.arn, mono: true, dim: true },
  ]);
  const tags = $derived(Object.entries(topic.tags ?? {}));
</script>

<div class="detail rc-detail">
  <header class="rc-hero">
    <div class="identity">
      <div class="title-row">
        <h1 title={topic.name}>{topic.name}</h1>
        <RcTonePill tone={topic.fifo ? "amber" : "neutral"}>{topic.fifo ? "fifo" : "standard"}</RcTonePill>
      </div>
      <p class="subline"><span>{topic.subscriptions} subscription{topic.subscriptions === 1 ? "" : "s"}</span><i></i><span>created {formatUnixSeconds(topic.createdTimestamp)}</span></p>
    </div>
  </header>

  <div class="rc-stats">
    <RcStat label="Subscriptions" value={fmt.format(subscriptions.length)} sub="endpoints" />
    <RcStat label="Lambda" value={fmt.format(lambdaCount)} sub="function targets" />
    <RcStat label="SQS" value={fmt.format(sqsCount)} sub="queue targets" />
    <RcStat label="Other" value={fmt.format(subscriptions.length - lambdaCount - sqsCount)} sub="remaining targets" />
  </div>

  <RcPanel title="Subscriptions" description="Endpoints fanning out from this topic. Select one to inspect it." index={0}>
    {#if !subscriptions.length}<p class="rc-empty">No subscriptions on this topic yet.</p>
    {:else}
      <div class="rc-rows">
        {#each subscriptions as sub (sub.subscriptionArn)}
          <RcListRow mono title={sub.endpoint} sub="{sub.protocol} · {sub.rawMessageDelivery ? 'raw' : 'envelope'}{sub.filterPolicy ? ' · filtered' : ''}" onclick={() => onselectsubscription(sub.subscriptionArn)} />
        {/each}
      </div>
    {/if}
  </RcPanel>

  <RcPanel title="Configuration" index={1}>
    <RcKv items={config} />
    {#if tags.length}<div class="rc-tags">{#each tags as [k, v] (k)}<span class="rc-tag"><span>{k}</span>{v}</span>{/each}</div>{/if}
  </RcPanel>
</div>
