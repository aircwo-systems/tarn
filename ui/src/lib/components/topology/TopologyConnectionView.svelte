<script lang="ts">
  import type {
    BucketSummary, DynamoDBTableSummary, EventBridgePipeSummary, EventBridgeRuleSummary, EventSourceMappingSummary,
    FunctionSummary, GatewaySummary, InfraConnection, InfraProbe, QueueSummary,
    RequestTrace, SecretSummary, TopicSummary,
  } from "#lib/types";
  import type { ConnectionNode } from "./types";
  import {
    buildTopologyGraph, withTopologyTraceActivity,
    type InfraNodePosition, type NodeOverride, type TopologyArrangement,
  } from "./topology-connection-model";
  import TopologyConnectionCanvas from "./canvas/TopologyConnectionCanvas.svelte";

  interface Props {
    gateways?: GatewaySummary[];
    functions?: FunctionSummary[];
    queues?: QueueSummary[];
    dynamodbTables?: DynamoDBTableSummary[];
    topics?: TopicSummary[];
    buckets?: BucketSummary[];
    secrets?: SecretSummary[];
    infra?: InfraProbe[];
    allNodePositions?: Record<string, InfraNodePosition>;
    allNodeOverrides?: Record<string, NodeOverride>;
    eventSourceMappings?: EventSourceMappingSummary[];
    infraConnections?: InfraConnection[];
    eventBridgeRules?: EventBridgeRuleSummary[];
    eventBridgePipes?: EventBridgePipeSummary[];
    infraOrderIds?: string[];
    recentTraces?: RequestTrace[];
    canvasExpanded?: boolean;
    panEnabled?: boolean;
    bare?: boolean;
    viewportResetToken?: number;
    onGatewayClick?: (id: string) => void;
    arrangement?: TopologyArrangement;
    onSectionOrderChange?: (sectionId: string, keys: string[]) => void;
    onSectionMove?: (sectionId: string, offset: InfraNodePosition) => void;
    onNodePositionChange?: (id: string, kind: ConnectionNode["kind"], position: InfraNodePosition) => void;
    onNodeOverrideChange?: (id: string, override: NodeOverride) => void;
    onNavigate?: (tab: string) => void;
  }

  let {
    gateways = [], functions = [], queues = [], dynamodbTables = [], topics = [],
    buckets = [], secrets = [], infra = [], allNodePositions = {}, allNodeOverrides = {},
    eventSourceMappings = [], infraConnections = [], eventBridgeRules = [], eventBridgePipes = [], infraOrderIds = [],
    recentTraces = [], canvasExpanded = false, panEnabled = false, bare = false,
    viewportResetToken = 0, onGatewayClick = () => {}, arrangement = {},
    onSectionOrderChange = () => {}, onSectionMove = () => {},
    onNodePositionChange = () => {}, onNodeOverrideChange = () => {}, onNavigate = () => {},
  }: Props = $props();

  let frameW = $state(0);
  let frameH = $state(0);
  let aspect = $state<number | undefined>(undefined);
  $effect(() => {
    if (canvasExpanded || frameW < 200 || frameH < 200) return;
    const next = Math.round((frameH / frameW) * 10) / 10;
    if (next !== aspect) aspect = next;
  });

  const staticModel = $derived(
    buildTopologyGraph({
      gateways, functions, queues, dynamodbTables, topics, buckets, secrets, infra,
      allNodePositions, allNodeOverrides, eventSourceMappings, infraConnections,
      eventBridgeRules, eventBridgePipes, infraOrderIds, aspect, arrangement,
    }),
  );
  const model = $derived(withTopologyTraceActivity(staticModel, recentTraces));
  const selectedTrace: RequestTrace | null = null;
</script>

<div class="h-full w-full overflow-hidden overscroll-contain" bind:clientWidth={frameW} bind:clientHeight={frameH}>
  <TopologyConnectionCanvas
    {model} {selectedTrace} {canvasExpanded} {panEnabled} {bare} {viewportResetToken}
    {onGatewayClick} {onNodePositionChange} {onNodeOverrideChange}
    {onSectionOrderChange} {onSectionMove} {onNavigate}
  />
</div>
