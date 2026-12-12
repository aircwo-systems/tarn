import type { BucketSummary } from "#lib/types";

export type NodeKind =
  | "gateway" | "eventbridge" | "topic" | "queue" | "dynamodb"
  | "bucket" | "function" | "secret" | "extension" | "infra";

export type NodeSide = "top" | "bottom" | "left" | "right";
export type NodeSize = "small" | "medium" | "large";
export type NodeView = string;

export type ConnectionNode = {
  id: string;
  x: number;
  y: number;
  label: string;
  fullLabel?: string;
  sub: string;
  kind: NodeKind;
  status?: string;
  inputSide?: NodeSide;
  outputSide?: NodeSide;
  size?: NodeSize;
  view?: NodeView;
  bucket?: BucketSummary;
  details?: Array<[string, string]>;
  expanded?: boolean;
};
