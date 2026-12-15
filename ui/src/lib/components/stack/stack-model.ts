import type { ConnectionNode, NodeKind } from "#lib/components/topology/types";

type Edge = { from: ConnectionNode; to: ConnectionNode };
export type Axial = { q: number; r: number };

export const SHARED_KINDS: ReadonlySet<NodeKind> = new Set(["secret", "extension", "infra"]);
export const SQRT3 = Math.sqrt(3);
export const HEX_DIRS: Axial[] = [{ q: 1, r: 0 }, { q: 1, r: -1 }, { q: 0, r: -1 }, { q: -1, r: 0 }, { q: -1, r: 1 }, { q: 0, r: 1 }];
export const hexDist = (q: number, r: number) => (Math.abs(q) + Math.abs(r) + Math.abs(q + r)) / 2;

export function handleStackSearchKey(e: KeyboardEvent, getQuery: () => string, clearQuery: () => void, focusSearch: () => void, onEscEmpty?: () => void) {
  const typing = e.target instanceof HTMLElement && ["INPUT", "TEXTAREA"].includes(e.target.tagName);
  if (e.key === "Escape") {
    // Listens on the window, so an Escape with nothing to clear belongs to someone else.
    if (getQuery()) clearQuery();
    else if (onEscEmpty) onEscEmpty();
    else return;
    if (typing) (e.target as HTMLElement).blur();
  } else if (e.key === "/" && !typing) {
    e.preventDefault();
    focusSearch();
  }
}

const KIND_RANK: Record<NodeKind, number> = {
  gateway: 0, eventbridge: 0, bucket: 1, topic: 1, queue: 2, dynamodb: 3, function: 3, extension: 4, secret: 5, infra: 5,
};

export interface StackRow { node: ConnectionNode; depth: number; end: number; parentIndex: number | null; refs: number[]; shared: boolean; sharedWith: string[]; }
export interface StackGroup { id: string; title: string; rows: StackRow[]; depth: number; kinds: Partial<Record<NodeKind, number>>; links: Map<string, string[]>; }

export function buildStackGroups(nodes: ConnectionNode[], edges: Edge[]): StackGroup[] {
  const byId = new Map(nodes.map((n) => [n.id, n]));
  const out = new Map<string, ConnectionNode[]>();
  for (const e of edges) {
    if (e.from.id !== e.to.id) (out.get(e.from.id) ?? out.set(e.from.id, []).get(e.from.id)!).push(e.to);
  }

  const parent = new Map<string, string>();
  const find = (id: string): string => {
    let r = id;
    while (parent.get(r) !== r) r = parent.get(r)!;
    parent.set(id, r);
    return r;
  };
  for (const n of nodes) if (!SHARED_KINDS.has(n.kind)) parent.set(n.id, n.id);
  for (const e of edges) if (parent.has(e.from.id) && parent.has(e.to.id)) parent.set(find(e.from.id), find(e.to.id));

  const members = new Map<string, Set<string>>();
  for (const id of parent.keys()) {
    const r = find(id);
    (members.get(r) ?? members.set(r, new Set()).get(r)!).add(id);
  }

  const loose = new Set<string>();
  for (const [root, set] of members) {
    if (set.size === 1 && ![...set].some((id) => (out.get(id) ?? []).some((t) => SHARED_KINDS.has(t.kind)))) {
      loose.add([...set][0]);
      members.delete(root);
    }
  }

  const sharedUsers = new Map<string, Set<string>>();
  for (const [root, set] of members) {
    const stack = [...set];
    while (stack.length) {
      for (const t of out.get(stack.pop()!) ?? []) {
        if (!SHARED_KINDS.has(t.kind) || set.has(t.id)) continue;
        set.add(t.id); stack.push(t.id);
        (sharedUsers.get(t.id) ?? sharedUsers.set(t.id, new Set()).get(t.id)!).add(root);
      }
    }
  }

  const groups = [...members.entries()].map(([root, set]) => layoutGroup(root, set, byId, out));
  if (loose.size) {
    const g = layoutGroup("loose", loose, byId, out);
    g.title = "Unlinked resources";
    groups.push(g);
  }

  const titleOf = new Map(groups.map((g) => [g.id, g.title]));
  for (const g of groups) {
    for (const row of g.rows) {
      if (!row.shared) continue;
      const users = [...(sharedUsers.get(row.node.id) ?? [])].filter((id) => id !== g.id);
      row.sharedWith = users.map((id) => titleOf.get(id) ?? id);
      const label = row.node.fullLabel ?? row.node.label;
      for (const other of users) {
        const via = g.links.get(other) ?? [];
        if (!via.includes(label)) via.push(label);
        g.links.set(other, via);
      }
    }
  }

  return groups.sort((a, b) => (a.id === "loose" ? 1 : b.id === "loose" ? -1 : b.rows.length - a.rows.length || a.title.localeCompare(b.title)));
}

function layoutGroup(id: string, set: Set<string>, byId: Map<string, ConnectionNode>, out: Map<string, ConnectionNode[]>): StackGroup {
  const order = (a: ConnectionNode, b: ConnectionNode) => KIND_RANK[a.kind] - KIND_RANK[b.kind] || (a.fullLabel ?? a.label).localeCompare(b.fullLabel ?? b.label);
  const children = (nid: string) => (out.get(nid) ?? []).filter((t) => set.has(t.id)).sort(order);

  const incoming = new Set<string>();
  for (const nid of set) for (const t of children(nid)) incoming.add(t.id);
  const nodes = [...set].map((nid) => byId.get(nid)!).filter(Boolean).sort(order);
  const roots = nodes.filter((n) => !incoming.has(n.id));

  const rows: StackRow[] = [];
  const placed = new Set<string>();
  const visit = (node: ConnectionNode, depth: number, parentIndex: number | null): number => {
    placed.add(node.id);
    const index = rows.length;
    rows.push({ node, depth, end: depth + 1, parentIndex, refs: [], shared: SHARED_KINDS.has(node.kind), sharedWith: [] });
    let end = depth + 1;
    for (const child of children(node.id)) if (!placed.has(child.id)) end = Math.max(end, visit(child, depth + 1, index));
    return (rows[index].end = end);
  };
  for (const r of roots) visit(r, 0, null);
  for (const n of nodes) if (!placed.has(n.id)) visit(n, 0, null);

  const indexOf = new Map(rows.map((r, i) => [r.node.id, i]));
  rows.forEach((row, i) => {
    for (const child of children(row.node.id)) {
      const ci = indexOf.get(child.id)!;
      if (rows[ci].parentIndex !== i && !row.refs.includes(ci)) row.refs.push(ci);
    }
  });

  const kinds: StackGroup["kinds"] = {};
  for (const n of nodes) kinds[n.kind] = (kinds[n.kind] ?? 0) + 1;
  const lead = roots.find((r) => !SHARED_KINDS.has(r.kind)) ?? nodes[0];
  return { id, title: lead ? (lead.fullLabel ?? lead.label) : id, rows, depth: Math.max(1, ...rows.map((r) => r.end)), kinds, links: new Map() };
}

export const KIND_LABEL: Record<NodeKind, string> = {
  gateway: "API", eventbridge: "Rule", topic: "SNS", queue: "SQS", dynamodb: "DynamoDB",
  bucket: "S3", function: "Lambda", secret: "Secret", extension: "Cache", infra: "External",
};

export const KIND_TAB: Partial<Record<NodeKind, string>> = {
  gateway: "gateways", eventbridge: "eventbridge", topic: "sns", queue: "queues", dynamodb: "dynamodb",
  bucket: "storage", function: "functions", secret: "secrets", infra: "services",
};

export const kindVar = (kind: NodeKind): string => `var(--stack-${kind})`;
