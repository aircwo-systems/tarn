import type { NodeKind, NodeSize, NodeView } from "../types";

export interface TopologyNodeViewDefinition {
  id: NodeView;
  label: string;
  supportedSizes: readonly NodeSize[];
}

export interface TopologyNodeRegistry {
  kind: NodeKind;
  configTab?: string;
  defaultView: NodeView;
  supportedSizes: readonly NodeSize[];
  views: readonly TopologyNodeViewDefinition[];
}

const S: readonly NodeSize[] = ["small"];
const SM: readonly NodeSize[] = ["small", "medium"];
const ML: readonly NodeSize[] = ["medium", "large"];
const SML: readonly NodeSize[] = ["small", "medium", "large"];

const standard = (
  kind: NodeKind,
  configTab?: string,
  supportedSizes: readonly NodeSize[] = S,
): TopologyNodeRegistry => ({
  kind,
  configTab,
  defaultView: "standard",
  supportedSizes,
  views: [{ id: "standard", label: "Standard", supportedSizes }],
});

const REGISTRY: Record<NodeKind, TopologyNodeRegistry> = {
  gateway: standard("gateway", "gateways"),
  eventbridge: standard("eventbridge", "eventbridge", SML),
  topic: standard("topic", "sns"),
  queue: standard("queue", "queues"),
  dynamodb: standard("dynamodb", "dynamodb", SML),
  bucket: {
    kind: "bucket",
    configTab: "storage",
    defaultView: "standard",
    supportedSizes: SML,
    views: [
      { id: "standard", label: "Standard", supportedSizes: SML },
      { id: "recent-artifacts", label: "Recent artifacts", supportedSizes: ML },
      { id: "artifact-grid", label: "Artifact grid", supportedSizes: ML },
    ],
  },
  function: standard("function", "functions", SML),
  secret: standard("secret", "secrets", S),
  extension: standard("extension", "secrets", SM),
  infra: standard("infra", undefined, SM),
};

const FALLBACK = standard("gateway");

export const getTopologyNodeRegistry = (kind: NodeKind): TopologyNodeRegistry =>
  REGISTRY[kind] ?? FALLBACK;

export const getTopologyNodeViews = (kind: NodeKind, size: NodeSize = "small"): TopologyNodeViewDefinition[] =>
  getTopologyNodeRegistry(kind).views.filter((v) => v.supportedSizes.includes(size));

export const getTopologyNodeSupportedSizes = (kind: NodeKind): readonly NodeSize[] =>
  getTopologyNodeRegistry(kind).supportedSizes;

export const resolveTopologyNodeSize = (kind: NodeKind, requested: NodeSize | undefined): NodeSize => {
  const sizes = getTopologyNodeSupportedSizes(kind);
  return requested && sizes.includes(requested) ? requested : (sizes[0] ?? "small");
};

export const resolveTopologyNodeView = (
  kind: NodeKind,
  requested: NodeView | undefined,
  size: NodeSize = "small",
): NodeView => {
  const reg = getTopologyNodeRegistry(kind);
  const views = getTopologyNodeViews(kind, size);
  if (requested && views.some((v) => v.id === requested)) return requested;
  const def = reg.views.find((v) => v.id === reg.defaultView);
  return def?.supportedSizes.includes(size) ? def.id : (views[0]?.id ?? reg.defaultView);
};

export const getTopologyNodeConfigTab = (kind: NodeKind): string | null =>
  getTopologyNodeRegistry(kind).configTab ?? null;
