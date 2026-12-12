import { fetchInstanceResource } from "#lib/api";

export type AWSIdentity = { accountId: string; arn: string };
export type ManualAWSCredentials =
  | { kind: "long-lived"; accessKeyId: string; secretAccessKey: string }
  | { kind: "temporary"; accessKeyId: string; secretAccessKey: string; sessionToken: string };
export type AWSCredentials = ManualAWSCredentials | { kind: "profile"; profile: string };
export type AWSConnectionInput = { name: string; region: string; credentials?: AWSCredentials; acceptedIdentity?: AWSIdentity };
export type AWSOwnerState =
  | { kind: "unavailable"; reason: string }
  | { kind: "locked" }
  | { kind: "unlocked"; manualCredentialsAvailable: boolean };
type Status = "verified" | "rejected" | "expired" | "unavailable" | "untested" | "needs-login";
type AWSConnectionMetadata = {
  id: string; name: string; region: string; identity: AWSIdentity;
  createdAt: string; updatedAt: string; lastVerifiedAt: string; lastTestedAt: string;
  status: Status; message: string;
};
export type AWSConnection = AWSConnectionMetadata &
  ({ kind: "profile"; profile: string } | { kind: "long-lived" | "temporary"; accessKeySuffix: string });

const VALID_STATUSES = new Set<string>(["verified", "rejected", "expired", "unavailable", "untested", "needs-login"]);
const BASE = "/_tarn/admin/aws-connections";
let csrfToken = "";
let unlockPromise: Promise<void> | null = null;
let unlockError = "";

export class AWSConnectionError extends Error {
  constructor(message: string, readonly identity?: AWSIdentity, readonly status = 0) {
    super(message);
  }
}

const isRecord = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null && !Array.isArray(v);
const textField = (body: Record<string, unknown>, key: string): string => {
  const v = body[key];
  if (typeof v !== "string") throw new Error("Tarn returned invalid AWS connection metadata.");
  return v;
};

function parseIdentity(v: unknown): AWSIdentity {
  if (!isRecord(v)) throw new Error("Tarn returned an invalid AWS identity.");
  return { accountId: textField(v, "accountId"), arn: textField(v, "arn") };
}

function parseConnection(v: unknown): AWSConnection {
  if (!isRecord(v)) throw new Error("Tarn returned invalid AWS connection metadata.");
  const { kind, status } = v;
  if (kind !== "long-lived" && kind !== "temporary" && kind !== "profile") throw new Error("Unsupported AWS credential kind.");
  if (typeof status !== "string" || !VALID_STATUSES.has(status)) throw new Error("Unsupported AWS connection status.");
  const meta: AWSConnectionMetadata = {
    id: textField(v, "id"), name: textField(v, "name"), region: textField(v, "region"),
    status: status as Status, identity: parseIdentity(v.identity),
    createdAt: textField(v, "createdAt"), updatedAt: textField(v, "updatedAt"),
    lastVerifiedAt: textField(v, "lastVerifiedAt"), lastTestedAt: textField(v, "lastTestedAt"),
    message: typeof v.message === "string" ? v.message : "",
  };
  return kind === "profile"
    ? { ...meta, kind, profile: textField(v, "profile") }
    : { ...meta, kind, accessKeySuffix: textField(v, "accessKeySuffix") };
}

async function request(path: string, method = "GET", body?: unknown): Promise<unknown> {
  const headers = new Headers({ Accept: "application/json" });
  if (method !== "GET") headers.set("X-Tarn-CSRF", csrfToken);
  if (body !== undefined) headers.set("Content-Type", "application/json");
  if (path === "/_tarn/owner/session" && method === "POST") headers.set("X-Tarn-Owner-Request", "1");
  const res = await fetchInstanceResource(path, { method, headers, body: body === undefined ? undefined : JSON.stringify(body), cache: "no-store" });
  if (res.status === 204) return null;
  const result: unknown = await res.json().catch(() => null);
  if (!res.ok) {
    if (res.status === 401) csrfToken = "";
    const msg = isRecord(result) && typeof result.error === "string" ? result.error : "Could not reach AWS connection management.";
    const identity = isRecord(result) && result.identity !== undefined ? parseIdentity(result.identity) : undefined;
    throw new AWSConnectionError(msg, identity, res.status);
  }
  return result;
}

export function unlockAWSOwnerFromLocation(): Promise<void> {
  if (typeof window === "undefined") return Promise.resolve();
  const token = new URLSearchParams(window.location.hash.split("?").slice(1).join("?")).get("aws-unlock");
  if (!token) return unlockPromise ?? Promise.resolve();
  window.history.replaceState(window.history.state, "", `${window.location.pathname}${window.location.search}#settings?section=aws`);
  unlockError = "";
  unlockPromise = request("/_tarn/owner/session", "POST", { token }).then(
    () => { unlockError = ""; },
    (err: unknown) => { unlockError = err instanceof Error ? err.message : "Could not unlock AWS connections."; },
  );
  return unlockPromise;
}

export const ownerUnlockError = () => unlockError;

export async function fetchAWSOwnerState(): Promise<AWSOwnerState> {
  await unlockAWSOwnerFromLocation();
  const res = await request("/_tarn/owner/status");
  if (!isRecord(res)) throw new Error("Tarn returned an invalid owner session.");
  csrfToken = "";
  if (res.available === false) return { kind: "unavailable", reason: textField(res, "reason") };
  if (res.available !== true || typeof res.authenticated !== "boolean") throw new Error("Tarn returned an invalid owner session.");
  if (!res.authenticated) return { kind: "locked" };
  csrfToken = textField(res, "csrfToken");
  if (typeof res.manualCredentialsAvailable !== "boolean") throw new Error("Tarn returned an invalid owner configuration.");
  return { kind: "unlocked", manualCredentialsAvailable: res.manualCredentialsAvailable };
}

export async function fetchAWSProfiles(): Promise<string[]> {
  const res = await request(`${BASE}/profiles`);
  if (!isRecord(res) || !Array.isArray(res.profiles)) throw new Error("Tarn returned invalid AWS profile names.");
  return res.profiles.map((n: unknown) => {
    if (typeof n !== "string") throw new Error("Tarn returned an invalid AWS profile name.");
    return n;
  });
}

export async function fetchAWSConnections(): Promise<AWSConnection[]> {
  const res = await request(BASE);
  if (!isRecord(res) || !Array.isArray(res.connections)) throw new Error("Tarn returned an invalid AWS connection list.");
  return res.connections.map(parseConnection);
}

export const saveAWSConnection = async (id: string | null, input: AWSConnectionInput) =>
  parseConnection(await request(id ? `${BASE}/${encodeURIComponent(id)}` : BASE, id ? "PATCH" : "POST", input));

export const testAWSConnection = async (id: string) => parseConnection(await request(`${BASE}/${encodeURIComponent(id)}/test`, "POST"));
export const deleteAWSConnection = async (id: string) => { await request(`${BASE}/${encodeURIComponent(id)}`, "DELETE"); };
export const lockAWSConnections = async () => { await request("/_tarn/owner/session", "DELETE"); csrfToken = ""; };
