// PROTOTYPE, throwaway. Everything here is fake and in memory: no fetch, no storage, no AWS.
import { parseAWSCredentialPaste } from "#lib/aws-credential-paste";

export type Side = "local" | "aws";
export type Item = Record<string, string | number | boolean>;
export interface Table {
  name: string;
  pk: string;
  sk: string;
  gsis: string[];
  ttl: string;
  stream: string;
  billing: string;
  triggers: string[];
  items: Item[];
}
export interface Account {
  id: string;
  label: string;
  region: string;
  nonProd: boolean;
}
export interface DiffRow {
  label: string;
  local: string;
  aws: string;
  state: "same" | "diff" | "note";
  why?: string;
}
export interface Draft {
  side: Side;
  table: string;
  index: number;
  original: string;
  text: string;
  stage: "edit" | "review";
  error: string;
  conflict: boolean;
}

const DEV: Account = { id: "111122223333", label: "tenant-dev", region: "eu-west-2", nonProd: true };
const SHARED: Account = { id: "444455556666", label: "shared-test", region: "eu-west-2", nonProd: false };
export const WRITE_MINUTES = 15;

export const FAKE_KEYS = [
  'export AWS_ACCESS_KEY_ID="ASIAFAKEPROTOTYPE7Q2"',
  'export AWS_SECRET_ACCESS_KEY="fake-secret-for-prototype-only"',
  'export AWS_SESSION_TOKEN="fake-session-token-for-prototype-only"',
].join("\n");

function orders(side: Side): Item[] {
  return Array.from({ length: 9 }, (_, i) => ({
    pk: `CUSTOMER#${1040 + (i % 4)}`,
    sk: `ORDER#2026-12-${String(i + 1).padStart(2, "0")}`,
    status: ["PAID", "PENDING", "SHIPPED"][i % 3],
    total: side === "aws" ? 42.5 + i * 11 : 10 + i,
    source: side === "aws" ? "web" : "seed",
  }));
}

function localTables(): Table[] {
  return [
    { name: "orders", pk: "pk (S)", sk: "sk (S)", gsis: [], ttl: "off", stream: "KEYS_ONLY", billing: "PAY_PER_REQUEST", triggers: ["orders-projector"], items: orders("local") },
    { name: "customers", pk: "customerId (S)", sk: "", gsis: ["byEmail"], ttl: "off", stream: "off", billing: "PAY_PER_REQUEST", triggers: [], items: [{ customerId: "1040", email: "ada@example.test", tier: "gold" }, { customerId: "1041", email: "lin@example.test", tier: "basic" }] },
    { name: "sessions", pk: "sessionId (S)", sk: "", gsis: [], ttl: "off", stream: "off", billing: "PAY_PER_REQUEST", triggers: [], items: [{ sessionId: "s-100", userId: "1040", expiresAt: 1797100000 }] },
    { name: "carts", pk: "cartId (S)", sk: "", gsis: [], ttl: "expiresAt", stream: "off", billing: "PAY_PER_REQUEST", triggers: [], items: [{ cartId: "c-1", lines: 3, open: true }] },
    { name: "scratch-events", pk: "id (S)", sk: "", gsis: [], ttl: "off", stream: "off", billing: "PAY_PER_REQUEST", triggers: [], items: [{ id: "evt-1", note: "local experiment" }] },
  ];
}

function awsTables(account: Account): Table[] {
  const prefix = account.id === DEV.id ? "tdev-" : "shared-";
  const all: Table[] = [
    { name: "orders", pk: "pk (S)", sk: "sk (S)", gsis: ["byStatus"], ttl: "off", stream: "NEW_AND_OLD_IMAGES", billing: "PROVISIONED", triggers: ["tdev-orders-projector", "tdev-order-emails"], items: orders("aws") },
    { name: "customers", pk: "customerId (S)", sk: "", gsis: ["byEmail"], ttl: "off", stream: "off", billing: "PAY_PER_REQUEST", triggers: [], items: [{ customerId: "2001", email: "test.one@example.test", tier: "gold" }, { customerId: "2002", email: "test.two@example.test", tier: "basic" }, { customerId: "2003", email: "test.three@example.test", tier: "basic" }] },
    { name: "sessions", pk: "sessionId (S)", sk: "", gsis: [], ttl: "expiresAt", stream: "off", billing: "PAY_PER_REQUEST", triggers: [], items: [{ sessionId: "s-901", userId: "2001", expiresAt: 1797200000 }] },
    { name: "basket-a1b2", pk: "cartId (S)", sk: "", gsis: [], ttl: "expiresAt", stream: "off", billing: "PAY_PER_REQUEST", triggers: [], items: [{ cartId: "c-77", lines: 1, open: true }] },
    { name: "audit-log", pk: "entity (S)", sk: "at (N)", gsis: ["byActor"], ttl: "off", stream: "NEW_IMAGE", billing: "PAY_PER_REQUEST", triggers: ["tdev-audit-export"], items: [{ entity: "order#1", at: 1796900000, actor: "svc-orders" }] },
  ];
  return (account.id === DEV.id ? all : all.slice(0, 2)).map((t) => ({ ...t, name: prefix + t.name }));
}

const autoPairs = (aws: Table[], local: Table[]) =>
  Object.fromEntries(
    aws.flatMap((a) => {
      const match = local.find((l) => a.name.replace(/^(tdev|shared)-/, "") === l.name);
      return match ? [[a.name, match.name]] : [];
    }),
  ) as Record<string, string>;

const wait = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

class Proto {
  local = $state<Table[]>(localTables());
  aws = $state<Table[]>([]);
  /** AWS table name to local table name. */
  pairs = $state<Record<string, string>>({});
  account = $state<Account | null>(null);
  /** "dead": AWS will reject the next call, but Tarn cannot know that yet. */
  keys = $state<"none" | "live" | "dead" | "expired">("none");
  keySuffix = $state("");
  asOf = $state<number | null>(null);
  now = $state(Date.now());
  writeUntil = $state(0);
  busy = $state("");
  pasteError = $state("");
  mismatch = $state<Account | null>(null);
  loaded = $state<Record<string, boolean>>({});
  draft = $state<Draft | null>(null);
  notice = $state("");
  nextPaste = $state<"same" | "different">("same");
  conflictNext = $state(false);
  #retry: { label: string; done: () => void } | null = null;

  readonly writesOn = $derived(this.keys !== "expired" && this.keys !== "none" && this.writeUntil > this.now);
  readonly writeLeft = $derived.by(() => {
    const s = Math.max(0, Math.round((this.writeUntil - this.now) / 1000));
    return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
  });

  tables = (side: Side) => (side === "aws" ? this.aws : this.local);
  find = (side: Side, name: string | null | undefined) => this.tables(side).find((t) => t.name === name) ?? null;
  localFor = (aws: string) => this.find("local", this.pairs[aws]);
  awsFor = (local: string) => this.aws.find((t) => this.pairs[t.name] === local) ?? null;

  /** A fake AWS call. Reads replay after new keys arrive; writes never do. */
  async #call(label: string, done: () => void, write = false): Promise<boolean> {
    if (this.keys === "expired") {
      if (!write) this.#retry = { label, done };
      return false;
    }
    this.busy = label;
    await wait(450);
    this.busy = "";
    if (this.keys !== "live") {
      this.keys = "expired";
      this.notice = "";
      this.writeUntil = 0;
      this.#retry = write ? null : { label, done };
      return false;
    }
    done();
    if (!write) this.asOf = Date.now();
    return true;
  }

  async paste(text: string) {
    this.pasteError = "";
    this.mismatch = null;
    let suffix = "";
    try {
      const parsed = parseAWSCredentialPaste(text);
      if (parsed.kind !== "temporary") throw new Error("Portal keys need all three values, including AWS_SESSION_TOKEN.");
      suffix = parsed.accessKeyId.slice(-4);
    } catch (err) {
      this.pasteError = err instanceof Error ? err.message : "Could not read those keys.";
      return;
    }
    this.busy = "Checking account";
    await wait(500);
    this.busy = "";
    this.keySuffix = suffix;
    const incoming = this.nextPaste === "different" ? (this.account?.id === SHARED.id ? DEV : SHARED) : (this.account ?? DEV);
    this.nextPaste = "same";
    if (this.account && incoming.id !== this.account.id) {
      this.mismatch = incoming;
      return;
    }
    if (!this.account) this.#open(incoming);
    this.#live();
  }

  #live() {
    this.keys = "live";
    this.writeUntil = 0;
    const retry = this.#retry;
    this.#retry = null;
    if (retry) {
      this.notice = `New keys accepted. Resumed: ${retry.label.toLowerCase()}.`;
      void this.#call(retry.label, retry.done);
    } else {
      this.notice = this.draft?.side === "aws" ? "New keys accepted. Your edit was not sent; review it and save again." : "New keys accepted.";
    }
  }

  #open(account: Account) {
    this.account = account;
    this.aws = awsTables(account);
    this.pairs = autoPairs(this.aws, this.local);
    this.loaded = {};
    this.asOf = Date.now();
    if (this.draft?.side === "aws") this.draft = null;
  }

  acceptMismatch() {
    if (!this.mismatch) return;
    this.#retry = null;
    this.#open(this.mismatch);
    this.mismatch = null;
    this.#live();
  }

  refresh = () => this.#call("Refreshing tables", () => {});
  scan = (side: Side, name: string) => {
    if (side === "local") this.loaded[`local:${name}`] = true;
    else void this.#call(`Reading ${name}`, () => (this.loaded[`aws:${name}`] = true));
  };

  unlockWrites() {
    if (this.account?.nonProd && this.keys !== "expired") {
      this.now = Date.now();
      this.writeUntil = this.now + WRITE_MINUTES * 60_000;
    }
  }
  lockWrites = () => (this.writeUntil = 0);

  edit(side: Side, table: string, index: number) {
    const item = this.find(side, table)?.items[index];
    if (!item) return;
    const text = JSON.stringify(item, null, 2);
    this.draft = { side, table, index, original: text, text, stage: "edit", error: "", conflict: false };
  }

  review() {
    const d = this.draft;
    if (!d) return;
    d.error = "";
    try {
      const value: unknown = JSON.parse(d.text);
      if (typeof value !== "object" || value === null || Array.isArray(value)) throw new Error();
      const table = this.find(d.side, d.table);
      const before = JSON.parse(d.original) as Item;
      for (const key of [table?.pk, table?.sk].filter(Boolean).map((k) => k!.split(" ")[0])) {
        if ((value as Item)[key] !== before[key]) {
          d.error = `${key} is part of the key, so it can't be changed here.`;
          return;
        }
      }
      d.stage = "review";
    } catch {
      d.error = "That isn't a valid JSON object.";
    }
  }

  async save() {
    const d = this.draft;
    if (!d) return;
    const apply = () => {
      const table = this.find(d.side, d.table);
      if (!table) return;
      if (d.side === "aws" && this.conflictNext) {
        this.conflictNext = false;
        table.items[d.index] = { ...table.items[d.index], status: "CHANGED_ELSEWHERE" };
      }
      if (JSON.stringify(table.items[d.index], null, 2) !== d.original) {
        d.conflict = true;
        d.error = "Not saved. Someone changed this item after you opened it.";
        return;
      }
      table.items[d.index] = JSON.parse(d.text) as Item;
      this.notice = `Saved 1 item to ${d.table}.`;
      this.draft = null;
    };
    if (d.side === "local") return apply();
    if (!this.writesOn) return;
    const sent = await this.#call("Saving item", apply, true);
    if (!sent && this.draft) this.draft.error = "Not saved. The session expired before AWS accepted this. Your edit is still here.";
  }

  createLocal(awsName: string) {
    const source = this.find("aws", awsName);
    if (!source) return;
    const name = awsName.replace(/^(tdev|shared)-/, "");
    this.local.push({ ...$state.snapshot(source), name, items: [], triggers: [] });
    this.pairs[awsName] = name;
    this.notice = `Created ${name} locally from the AWS schema. No items copied.`;
  }
  matchLocal(awsName: string) {
    const source = this.find("aws", awsName);
    const target = this.localFor(awsName);
    if (!source || !target) return;
    Object.assign(target, { gsis: [...source.gsis], ttl: source.ttl, stream: source.stream });
    this.notice = `Updated local ${target.name} to match AWS. AWS was not changed.`;
  }
  pair(awsName: string, localName: string) {
    if (localName) this.pairs[awsName] = localName;
  }

  expireKeys() {
    if (this.keys === "live") this.keys = "dead";
  }
  reset() {
    this.local = localTables();
    this.aws = [];
    this.pairs = {};
    this.account = this.asOf = this.mismatch = this.draft = null;
    this.keys = "none";
    this.keySuffix = this.busy = this.pasteError = this.notice = "";
    this.writeUntil = 0;
    this.loaded = {};
    this.nextPaste = "same";
    this.conflictNext = false;
    this.#retry = null;
  }
}

export const proto = new Proto();

export function compare(local: Table, aws: Table): DiffRow[] {
  const row = (label: string, l: string, a: string, why: string, note = false): DiffRow => ({
    label, local: l || "none", aws: a || "none", state: l === a ? "same" : note ? "note" : "diff", why: l === a ? undefined : why,
  });
  return [
    row("Partition key", local.pk, aws.pk, "Reads and writes will behave differently."),
    row("Sort key", local.sk, aws.sk, "Reads and writes will behave differently."),
    row("Global indexes", local.gsis.join(", "), aws.gsis.join(", "), "Queries on this index work in AWS and fail locally."),
    row("TTL", local.ttl, aws.ttl, "AWS deletes expired items; local keeps them."),
    row("Stream", local.stream, aws.stream, "Stream handlers receive different event data."),
    row("Billing", local.billing, aws.billing, "No effect on local behaviour.", true),
  ];
}
export const diffCount = (local: Table, aws: Table) => compare(local, aws).filter((r) => r.state === "diff").length;
export const clock = (ms: number | null) => (ms ? new Date(ms).toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit" }) : "");
