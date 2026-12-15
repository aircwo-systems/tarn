import type {
  BucketSummary, DynamoDBTableSummary, EventBridgePipeSummary, EventBridgeRuleSummary, EventSourceMappingSummary,
  FilterCriteria, FunctionSummary, GatewaySummary, InfraConnection, InfraProbe,
  QueueSummary, RequestTrace, SecretSummary, TopicSummary,
} from "#lib/types";
import { resolveTopologyNodeSize, resolveTopologyNodeView } from "./registry";
import type { ConnectionNode, NodeKind, NodeSide, NodeSize, NodeView } from "./types";
export type { NodeSide, NodeSize } from "./types";

export type NodeOverride = { inputSide?: NodeSide; outputSide?: NodeSide; size?: NodeSize; view?: NodeView; expanded?: boolean };

export const CONNECTION_CANVAS = {
  width: 3400, height: 1800,
  nodeHalfWidth: 124, nodeHalfHeight: 34,
  cacheHalfWidth: 124, cacheHalfHeight: 34, infraHalfWidth: 124,
} as const;

export const TOPOLOGY_GRID_STEP = 30;
export const TOPOLOGY_MIN_NODE_GAP = TOPOLOGY_GRID_STEP * 2;
export const DETAIL_ROW = 22;
export const TOGGLE_INSET = 20;
const DETAIL_PAD = 16;
const TRACE_WINDOW_MS = 60_000;
const VIEWPORT_REF = { width: 2200, height: 1000 } as const;
const FLOW = { pad: 100, header: 40, nodeGap: 46, sectionGap: 88, colGap: 170, subColGap: 56, wrapRows: 9, minWidth: 1800, minHeight: 1200 } as const;
const METRO_LANE = 9;
const AWS_SERVICE_KINDS = new Set([
  "apigw-sqs", "apigw-lambda", "sns-sqs", "sns-lambda",
  "s3-lambda", "sqs-lambda", "dynamodb-stream-lambda", "queue-dlq",
]);

export interface EdgeActivity { count: number; hasError: boolean; latestMs: number; }
export interface LaneEdge { id: string; from: ConnectionNode; to: ConnectionNode; lane: number; laneCount: number; path: string; }
export interface GwEdge extends LaneEdge { active: boolean; activity?: EdgeActivity; }
export interface QueueFnEdge extends LaneEdge { activity?: EdgeActivity; filterLabel: string | null; }
export interface SnsEdge extends LaneEdge { activity?: EdgeActivity; }
export interface DlqEdge { id: string; from: ConnectionNode; to: ConnectionNode; path: string; activity?: EdgeActivity; }
export interface InfraEdge extends LaneEdge { probe?: InfraProbe; isConnected: boolean; activity?: EdgeActivity; }
export interface ViewportTransform { scale: number; offsetX: number; offsetY: number; }
export interface InfraNodePosition { x: number; y: number; }
export interface HoverFocusState { active: boolean; nodeIds: Set<string>; edgeIds: Set<string>; }
export interface TopologyArrangement { order?: Record<string, string[]>; offsets?: Record<string, InfraNodePosition>; }
export interface TopologySection {
  id: string; label: string; count: number; nodeKeys: string[];
  offset: InfraNodePosition; x: number; y: number; width: number; height: number;
}
type EdgeRef = { id: string; from: ConnectionNode; to: ConnectionNode };
type Rect = { left: number; right: number; top: number; bottom: number };

export interface TopologyGraphModel {
  hasData: boolean;
  canvasSize: { width: number; height: number };
  sections: TopologySection[];
  cacheBus: { in: string | null; out: string | null } | null;
  eventBridgeRuleById: Map<string, EventBridgeRuleSummary>;
  functionById: Map<string, FunctionSummary>;
  dynamodbById: Map<string, DynamoDBTableSummary>;
  infraById: Map<string, InfraProbe>;
  allNodes: ConnectionNode[];
  hitTestNodes: ConnectionNode[];
  nodeByGraphKey: Map<string, ConnectionNode>;
  nodeById: Map<string, ConnectionNode>;
  allEdges: EdgeRef[];
  forwardAdjacency: Map<string, EdgeRef[]>;
  reverseAdjacency: Map<string, EdgeRef[]>;
  nodes: {
    gateways: ConnectionNode[]; eventbridges: ConnectionNode[]; topics: ConnectionNode[];
    queues: ConnectionNode[]; dynamodbs: ConnectionNode[]; functions: ConnectionNode[];
    buckets: ConnectionNode[]; secrets: ConnectionNode[]; infra: ConnectionNode[];
    cacheExtension: ConnectionNode | null;
  };
  edges: {
    apigwToQueue: GwEdge[]; apigwToFunction: GwEdge[]; eventbridgeToFunction: SnsEdge[];
    eventbridgeToQueue: SnsEdge[]; eventbridgeToEventbridge: SnsEdge[];
    dynamodbToEventbridge: QueueFnEdge[];
    snsToQueue: SnsEdge[]; snsToFunction: SnsEdge[]; queueToFunction: QueueFnEdge[];
    dynamodbToFunction: QueueFnEdge[]; queueToDlq: DlqEdge[]; bucketToFunction: LaneEdge[];
    functionToDynamodb: Array<LaneEdge & { activity?: EdgeActivity }>;
    functionToCache: Array<LaneEdge & { activity?: EdgeActivity }>;
    cacheToSecret: Array<LaneEdge & { activity?: EdgeActivity }>;
    functionToInfra: InfraEdge[];
  };
  infraLane: { x: number; y: number; width: number; height: number };
  infraRoute: InfraNodePosition;
  traces: { ticker: RequestTrace[]; edgeActivity: Map<string, EdgeActivity>; cacheActivity?: EdgeActivity };
}

export interface BuildTopologyGraphInput {
  gateways: GatewaySummary[]; functions: FunctionSummary[]; queues: QueueSummary[];
  dynamodbTables: DynamoDBTableSummary[]; topics: TopicSummary[]; buckets: BucketSummary[];
  secrets: SecretSummary[]; infra: InfraProbe[];
  allNodePositions?: Record<string, InfraNodePosition>;
  allNodeOverrides?: Record<string, NodeOverride>;
  infraConnections: InfraConnection[];
  eventSourceMappings: EventSourceMappingSummary[];
  eventBridgeRules?: EventBridgeRuleSummary[];
  eventBridgePipes?: EventBridgePipeSummary[];
  infraOrderIds: string[];
  recentTraces?: RequestTrace[];
  now?: number;
  aspect?: number;
  arrangement?: TopologyArrangement;
}

const clamp = (v: number, min: number, max: number) => Math.min(max, Math.max(min, v));
const graphNodeKey = (n: { id: string; kind: NodeKind }) => `${n.kind}:${n.id}`;
const trimLabel = (s: string, max = 14) => (s.length <= max ? s : `${s.slice(0, max - 1)}…`);
const infraNodeId = (p: InfraProbe) => `${p.kind}-${p.host}-${p.port}`;
const bucketNameFromSpan = (name: string) => { const i = name.indexOf("/"); return i === -1 ? name : name.slice(0, i); };
const rectsOverlap = (ax1: number, ay1: number, ax2: number, ay2: number, bx1: number, by1: number, bx2: number, by2: number) =>
  ax1 < bx2 && bx1 < ax2 && ay1 < by2 && by1 < ay2;

const makeNode = (kind: NodeKind, id: string, fullLabel: string, sub: string, extra?: Partial<ConnectionNode>): ConnectionNode => ({
  id, x: 0, y: 0, label: trimLabel(fullLabel, 13), fullLabel, sub, kind, ...extra,
});

function buildAdjacency(allEdges: EdgeRef[]) {
  const forwardAdjacency = new Map<string, EdgeRef[]>();
  const reverseAdjacency = new Map<string, EdgeRef[]>();
  for (const e of allEdges) {
    (forwardAdjacency.get(e.from.id) ?? forwardAdjacency.set(e.from.id, []).get(e.from.id)!).push(e);
    (reverseAdjacency.get(e.to.id) ?? reverseAdjacency.set(e.to.id, []).get(e.to.id)!).push(e);
  }
  return { forwardAdjacency, reverseAdjacency };
}

const flattenEdges = (e: TopologyGraphModel["edges"]): EdgeRef[] => [
  ...e.apigwToQueue, ...e.apigwToFunction, ...e.eventbridgeToFunction,
  ...e.eventbridgeToQueue, ...e.eventbridgeToEventbridge, ...e.dynamodbToEventbridge,
  ...e.snsToQueue, ...e.snsToFunction, ...e.queueToFunction, ...e.dynamodbToFunction,
  ...e.queueToDlq, ...e.bucketToFunction, ...e.functionToDynamodb,
  ...e.functionToCache, ...e.cacheToSecret, ...e.functionToInfra,
];

function buildLanedEdges<T extends { from: ConnectionNode; to: ConnectionNode }>(
  items: T[],
  edgeId: (e: T) => string = (e) => `${e.from.id}→${e.to.id}`,
): Array<T & LaneEdge> {
  const sorted = [...items].sort((a, b) => a.from.y - b.from.y || a.to.y - b.to.y);
  return sorted.map((e, lane, all) => ({
    ...e,
    id: edgeId(e),
    lane,
    laneCount: all.length,
    path: portConnectPath(e.from, e.to, lane, all.length),
  }));
}

export function buildTopologyGraph(input: BuildTopologyGraphInput): TopologyGraphModel {
  const {
    gateways, functions, queues, dynamodbTables, topics, buckets, secrets, infra,
    allNodePositions = {}, allNodeOverrides = {}, infraConnections, eventSourceMappings,
    eventBridgeRules = [], eventBridgePipes = [], infraOrderIds, aspect, arrangement,
  } = input;

  const ebTargets = new Map<string, number>();
  for (const c of infraConnections) {
    if (c.targetKind === "eventbridge-lambda" || c.targetKind === "eventbridge-sqs") {
      ebTargets.set(c.sourceFunction, (ebTargets.get(c.sourceFunction) ?? 0) + 1);
    }
  }
  for (const r of eventBridgeRules) {
    if (!ebTargets.has(r.name)) ebTargets.set(r.name, r.targets?.length ?? 0);
  }

  const connGateways = gateways.map((g) => makeNode("gateway", g.apiId, g.name, `${g.routes} routes`));
  const pipeByName = new Map(eventBridgePipes.map((p) => [p.name, p]));
  const connEventBridges = [
    ...[...ebTargets.entries()].filter(([name]) => !pipeByName.has(name)).map(([name, n]) =>
      makeNode("eventbridge", name, name, `${n} target${n === 1 ? "" : "s"}`),
    ),
    ...eventBridgePipes.map((p) =>
      makeNode("eventbridge", p.name, p.name, `pipe · ${p.targetBus ?? "default"}`),
    ),
  ];
  const connTopics = topics.map((t) => makeNode("topic", t.name, t.name, `${t.subscriptions} sub`));
  const connQueues = queues.map((q) =>
    makeNode("queue", q.name, q.name, `${q.approxVisible + q.approxInFlight + q.approxDelayed} msg`),
  );
  const connDynamodbs = dynamodbTables.map((t) =>
    makeNode("dynamodb", t.name, t.name, t.streamEnabled ? `${t.itemCount} item · stream` : `${t.itemCount} item`),
  );
  const connFunctions = functions.map((fn) => makeNode("function", fn.name, fn.name, fn.runtime));
  const connBuckets = buckets.map((b) => makeNode("bucket", b.name, b.name, `${b.objects} obj`, { bucket: b }));
  const connSecrets = secrets.map((s) => makeNode("secret", s.name, s.name, `v${s.versionId.slice(0, 6)}`));
  const connInfraNodes = buildInfraNodes(infra, infraOrderIds);
  const connCacheExtension: ConnectionNode | null = connSecrets.length > 0
    ? { id: "secrets-cache-extension", x: 0, y: 0, label: "Secrets Cache", sub: "localhost:2773", kind: "extension" }
    : null;

  const allNodes = [
    ...connGateways, ...connEventBridges, ...connTopics, ...connQueues,
    ...connDynamodbs, ...connFunctions, ...connBuckets, ...connSecrets,
    ...(connCacheExtension ? [connCacheExtension] : []), ...connInfraNodes,
  ];
  for (const node of allNodes) applyNodeOverride(node, allNodeOverrides[graphNodeKey(node)]);

  const byId = <T extends { id: string }>(xs: T[]) => new Map(xs.map((x) => [x.id, x]));
  const byName = <T extends { name: string }>(xs: T[]) => new Map(xs.map((x) => [x.name, x]));
  const gwById = new Map(gateways.map((g) => [g.apiId, g]));
  const gwIdByName = new Map(gateways.map((g) => [g.name, g.apiId]));
  const queueByName = byName(queues);
  const fnByName = byName(functions);
  const topicByName = byName(topics);
  const secretByName = byName(secrets);
  const ddbByName = byName(dynamodbTables);
  const bucketByName = byName(buckets);
  const ebRuleByName = byName(eventBridgeRules);
  const infraProbeById = new Map(infra.map((p) => [infraNodeId(p), p]));

  const gwNodes = byId(connGateways);
  const ebNodes = byId(connEventBridges);
  const topicNodes = byId(connTopics);
  const queueNodes = byId(connQueues);
  const ddbNodes = byId(connDynamodbs);
  const fnNodes = byId(connFunctions);
  const bucketNodes = byId(connBuckets);
  const infraNodes = byId(connInfraNodes);

  const apigwToQueue = buildLanedEdges(
    infraConnections.flatMap((c) => {
      if (c.targetKind !== "apigw-sqs") return [];
      const from = gwNodes.get(gwIdByName.get(c.sourceFunction) ?? c.sourceFunction);
      const qName = c.targetId || c.targetName;
      const to = queueNodes.get(qName);
      if (!from || !to) return [];
      const q = queueByName.get(qName);
      return [{ from, to, active: (q?.approxVisible ?? 0) + (q?.approxInFlight ?? 0) + (q?.approxDelayed ?? 0) > 0 }];
    }),
  );

  const apigwToFunction = buildLanedEdges(
    infraConnections.flatMap((c) => {
      if (c.targetKind !== "apigw-lambda") return [];
      const from = gwNodes.get(gwIdByName.get(c.sourceFunction) ?? c.sourceFunction);
      const fnName = c.targetId || c.targetName;
      const to = fnNodes.get(fnName);
      return from && to ? [{ from, to, active: (fnByName.get(fnName)?.messagesProcessed ?? 0) > 0 }] : [];
    }),
  );

  const dedupPush = <T,>(seen: Set<string>, out: T[], key: string, item: T) => {
    if (!seen.has(key)) { seen.add(key); out.push(item); }
  };

  const ebSeen = new Set<string>();
  const ebCands: Array<{ from: ConnectionNode; to: ConnectionNode }> = [];
  for (const c of infraConnections) {
    if (c.targetKind !== "eventbridge-lambda" && c.targetKind !== "pipe-lambda") continue;
    const from = ebNodes.get(c.sourceFunction);
    const to = fnNodes.get(c.targetId || c.targetName);
    if (from && to) dedupPush(ebSeen, ebCands, `${from.id}→${to.id}`, { from, to });
  }
  for (const rule of eventBridgeRules) {
    const from = ebNodes.get(rule.name);
    if (!from) continue;
    for (const target of rule.targets ?? []) {
      const to = fnNodes.get(target.arn.split(":").at(-1) ?? "");
      if (to) dedupPush(ebSeen, ebCands, `${from.id}→${to.id}`, { from, to });
    }
  }
  const eventbridgeToFunction = buildLanedEdges(ebCands);

  const ebQueueSeen = new Set<string>();
  const ebQueueCands: Array<{ from: ConnectionNode; to: ConnectionNode }> = [];
  for (const c of infraConnections) {
    if (c.targetKind !== "eventbridge-sqs") continue;
    const from = ebNodes.get(c.sourceFunction);
    const to = queueNodes.get(c.targetId || c.targetName);
    if (from && to) dedupPush(ebQueueSeen, ebQueueCands, `${from.id}→${to.id}`, { from, to });
  }
  const eventbridgeToQueue = buildLanedEdges(ebQueueCands);

  const pipeEbSeen = new Set<string>();
  const pipeEbCands: Array<{ from: ConnectionNode; to: ConnectionNode }> = [];
  for (const c of infraConnections) {
    if (c.targetKind !== "pipe-eventbridge") continue;
    const from = ebNodes.get(c.sourceFunction);
    const to = ebNodes.get(c.targetId || c.targetName);
    if (from && to && from.id !== to.id) dedupPush(pipeEbSeen, pipeEbCands, `${from.id}→${to.id}`, { from, to });
  }
  const eventbridgeToEventbridge = buildLanedEdges(pipeEbCands);

  const ddbPipeSeen = new Set<string>();
  const ddbPipeCands: Array<{ from: ConnectionNode; to: ConnectionNode; filterLabel: string | null }> = [];
  for (const c of infraConnections) {
    if (c.targetKind !== "dynamodb-pipe") continue;
    const from = ddbNodes.get(c.sourceFunction);
    const to = ebNodes.get(c.targetId || c.targetName);
    if (from && to) dedupPush(ddbPipeSeen, ddbPipeCands, `${from.id}→${to.id}`, { from, to, filterLabel: filterLabel(c.filterCriteria) });
  }
  const dynamodbToEventbridge = buildLanedEdges(ddbPipeCands);

  const simpleConn = (kind: string, fromMap: Map<string, ConnectionNode>, toMap: Map<string, ConnectionNode>, dedup = false) => {
    const seen = new Set<string>();
    const out: Array<{ from: ConnectionNode; to: ConnectionNode }> = [];
    for (const c of infraConnections) {
      if (c.targetKind !== kind) continue;
      const from = fromMap.get(c.sourceFunction);
      const to = toMap.get(c.targetId || c.targetName);
      if (!from || !to) continue;
      if (dedup) dedupPush(seen, out, `${from.id}→${to.id}`, { from, to });
      else out.push({ from, to });
    }
    return buildLanedEdges(out);
  };

  const snsToQueue = simpleConn("sns-sqs", topicNodes, queueNodes);
  const snsToFunction = simpleConn("sns-lambda", topicNodes, fnNodes);
  const bucketToFunction = simpleConn("s3-lambda", bucketNodes, fnNodes, true);
  const functionToDynamodb = simpleConn("dynamodb-table", fnNodes, ddbNodes);

  const buildMappedEdges = (
    fromMap: Map<string, ConnectionNode>,
    connKind: string,
    fromEsm: (m: EventSourceMappingSummary) => string | null,
  ) => {
    const seen = new Set<string>();
    const pairs: Array<{ from: ConnectionNode; to: ConnectionNode; filterLabel: string | null }> = [];
    const add = (srcId: string | null, fnId: string, fc?: FilterCriteria) => {
      if (!srcId) return;
      const key = `${srcId}→${fnId}`;
      if (seen.has(key)) return;
      seen.add(key);
      const from = fromMap.get(srcId);
      const to = fnNodes.get(fnId);
      if (from && to) pairs.push({ from, to, filterLabel: filterLabel(fc) });
    };
    for (const m of eventSourceMappings) add(fromEsm(m), m.functionName, m.filterCriteria);
    for (const c of infraConnections) if (c.targetKind === connKind) add(c.sourceFunction, c.targetId || c.targetName, c.filterCriteria);
    return buildLanedEdges(pairs);
  };

  const queueToFunction = buildMappedEdges(queueNodes, "sqs-lambda", (m) => m.queueName);
  const dynamodbToFunction = buildMappedEdges(ddbNodes, "dynamodb-stream-lambda", (m) =>
    (m.sourceType ?? "").toLowerCase() === "dynamodb-stream" ? (m.sourceName || m.queueName || null) : null,
  );

  const queueToDlq: DlqEdge[] = infraConnections.flatMap((c) => {
    if (c.targetKind !== "queue-dlq") return [];
    const from = queueNodes.get(c.sourceFunction);
    const to = queueNodes.get(c.targetId || c.targetName);
    return from && to && from.id !== to.id ? [{ id: `${from.id}→${to.id}`, from, to, path: dlqArcPath(from, to) }] : [];
  });

  const functionToInfra = buildLanedEdges(
    infraConnections.flatMap((c) => {
      if (AWS_SERVICE_KINDS.has(c.targetKind)) return [];
      const from = fnNodes.get(c.sourceFunction);
      const to = infraNodes.get(c.targetId);
      if (!from || !to) return [];
      const probe = infraProbeById.get(to.id);
      return [{ from, to, probe, isConnected: probe?.status === "connected" }];
    }),
  );

  const functionToCache = connCacheExtension
    ? buildLanedEdges([...connFunctions].sort((a, b) => a.y - b.y).map((from) => ({ from, to: connCacheExtension })), (e) => `${e.from.id}→cache`)
    : [];
  const cacheToSecret = connCacheExtension
    ? buildLanedEdges([...connSecrets].sort((a, b) => a.y - b.y).map((to) => ({ from: connCacheExtension, to })), (e) => `cache→${e.to.id}`)
    : [];

  const describe = (node: ConnectionNode): Array<[string, string]> => {
    switch (node.kind) {
      case "gateway": {
        const g = gwById.get(node.id);
        return g ? [["type", g.version === "v1" ? "REST" : "HTTP"], ["routes", String(g.routes)], ["stage", g.defaultStage || "—"]] : [];
      }
      case "function": {
        const f = fnByName.get(node.id);
        return f ? [["runtime", f.runtime], ["memory", `${f.memoryMB} MB`], ["timeout", `${f.timeoutSec}s`], ["invocations", String(f.invocations ?? 0)], ["state", f.state]] : [];
      }
      case "queue": {
        const q = queueByName.get(node.id);
        return q ? [["visible", String(q.approxVisible)], ["in flight", String(q.approxInFlight)], ["delayed", String(q.approxDelayed)], ...(q.dlqName ? [["dead letters", q.dlqName] as [string, string]] : [])] : [];
      }
      case "topic": {
        const t = topicByName.get(node.id);
        return t ? [["subscriptions", String(t.subscriptions)], ["fifo", t.fifo ? "yes" : "no"]] : [];
      }
      case "secret": {
        const s = secretByName.get(node.id);
        return s ? [["version", s.versionId.slice(0, 8)], ["changed", s.lastChangedDate?.slice(0, 10) || "—"]] : [];
      }
      case "dynamodb": {
        const t = ddbByName.get(node.id);
        return t ? [["items", String(t.itemCount)], ["key", t.keySchema || "—"], ["stream", t.streamEnabled ? (t.streamViewType ?? "on") : "off"]] : [];
      }
      case "bucket": {
        const b = bucketByName.get(node.id) as { objectCount?: number } | undefined;
        return b?.objectCount !== undefined ? [["objects", String(b.objectCount)]] : [];
      }
      case "eventbridge": {
        const r = ebRuleByName.get(node.id);
        return r ? [["schedule", r.scheduleExpression || "event pattern"], ["state", r.state.toLowerCase()], ...(r.nextRunAt ? [["next run", r.nextRunAt.slice(11, 19)] as [string, string]] : [])] : [];
      }
      case "infra": {
        const p = infraProbeById.get(node.id);
        return p ? [
          ["address", `${p.host}:${p.port}`], ["status", p.status],
          ...(p.status === "connected" ? [["latency", `${p.latencyMs}ms`] as [string, string]] : []),
          ...(p.version ? [["version", p.version] as [string, string]] : []),
        ] : [];
      }
      default: return [];
    }
  };
  for (const node of allNodes) node.details = describe(node);

  const hitTestNodes = [
    ...connInfraNodes, ...connSecrets, ...(connCacheExtension ? [connCacheExtension] : []),
    ...connFunctions, ...connDynamodbs, ...connEventBridges, ...connTopics,
    ...connQueues, ...connBuckets, ...connGateways,
  ];
  const nodeByGraphKey = new Map(allNodes.map((n) => [graphNodeKey(n), n]));
  const nodeById = new Map<string, ConnectionNode>();
  for (const n of allNodes) if (!nodeById.has(n.id)) nodeById.set(n.id, n);

  const edges = {
    apigwToQueue, apigwToFunction, eventbridgeToFunction,
    eventbridgeToQueue, eventbridgeToEventbridge, dynamodbToEventbridge,
    snsToQueue, snsToFunction,
    queueToFunction, dynamodbToFunction, queueToDlq, bucketToFunction,
    functionToDynamodb, functionToCache, cacheToSecret, functionToInfra,
  };
  const allEdges = flattenEdges(edges);
  const { forwardAdjacency, reverseAdjacency } = buildAdjacency(allEdges);

  const triggerBuckets = new Set(bucketToFunction.map((e) => e.from.id));
  const dlqSource = new Map(queueToDlq.map((e) => [e.to.id, e.from.id]));
  const fnEdgeCount = (kinds: NodeKind[]) => allEdges.filter((e) => e.from.kind === "function" && kinds.includes(e.to.kind)).length;
  const dataStage: FlowStage = {
    id: "data",
    sections: [
      { id: "dynamodb", label: "DynamoDB", nodes: connDynamodbs },
      { id: "bucket", label: "Buckets", nodes: connBuckets.filter((b) => !triggerBuckets.has(b.id)) },
      { id: "secret", label: "Secrets", nodes: connSecrets },
    ],
  };
  const servicesStage: FlowStage = { id: "services", sections: [{ id: "infra", label: "Services", nodes: connInfraNodes }] };
  const cacheStage: FlowStage = { id: "cache", sections: [{ id: "extension", label: "", nodes: connCacheExtension ? [connCacheExtension] : [] }] };
  const servicesFirst = fnEdgeCount(["infra"]) > fnEdgeCount(["dynamodb", "bucket", "secret"]);

  const layout = layoutFlow(
    [
      {
        id: "entry",
        sections: [
          { id: "gateway", label: "API gateways", nodes: connGateways },
          { id: "eventbridge", label: eventBridgePipes.length > 0 ? "EventBridge" : "EventBridge rules", nodes: connEventBridges },
          { id: "bucket-trigger", label: "Buckets", nodes: connBuckets.filter((b) => triggerBuckets.has(b.id)) },
        ],
      },
      { id: "topics", sections: [{ id: "topic", label: "Topics", nodes: connTopics }] },
      { id: "queues", sections: [{ id: "queue", label: "Queues", nodes: connQueues }] },
      { id: "compute", sections: [{ id: "function", label: "Functions", nodes: connFunctions }] },
      ...(servicesFirst ? [servicesStage, cacheStage, dataStage] : [cacheStage, dataStage, servicesStage]),
    ],
    allEdges.filter((e) => !(e.from.kind === "function" && e.to.kind === "extension")),
    dlqSource,
    aspect,
    arrangement,
  );

  for (const node of allNodes) {
    const pos = allNodePositions[graphNodeKey(node)] ?? allNodePositions[node.id];
    if (!pos) continue;
    const next = resolveNodeSpacing(node, pos, allNodes, TOPOLOGY_MIN_NODE_GAP, layout.height, layout.width);
    node.x = next.x;
    node.y = next.y;
  }

  const infraById = new Map<string, InfraProbe>();
  for (const n of connInfraNodes) { const p = infraProbeById.get(n.id); if (p) infraById.set(n.id, p); }

  const model: TopologyGraphModel = {
    hasData: allNodes.length > (connCacheExtension ? 1 : 0),
    canvasSize: { width: layout.width, height: layout.height },
    sections: layout.sections,
    cacheBus: null,
    eventBridgeRuleById: ebRuleByName,
    functionById: fnByName,
    dynamodbById: ddbByName,
    infraById,
    allNodes, hitTestNodes, nodeByGraphKey, nodeById, allEdges, forwardAdjacency, reverseAdjacency,
    nodes: {
      gateways: connGateways, eventbridges: connEventBridges, topics: connTopics, queues: connQueues,
      dynamodbs: connDynamodbs, functions: connFunctions, buckets: connBuckets, secrets: connSecrets,
      infra: connInfraNodes, cacheExtension: connCacheExtension,
    },
    edges,
    infraLane: buildInfraLane(connInfraNodes),
    infraRoute: { x: 0, y: 0 },
    traces: { ticker: [], edgeActivity: new Map(), cacheActivity: undefined },
  };
  refreshEdges(model);
  return model;
}

export function withTopologyTraceActivity(
  model: TopologyGraphModel,
  recentTraces: RequestTrace[],
  now = Date.now(),
): TopologyGraphModel {
  const act = buildTraceEdgeActivity(recentTraces, now);
  const seen = new Set(model.edges.bucketToFunction.map((e) => `${e.from.id}→${e.to.id}`));
  const inferred: Array<{ from: ConnectionNode; to: ConnectionNode }> = [];
  for (const trace of recentTraces) {
    const s3 = trace.spans.find((s) => s.kind === "s3");
    const fn = trace.spans.find((s) => s.kind === "lambda");
    if (!s3 || !fn) continue;
    const from = model.nodeByGraphKey.get(`bucket:${bucketNameFromSpan(s3.name)}`);
    const to = model.nodeByGraphKey.get(`function:${fn.name}`);
    if (from && to && !seen.has(`${from.id}→${to.id}`)) { seen.add(`${from.id}→${to.id}`); inferred.push({ from, to }); }
  }

  const withAct = <T extends EdgeRef>(xs: T[], keyFn: (e: T) => EdgeActivity | undefined) =>
    xs.map((e) => ({ ...e, activity: keyFn(e) }));
  const byPrefix = (prefix: string) => (e: EdgeRef) => act.get(`${prefix}::${e.from.id}→${e.to.id}`);
  const byFn = (e: EdgeRef) => fnActivity(act, e.from.id);

  const functionToCache = withAct(model.edges.functionToCache, byFn);
  const cacheActs = functionToCache.flatMap((e) => (e.activity ? [e.activity] : []));
  const globalCache = act.get("cache::global");
  if (globalCache) cacheActs.push(globalCache);

  const edges: TopologyGraphModel["edges"] = {
    apigwToQueue: withAct(model.edges.apigwToQueue, byPrefix("gw")),
    apigwToFunction: withAct(model.edges.apigwToFunction, byPrefix("gw")),
    eventbridgeToFunction: withAct(model.edges.eventbridgeToFunction, byPrefix("eventbridge")),
    eventbridgeToQueue: withAct(model.edges.eventbridgeToQueue, byPrefix("eventbridge")),
    eventbridgeToEventbridge: withAct(model.edges.eventbridgeToEventbridge, byPrefix("pipe")),
    dynamodbToEventbridge: withAct(model.edges.dynamodbToEventbridge, byPrefix("pipe-in")),
    snsToQueue: withAct(model.edges.snsToQueue, byPrefix("sns")),
    snsToFunction: withAct(model.edges.snsToFunction, byPrefix("sns")),
    queueToFunction: withAct(model.edges.queueToFunction, byPrefix("queue")),
    dynamodbToFunction: withAct(model.edges.dynamodbToFunction, byPrefix("dynamodb")),
    queueToDlq: withAct(model.edges.queueToDlq, byPrefix("dlq")),
    bucketToFunction: buildLanedEdges([
      ...model.edges.bucketToFunction.map(({ from, to }) => ({ from, to })),
      ...inferred,
    ]),
    functionToDynamodb: withAct(model.edges.functionToDynamodb, byFn),
    functionToInfra: withAct(model.edges.functionToInfra, byFn),
    functionToCache,
    cacheToSecret: withAct(model.edges.cacheToSecret, (e) => act.get(`cache::secret:${e.to.id}`)),
  };
  const allEdges = flattenEdges(edges);
  const { forwardAdjacency, reverseAdjacency } = buildAdjacency(allEdges);

  return {
    ...model, allEdges, forwardAdjacency, reverseAdjacency, edges,
    traces: { ticker: recentTraces.slice(0, 8), edgeActivity: act, cacheActivity: aggregateActivity(cacheActs) },
  };
}

export function applyPreviewNodePositions(model: TopologyGraphModel, positions: Record<string, InfraNodePosition>): void {
  const entries = Object.entries(positions);
  if (!entries.length) return;
  for (const [k, pos] of entries) {
    const n = model.nodeByGraphKey.get(k);
    if (n) { n.x = pos.x; n.y = pos.y; }
  }
  refreshEdges(model);
}

export const activityOpacity = (a: EdgeActivity | undefined, base: number) => (a ? Math.min(0.95, base + a.count * 0.12) : base);
export const activityWidth = (a: EdgeActivity | undefined, base: number) => (a ? base + Math.min(1.2, a.count * 0.2) : base);
export const traceStatusTone = (status: number): "destructive" | "warning" | "primary" =>
  status >= 500 ? "destructive" : status >= 400 ? "warning" : "primary";

export function selectedTraceNodes(model: TopologyGraphModel, trace: RequestTrace | null): ConnectionNode[] {
  if (!trace) return [];
  const findSpan = (...kinds: string[]) => trace.spans.find((s) => kinds.includes(s.kind));
  const get = (kind: NodeKind, id?: string) => (id ? model.nodeByGraphKey.get(`${kind}:${id}`) : undefined);
  const cacheSpan = findSpan("cache_extension", "cache-extension");
  const secretSpan = findSpan("secrets", "secret");
  return [
    get("gateway", trace.gatewayId),
    get("eventbridge", findSpan("eventbridge", "pipe")?.name),
    get("function", findSpan("lambda")?.name),
    get("topic", findSpan("topic")?.name),
    get("queue", findSpan("queue")?.name),
    get("dynamodb", findSpan("dynamodb", "ddb")?.name),
    get("queue", findSpan("dlq")?.name),
    cacheSpan || secretSpan ? (model.nodes.cacheExtension ?? undefined) : undefined,
    get("secret", secretSpan?.name),
  ].filter((n): n is ConnectionNode => !!n);
}

export const nodeOpen = (n: ConnectionNode) => !!n.expanded && (n.size ?? "small") === "small" && !!n.details?.length;
const compactHalfHeight = (n: ConnectionNode) =>
  n.kind === "extension" ? CONNECTION_CANVAS.cacheHalfHeight : CONNECTION_CANVAS.nodeHalfHeight;

function nodeHalfWidth(n: ConnectionNode): number {
  const base = n.kind === "extension" ? CONNECTION_CANVAS.cacheHalfWidth : n.kind === "infra" ? CONNECTION_CANVAS.infraHalfWidth : CONNECTION_CANVAS.nodeHalfWidth;
  return n.size === "large" ? base * 2 : base;
}

function nodeHalfHeight(n: ConnectionNode): number {
  const baseHW = n.kind === "extension" ? CONNECTION_CANVAS.cacheHalfWidth : n.kind === "infra" ? CONNECTION_CANVAS.infraHalfWidth : CONNECTION_CANVAS.nodeHalfWidth;
  if (n.size === "medium") return baseHW;
  if (n.size === "large") return baseHW * 2;
  const hh = compactHalfHeight(n);
  return nodeOpen(n) ? hh + (n.details!.length * DETAIL_ROW + DETAIL_PAD) / 2 : hh;
}

export function nodeBounds(n: ConnectionNode): Rect {
  const hw = nodeHalfWidth(n);
  const hh = nodeHalfHeight(n);
  return { left: n.x - hw, right: n.x + hw, top: n.y - hh, bottom: n.y + hh };
}

export const nodeHeaderY = (n: ConnectionNode) => (nodeOpen(n) ? n.y - nodeHalfHeight(n) + compactHalfHeight(n) : n.y);

export function onNodeToggle(n: ConnectionNode, x: number, y: number): boolean {
  if (!n.details?.length || (n.size ?? "small") !== "small") return false;
  return Math.abs(x - (nodeBounds(n).right - TOGGLE_INSET)) <= 16 && Math.abs(y - nodeHeaderY(n)) <= 18;
}

function applyNodeOverride(node: ConnectionNode, ov: NodeOverride | undefined): void {
  node.expanded = !!ov?.expanded;
  if (ov?.inputSide) node.inputSide = ov.inputSide;
  if (ov?.outputSide) node.outputSide = ov.outputSide;
  node.size = resolveTopologyNodeSize(node.kind, ov?.size ?? node.size);
  node.view = resolveTopologyNodeView(node.kind, ov?.view, node.size ?? "small");
}

export function findNodeAt(model: TopologyGraphModel, x: number, y: number): ConnectionNode | null {
  for (let i = model.hitTestNodes.length - 1; i >= 0; i -= 1) {
    const n = model.hitTestNodes[i];
    const b = nodeBounds(n);
    if (x >= b.left && x <= b.right && y >= b.top && y <= b.bottom) return n;
  }
  return null;
}

export function computeViewportTransform(
  viewportWidth: number, viewportHeight: number,
  options: { expanded?: boolean; canvasWidth?: number; canvasHeight?: number } = {},
): ViewportTransform {
  const cw = options.canvasWidth ?? CONNECTION_CANVAS.width;
  const ch = options.canvasHeight ?? CONNECTION_CANVAS.height;
  const sw = Math.max(1, viewportWidth);
  const sh = Math.max(1, viewportHeight);
  const px = sw < 900 ? 10 : 16;
  const py = sh < 640 ? 10 : 16;
  const fit = Math.min(sw / (cw + px * 2), sh / (ch + py * 2));
  const refFit = Math.min(sw / (VIEWPORT_REF.width + px * 2), sh / (VIEWPORT_REF.height + py * 2));
  const scale = options.expanded ? Math.min(Math.max(fit, 0.85), 1.15) : Math.min(Math.max(fit, refFit * 0.55), 1.25);
  return {
    scale,
    offsetX: options.expanded && cw * scale > sw ? 0 : (sw - cw * scale) / 2,
    offsetY: (sh - ch * scale) / 2,
  };
}

export function clampViewportTransform(
  viewportWidth: number, viewportHeight: number, t: ViewportTransform,
  options: { canvasWidth?: number; canvasHeight?: number } = {},
): ViewportTransform {
  const cw = (options.canvasWidth ?? CONNECTION_CANVAS.width) * t.scale;
  const ch = (options.canvasHeight ?? CONNECTION_CANVAS.height) * t.scale;
  const sw = Math.max(1, viewportWidth);
  const sh = Math.max(1, viewportHeight);
  const clampAxis = (vp: number, content: number, off: number, over: number) =>
    clamp(off, Math.min(0, vp - content) - over, Math.max(0, vp - content) + over);
  return {
    scale: t.scale,
    offsetX: clampAxis(sw, cw, t.offsetX, Math.min(420, sw * 0.35)),
    offsetY: clampAxis(sh, ch, t.offsetY, Math.min(320, sh * 0.28)),
  };
}

export const viewportToCanvasPoint = (x: number, y: number, t: ViewportTransform) => ({
  x: (x - t.offsetX) / t.scale,
  y: (y - t.offsetY) / t.scale,
});

export function resolveSnappedNodePosition(
  model: TopologyGraphModel,
  key: { id: string; kind: NodeKind },
  x: number, y: number,
): InfraNodePosition {
  const { width: cw, height: ch } = model.canvasSize;
  const node = model.nodeByGraphKey.get(graphNodeKey(key));
  if (!node) {
    return {
      x: clamp(x, CONNECTION_CANVAS.infraHalfWidth + 24, cw - CONNECTION_CANVAS.infraHalfWidth - 24),
      y: clamp(y, 120, ch - CONNECTION_CANVAS.nodeHalfHeight - 24),
    };
  }
  return resolveNodeSpacing(node, { x, y }, model.allNodes, TOPOLOGY_MIN_NODE_GAP, ch, cw);
}

export function hoverFocusState(model: TopologyGraphModel, hoveredNodeId: string | null): HoverFocusState {
  if (!hoveredNodeId) return { active: false, nodeIds: new Set(), edgeIds: new Set() };
  const nodeIds = new Set([hoveredNodeId]);
  const edgeIds = new Set<string>();
  const walk = (adj: Map<string, EdgeRef[]>, forward: boolean) => {
    const queue = [hoveredNodeId];
    const visited = new Set([hoveredNodeId]);
    while (queue.length) {
      for (const e of adj.get(queue.shift()!) ?? []) {
        edgeIds.add(e.id);
        nodeIds.add(e.from.id);
        nodeIds.add(e.to.id);
        const next = forward ? e.to.id : e.from.id;
        if (!visited.has(next)) { visited.add(next); queue.push(next); }
      }
    }
  };
  walk(model.forwardAdjacency, true);
  walk(model.reverseAdjacency, false);
  return { active: true, nodeIds, edgeIds };
}

function clampNodePos(n: ConnectionNode, x: number, y: number, ch: number, cw: number): InfraNodePosition {
  return {
    x: clamp(x, nodeHalfWidth(n) + 24, cw - nodeHalfWidth(n) - 24),
    y: clamp(y, nodeHalfHeight(n) + 24, ch - nodeHalfHeight(n) - 24),
  };
}

function resolveNodeSpacing(
  node: ConnectionNode, desired: InfraNodePosition, nodes: ConnectionNode[],
  minGap: number = TOPOLOGY_MIN_NODE_GAP, ch: number = CONNECTION_CANVAS.height, cw: number = CONNECTION_CANVAS.width,
): InfraNodePosition {
  let c = clampNodePos(node, desired.x, desired.y, ch, cw);
  const others = nodes.filter((o) => o !== node);
  if (!others.length) return c;
  for (let iter = 0; iter < others.length * 3; iter += 1) {
    let moved = false;
    for (const o of others) {
      const dx = c.x - o.x;
      const dy = c.y - o.y;
      const ox = nodeHalfWidth(node) + nodeHalfWidth(o) + minGap - Math.abs(dx);
      const oy = nodeHalfHeight(node) + nodeHalfHeight(o) + minGap - Math.abs(dy);
      if (ox <= 0 || oy <= 0) continue;
      if (ox < oy) {
        const dir = dx === 0 ? (c.x >= cw / 2 ? 1 : -1) : Math.sign(dx);
        c = clampNodePos(node, c.x + dir * (ox + 1), c.y, ch, cw);
      } else {
        const dir = dy === 0 ? (c.y >= o.y ? 1 : -1) : Math.sign(dy);
        c = clampNodePos(node, c.x, c.y + dir * (oy + 1), ch, cw);
      }
      moved = true;
    }
    if (!moved) break;
  }
  return c;
}

function buildInfraNodes(infra: InfraProbe[], infraOrderIds: string[]): ConnectionNode[] {
  const map = new Map(infra.map((p) => [infraNodeId(p), p]));
  const ordered = [
    ...infraOrderIds.filter((id) => map.has(id)),
    ...[...map.keys()].filter((id) => !infraOrderIds.includes(id)).sort(),
  ];
  return ordered.map((id) => {
    const p = map.get(id)!;
    const sub = p.version?.length ? p.version : p.latencyMs > 0 ? `${p.latencyMs.toFixed(0)}ms` : "";
    return makeNode("infra", id, p.name, sub, { status: p.status });
  });
}

// ── Flow layout ──────────────────────────────────────────────────
interface FlowSection { id: string; label: string; nodes: ConnectionNode[]; }
interface FlowStage { id: string; sections: FlowSection[]; }

function layoutFlow(
  allStages: FlowStage[],
  edges: Array<{ from: ConnectionNode; to: ConnectionNode }>,
  dlqSource: Map<string, string>,
  aspect?: number,
  arrangement: TopologyArrangement = {},
): { width: number; height: number; sections: TopologySection[] } {
  const stages = allStages
    .map((s) => ({ ...s, sections: s.sections.filter((sec) => sec.nodes.length > 0) }))
    .filter((s) => s.sections.length > 0);
  for (const s of stages) for (const sec of s.sections) sec.nodes = [...sec.nodes].sort((a, b) => a.id.localeCompare(b.id));

  const stageOf = new Map<string, number>();
  stages.forEach((st, i) => st.sections.forEach((sec) => sec.nodes.forEach((n) => stageOf.set(graphNodeKey(n), i))));
  const neighbours = new Map<string, string[]>();
  for (const e of edges) {
    const a = graphNodeKey(e.from);
    const b = graphNodeKey(e.to);
    if (!stageOf.has(a) || !stageOf.has(b) || stageOf.get(a) === stageOf.get(b)) continue;
    (neighbours.get(a) ?? neighbours.set(a, []).get(a)!).push(b);
    (neighbours.get(b) ?? neighbours.set(b, []).get(b)!).push(a);
  }

  const rank = new Map<string, number>();
  const rankStage = (st: FlowStage) => {
    const ns = st.sections.flatMap((s) => s.nodes);
    ns.forEach((n, i) => rank.set(graphNodeKey(n), (i + 0.5) / ns.length));
  };
  stages.forEach(rankStage);

  const sortStage = (st: FlowStage) => {
    for (const sec of st.sections) {
      const pull = new Map(
        sec.nodes.map((n) => {
          const rs = (neighbours.get(graphNodeKey(n)) ?? []).map((k) => rank.get(k)!);
          return [n, rs.length ? rs.reduce((a, b) => a + b, 0) / rs.length : rank.get(graphNodeKey(n))!];
        }),
      );
      sec.nodes.sort((a, b) => pull.get(a)! - pull.get(b)! || a.id.localeCompare(b.id));
      if (sec.id === "queue") sec.nodes = dlqsUnderSources(sec.nodes, dlqSource);
    }
    rankStage(st);
  };
  for (let pass = 0; pass < 4; pass += 1) (pass % 2 === 0 ? stages : [...stages].reverse()).forEach(sortStage);

  for (const st of stages) {
    for (const sec of st.sections) {
      const saved = arrangement.order?.[`${st.id}:${sec.id}`];
      if (!saved?.length) continue;
      const at = new Map(saved.map((k, i) => [k, i]));
      const before = new Map(sec.nodes.map((n, i) => [n, i]));
      const slot = (n: ConnectionNode) => at.get(graphNodeKey(n)) ?? saved.length + before.get(n)!;
      sec.nodes.sort((a, b) => slot(a) - slot(b));
    }
  }

  type Column = { bottom: number; nodes: ConnectionNode[]; sections: TopologySection[] };
  const place = (wrapRows: number, gapK: number, stackTail: boolean) => {
    const nodeGap = FLOW.nodeGap * gapK;
    const sectionGap = FLOW.sectionGap * gapK;
    const layColumn = (stage: FlowStage, x: number, y0: number) => {
      const nodes = stage.sections.flatMap((s) => s.nodes);
      const halfW = Math.max(...nodes.map(nodeHalfWidth));
      const subColsOf = (s: FlowSection) => Math.ceil(s.nodes.length / wrapRows);
      const widthOf = (sc: number) => sc * halfW * 2 + (sc - 1) * FLOW.subColGap;
      const colW = Math.max(...stage.sections.map((s) => widthOf(subColsOf(s))));
      const column: Column = { bottom: 0, nodes, sections: [] };
      let y = y0;
      for (const sec of stage.sections) {
        const top = y;
        if (sec.label) y += FLOW.header;
        const sc = subColsOf(sec);
        const left = x + (colW - widthOf(sc)) / 2;
        if (sc > 1) {
          const rows = Math.ceil(sec.nodes.length / sc);
          const rowH = Array.from({ length: rows }, () => 0);
          sec.nodes.forEach((n, i) => { rowH[i % rows] = Math.max(rowH[i % rows], nodeHalfHeight(n) * 2); });
          const rowTop = rowH.map((_, r) => y + rowH.slice(0, r).reduce((a, h) => a + h + nodeGap, 0));
          sec.nodes.forEach((n, i) => {
            n.x = left + halfW + Math.floor(i / rows) * (halfW * 2 + FLOW.subColGap);
            n.y = rowTop[i % rows] + nodeHalfHeight(n);
          });
          y += rowH.reduce((a, h) => a + h + nodeGap, 0) - nodeGap;
        } else {
          for (const n of sec.nodes) {
            n.x = left + halfW;
            y += nodeHalfHeight(n);
            n.y = y;
            y += nodeHalfHeight(n) + nodeGap;
          }
          y -= nodeGap;
        }
        if (sec.label) {
          column.sections.push({
            id: `${stage.id}:${sec.id}`, label: sec.label, count: sec.nodes.length,
            nodeKeys: sec.nodes.map(graphNodeKey), offset: { x: 0, y: 0 },
            x: x - 18, y: top, width: colW + 36, height: y - top + 18,
          });
        }
        y += sectionGap;
      }
      column.bottom = y - sectionGap;
      return { colW, column };
    };

    const compute = stages.findIndex((s) => s.id === "compute");
    const tail = stackTail && compute >= 0 ? stages.slice(compute + 1) : [];
    const bands = tail.length >= 2 ? [tail.slice(0, 1), tail.slice(1)] : [];
    const row = bands.length ? stages.slice(0, compute + 1) : stages;
    const columns: Column[] = [];
    let x: number = FLOW.pad;
    for (const st of row) {
      const { colW, column } = layColumn(st, x, 0);
      columns.push(column);
      x += colW + FLOW.colGap;
    }
    if (bands.length) {
      const stack: Column = { bottom: 0, nodes: [], sections: [] };
      let right = x;
      let y = 0;
      for (const band of bands) {
        let bx = x;
        let bottom = y;
        for (const st of band) {
          const { colW, column } = layColumn(st, bx, y);
          stack.nodes.push(...column.nodes);
          stack.sections.push(...column.sections);
          bottom = Math.max(bottom, column.bottom);
          bx += colW + FLOW.colGap;
        }
        right = Math.max(right, bx);
        y = bottom + sectionGap * 1.5;
      }
      stack.bottom = y - sectionGap * 1.5;
      columns.push(stack);
      x = right;
    }
    return { contentW: x - FLOW.colGap - FLOW.pad, contentH: Math.max(0, ...columns.map((c) => c.bottom)), columns };
  };

  let wrapRows: number = FLOW.wrapRows;
  let stackTail = false;
  let gapK = 1;
  if (aspect && aspect > 0) {
    const span = (r: number, stack: boolean) => {
      const { contentW, contentH } = place(r, 1, stack);
      return Math.max(contentW + FLOW.pad * 2, (contentH + FLOW.pad * 2) / aspect);
    };
    let best = span(wrapRows, stackTail);
    for (const stack of [false, true]) {
      for (const r of [4, 5, 6, 7, 8, 10]) {
        const next = span(r, stack);
        if (next < best - 1) [best, wrapRows, stackTail] = [next, r, stack];
      }
    }
    const a = place(wrapRows, 1, stackTail);
    const b = place(wrapRows, 2, stackTail);
    const want = Math.max(FLOW.minWidth, a.contentW + FLOW.pad * 2) * aspect - FLOW.pad * 2;
    if (b.contentH > a.contentH && want > a.contentH) gapK = Math.min(2.2, 1 + (want - a.contentH) / (b.contentH - a.contentH));
  }
  const { contentW, contentH, columns } = place(wrapRows, gapK, stackTail);
  const width = Math.max(FLOW.minWidth, contentW + FLOW.pad * 2);
  const height = Math.max(aspect ? width * aspect : FLOW.minHeight, contentH + FLOW.pad * 2);
  const dx = (width - contentW) / 2 - FLOW.pad;
  const sections: TopologySection[] = [];
  for (const col of columns) {
    const dy = (height - col.bottom) / 2;
    for (const n of col.nodes) { n.x += dx; n.y += dy; }
    for (const sec of col.sections) sections.push({ ...sec, x: sec.x + dx, y: sec.y + dy });
  }

  const nodeOf = new Map(stages.flatMap((st) => st.sections.flatMap((s) => s.nodes)).map((n) => [graphNodeKey(n), n]));
  for (const sec of sections) {
    const off = arrangement.offsets?.[sec.id];
    if (!off || (!off.x && !off.y)) continue;
    const moved = { ...sec, x: sec.x + off.x, y: sec.y + off.y };
    const inside = moved.x >= 0 && moved.y >= 0 && moved.x + moved.width <= width && moved.y + moved.height <= height;
    if (!inside || sections.some((o) => o !== sec && rectsOverlap(moved.x, moved.y, moved.x + moved.width, moved.y + moved.height, o.x, o.y, o.x + o.width, o.y + o.height))) continue;
    Object.assign(sec, { x: moved.x, y: moved.y, offset: { ...off } });
    for (const k of sec.nodeKeys) { const n = nodeOf.get(k); if (n) { n.x += off.x; n.y += off.y; } }
  }
  return { width, height, sections };
}

function dlqsUnderSources(queues: ConnectionNode[], dlqSource: Map<string, string>): ConnectionNode[] {
  const ids = new Set(queues.map((q) => q.id));
  const tucked = (q: ConnectionNode) => dlqSource.has(q.id) && ids.has(dlqSource.get(q.id)!) && dlqSource.get(q.id) !== q.id;
  const out: ConnectionNode[] = [];
  const place = (q: ConnectionNode, depth: number) => {
    out.push(q);
    if (depth > 4) return;
    for (const d of queues) if (tucked(d) && dlqSource.get(d.id) === q.id) place(d, depth + 1);
  };
  for (const q of queues) if (!tucked(q)) place(q, 0);
  for (const q of queues) if (!out.includes(q)) out.push(q);
  return out;
}

export function sectionFrame(
  model: TopologyGraphModel,
  section: TopologySection,
  moved: Record<string, InfraNodePosition> = {},
): { x: number; y: number; width: number; height: number } | null {
  let left = Infinity, right = -Infinity, top = Infinity, bottom = -Infinity;
  for (const key of section.nodeKeys) {
    const n = model.nodeByGraphKey.get(key);
    if (!n) continue;
    const at = moved[key];
    const b = nodeBounds(at ? { ...n, x: at.x, y: at.y } : n);
    left = Math.min(left, b.left); right = Math.max(right, b.right);
    top = Math.min(top, b.top); bottom = Math.max(bottom, b.bottom);
  }
  return left === Infinity ? null : { x: left - 18, y: top - FLOW.header, width: right - left + 36, height: bottom - top + FLOW.header + 18 };
}

export function framesCollide(model: TopologyGraphModel, moved: Record<string, InfraNodePosition>): boolean {
  const frames = model.sections.map((s) => ({
    touched: s.nodeKeys.some((k) => k in moved),
    frame: sectionFrame(model, s, moved),
  }));
  for (let i = 0; i < frames.length; i++) {
    const a = frames[i];
    if (!a.touched || !a.frame) continue;
    for (let j = 0; j < frames.length; j++) {
      const b = frames[j];
      if (i === j || !b.frame || (b.touched && j < i)) continue;
      if (rectsOverlap(a.frame.x, a.frame.y, a.frame.x + a.frame.width, a.frame.y + a.frame.height, b.frame.x, b.frame.y, b.frame.x + b.frame.width, b.frame.y + b.frame.height)) return true;
    }
  }
  const sectioned = new Set(model.sections.flatMap((s) => s.nodeKeys));
  for (const [k, at] of Object.entries(moved)) {
    const n = model.nodeByGraphKey.get(k);
    if (!n || sectioned.has(k)) continue;
    const b = nodeBounds({ ...n, x: at.x, y: at.y });
    if (frames.some(({ frame: f }) => f && rectsOverlap(b.left, b.top, b.right, b.bottom, f.x, f.y, f.x + f.width, f.y + f.height))) return true;
  }
  return false;
}

export function findSectionHeaderAt(model: TopologyGraphModel, x: number, y: number): TopologySection | null {
  return model.sections.find((s) => x >= s.x && x <= s.x + s.width && y >= s.y && y <= s.y + FLOW.header) ?? null;
}

function refreshEdges(model: TopologyGraphModel): void {
  for (const s of model.sections) {
    const frame = sectionFrame(model, s);
    if (frame) Object.assign(s, frame);
  }
  const { queueToDlq, ...laned } = model.edges;
  for (const group of Object.values(laned) as LaneEdge[][]) {
    group.sort((a, b) => a.from.y - b.from.y || a.to.y - b.to.y || a.id.localeCompare(b.id));
    const bySource = new Map<string, LaneEdge[]>();
    for (const e of group) (bySource.get(e.from.id) ?? bySource.set(e.from.id, []).get(e.from.id)!).push(e);
    for (const sibs of bySource.values()) {
      sibs.forEach((e, lane) => {
        e.lane = lane;
        e.laneCount = sibs.length;
        e.path = portConnectPath(e.from, e.to, lane, sibs.length);
      });
    }
  }
  for (const e of queueToDlq) e.path = dlqArcPath(e.from, e.to);

  const sources = [...new Set(model.edges.functionToInfra.map((e) => e.from))].sort((a, b) => a.y - b.y || a.id.localeCompare(b.id));
  const boxes = model.edges.functionToInfra.length ? model.allNodes.map(nodeBounds) : [];
  for (const e of model.edges.functionToInfra) {
    e.lane = sources.indexOf(e.from);
    e.laneCount = sources.length;
    e.path = metroPath(e.from, e.to, e.lane, boxes, model.sections);
  }
  const cache = model.nodes.cacheExtension;
  model.cacheBus = cache
    ? { in: busPath(model.nodes.functions, cache, "right"), out: busPath(model.nodes.secrets, cache, "left") }
    : null;
  model.infraLane = buildInfraLane(model.nodes.infra);
  model.infraRoute = { x: model.infraLane.x + model.infraLane.width / 2, y: model.infraLane.y - 26 };
}

function busPath(nodes: ConnectionNode[], hub: ConnectionNode, side: "left" | "right"): string | null {
  if (!nodes.length) return null;
  const boxes = nodes.map(nodeBounds);
  const top = Math.min(...boxes.map((b) => b.top)) + 12;
  const bottom = Math.max(...boxes.map((b) => b.bottom)) - 12;
  const dir = side === "right" ? 1 : -1;
  const bx = side === "right" ? Math.max(...boxes.map((b) => b.right)) + 28 : Math.min(...boxes.map((b) => b.left)) - 28;
  const port = portPos(hub, side === "right" ? "input" : "output");
  const mid = clamp(port.y, top, bottom);
  const reach = Math.max(40, Math.abs(port.x - bx) * 0.45);
  return `M ${bx - dir * 12} ${top} L ${bx} ${top} L ${bx} ${bottom} L ${bx - dir * 12} ${bottom} M ${bx} ${mid} C ${bx + dir * reach} ${mid}, ${port.x - dir * reach} ${port.y}, ${port.x} ${port.y}`;
}

function buildInfraLane(nodes: ConnectionNode[]) {
  if (!nodes.length) return { x: 260, y: CONNECTION_CANVAS.height - 320, width: CONNECTION_CANVAS.width - 520, height: 92 };
  const left = Math.min(...nodes.map((n) => n.x - CONNECTION_CANVAS.infraHalfWidth));
  const right = Math.max(...nodes.map((n) => n.x + CONNECTION_CANVAS.infraHalfWidth));
  const top = Math.min(...nodes.map((n) => n.y - CONNECTION_CANVAS.nodeHalfHeight));
  const bottom = Math.max(...nodes.map((n) => n.y + CONNECTION_CANVAS.nodeHalfHeight));
  return { x: left - 20, y: top - 24, width: right - left + 40, height: bottom - top + 48 };
}

export function portPos(node: ConnectionNode, role: "input" | "output"): InfraNodePosition {
  const b = nodeBounds(node);
  const inSide: NodeSide = node.inputSide ?? "left";
  const outSide: NodeSide = node.outputSide ?? "right";
  const side = role === "input" ? inSide : outSide;
  const shift = inSide === outSide ? (role === "input" ? -14 : 14) : 0;
  if (side === "left") return { x: b.left, y: nodeHeaderY(node) + shift };
  if (side === "right") return { x: b.right, y: nodeHeaderY(node) + shift };
  if (side === "top") return { x: node.x + shift, y: b.top };
  return { x: node.x + shift, y: b.bottom };
}

const SIDE_DIR: Record<NodeSide, InfraNodePosition> = {
  right: { x: 1, y: 0 }, left: { x: -1, y: 0 }, top: { x: 0, y: -1 }, bottom: { x: 0, y: 1 },
};

function metroPath(
  from: ConnectionNode, to: ConnectionNode, lane: number, obstacles: Rect[], sections: TopologySection[],
): string {
  const start = portPos(from, "output");
  const end = portPos(to, "input");
  const outDir = SIDE_DIR[from.outputSide ?? "right"];
  const inDir = SIDE_DIR[to.inputSide ?? "left"];
  const offset = lane * METRO_LANE;
  const leave = (from.outputSide ?? "right") === "right" ? 64 : 24;
  const p = { x: start.x + outDir.x * (leave + offset), y: start.y + outDir.y * (leave + offset) };
  const q = { x: end.x + inDir.x * (22 + offset), y: end.y + inDir.y * (22 + offset) };
  const box = nodeBounds(to);

  const routeCost = (middle: InfraNodePosition[]) => {
    const pts = [p, ...middle, q];
    let cards = 0, labels = 0, length = 0;
    for (let i = 1; i < pts.length; i++) {
      const a = pts[i - 1], b = pts[i];
      const minX = Math.min(a.x, b.x), maxX = Math.max(a.x, b.x);
      const minY = Math.min(a.y, b.y), maxY = Math.max(a.y, b.y);
      for (const n of obstacles) if (rectsOverlap(minX, minY, maxX, maxY, n.left - 4, n.top - 4, n.right + 4, n.bottom + 4)) cards += 1;
      for (const s of sections) if (rectsOverlap(minX, minY, maxX, maxY, s.x, s.y, s.x + s.width, s.y + FLOW.header - 8)) labels += 1;
      length += maxX - minX + maxY - minY;
    }
    return cards * 1e6 + labels * 1e4 + length + middle.length * 40;
  };

  const gapsY = [box.top - 18 - offset, box.bottom + 18 + offset];
  const gapsX = [box.left - 22 - offset, box.right + 22 + offset];
  const candidates: InfraNodePosition[][] = [
    [{ x: p.x, y: q.y }], [{ x: q.x, y: p.y }],
    ...gapsY.map((gy) => [{ x: p.x, y: gy }, { x: q.x, y: gy }]),
    ...gapsX.map((gx) => [{ x: gx, y: p.y }, { x: gx, y: q.y }]),
    ...gapsY.flatMap((gy) => gapsX.map((gx) => [{ x: p.x, y: gy }, { x: gx, y: gy }, { x: gx, y: q.y }])),
  ];
  let best = candidates[0], bestCost = Infinity;
  for (const m of candidates) { const cost = routeCost(m); if (cost < bestCost) [best, bestCost] = [m, cost]; }
  return roundedPolyline([start, p, ...best, q, end], 12);
}

function roundedPolyline(points: InfraNodePosition[], radius: number): string {
  const pts = points.filter((p, i) => i === 0 || Math.abs(p.x - points[i - 1].x) > 0.5 || Math.abs(p.y - points[i - 1].y) > 0.5);
  let d = `M ${pts[0].x} ${pts[0].y}`;
  for (let i = 1; i < pts.length - 1; i++) {
    const [a, b, c] = [pts[i - 1], pts[i], pts[i + 1]];
    const inLen = Math.hypot(b.x - a.x, b.y - a.y);
    const outLen = Math.hypot(c.x - b.x, c.y - b.y);
    const r = Math.min(radius, inLen / 2, outLen / 2);
    d += ` L ${b.x - ((b.x - a.x) / inLen) * r} ${b.y - ((b.y - a.y) / inLen) * r} Q ${b.x} ${b.y}, ${b.x + ((c.x - b.x) / outLen) * r} ${b.y + ((c.y - b.y) / outLen) * r}`;
  }
  const last = pts[pts.length - 1];
  return `${d} L ${last.x} ${last.y}`;
}

function portConnectPath(from: ConnectionNode, to: ConnectionNode, lane: number, laneCount: number): string {
  const s = portPos(from, "output");
  const e = portPos(to, "input");
  const outDir = SIDE_DIR[from.outputSide ?? "right"];
  const inDir = SIDE_DIR[to.inputSide ?? "left"];
  const tension = clamp(Math.hypot(e.x - s.x, e.y - s.y) * 0.42, 40, 180);
  const off = laneCount > 1 ? (lane - (laneCount - 1) / 2) * 14 : 0;
  const px = -outDir.y * off;
  const py = outDir.x * off;
  return `M ${s.x} ${s.y} C ${s.x + outDir.x * tension + px} ${s.y + outDir.y * tension + py}, ${e.x + inDir.x * tension + px} ${e.y + inDir.y * tension + py}, ${e.x} ${e.y}`;
}

function dlqArcPath(from: ConnectionNode, to: ConnectionNode): string {
  const sx = from.x - CONNECTION_CANVAS.nodeHalfWidth;
  const ex = to.x - CONNECTION_CANVAS.nodeHalfWidth;
  return `M ${sx} ${from.y} C ${sx - 50} ${from.y}, ${ex - 50} ${to.y}, ${ex} ${to.y}`;
}

function filterLabel(fc: FilterCriteria | undefined): string | null {
  if (!fc?.Filters.length) return null;
  try {
    const body = JSON.parse(fc.Filters[0].Pattern).body;
    if (!body || typeof body !== "object") return null;
    return Object.entries(body)
      .slice(0, 2)
      .map(([k, v]) => `${k}=${(Array.isArray(v) ? v : [v]).slice(0, 2).join("|")}`)
      .join(",");
  } catch {
    const raw = fc.Filters[0].Pattern;
    return raw.length > 16 ? `${raw.slice(0, 15)}…` : raw;
  }
}

function buildTraceEdgeActivity(recentTraces: RequestTrace[], now: number): Map<string, EdgeActivity> {
  const map = new Map<string, EdgeActivity>();
  const bump = (key: string, trace: RequestTrace) => {
    const a = map.get(key) ?? { count: 0, hasError: false, latestMs: 0 };
    a.count += 1;
    if (trace.status >= 500) a.hasError = true;
    if (trace.durationMs > a.latestMs) a.latestMs = trace.durationMs;
    map.set(key, a);
  };

  for (const trace of recentTraces) {
    if (now - new Date(trace.startedAt).getTime() > TRACE_WINDOW_MS) continue;
    const find = (...kinds: string[]) => trace.spans.find((s) => kinds.includes(s.kind));
    const eb = find("eventbridge"), pipe = find("pipe"), fn = find("lambda"), topic = find("topic"), queue = find("queue");
    const ddb = find("dynamodb", "ddb"), dlq = find("dlq"), s3 = find("s3");
    const secrets = trace.spans.filter((s) => s.kind === "secrets" || s.kind === "secret");
    const hasCache = secrets.length > 0 || !!find("cache_extension", "cache-extension");

    if (ddb && pipe) bump(`pipe-in::${ddb.name}→${pipe.name}`, trace);
    const key =
      trace.gatewayId && (fn || queue) ? `gw::${trace.gatewayId}→${(fn ?? queue)!.name}`
      : eb && fn ? `eventbridge::${eb.name}→${fn.name}`
      : eb && queue ? `eventbridge::${eb.name}→${queue.name}`
      : pipe && fn ? `eventbridge::${pipe.name}→${fn.name}`
      : topic && queue ? `sns::${topic.name}→${queue.name}`
      : topic && fn ? `sns::${topic.name}→${fn.name}`
      : queue && dlq ? `dlq::${queue.name}→${dlq.name}`
      : queue && fn ? `queue::${queue.name}→${fn.name}`
      : ddb && fn ? `dynamodb::${ddb.name}→${fn.name}`
      : s3 && fn ? `s3::${bucketNameFromSpan(s3.name)}→${fn.name}`
      : null;
    if (key) bump(key, trace);
    if (hasCache) {
      bump("cache::global", trace);
      if (fn) bump(`fn::${fn.name}`, trace);
      for (const name of new Set(secrets.map((s) => s.name).filter(Boolean))) bump(`cache::secret:${name}`, trace);
    }
  }
  return map;
}

function fnActivity(map: Map<string, EdgeActivity>, fnName: string): EdgeActivity | undefined {
  const direct = map.get(`fn::${fnName}`);
  if (direct) return direct;
  for (const [k, a] of map) if (k.endsWith(`→${fnName}`)) return a;
  return undefined;
}

function aggregateActivity(xs: EdgeActivity[]): EdgeActivity | undefined {
  if (!xs.length) return undefined;
  return xs.reduce(
    (acc, a) => ({ count: acc.count + a.count, latestMs: Math.max(acc.latestMs, a.latestMs), hasError: acc.hasError || a.hasError }),
    { count: 0, latestMs: 0, hasError: false },
  );
}
