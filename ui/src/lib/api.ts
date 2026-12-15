import type * as T from "#lib/types";

let _activeAccountId = "000000000000";
export const setApiAccount = (id: string) => {
  _activeAccountId = id;
};

const accountHeaders = (accountId = _activeAccountId): Record<string, string> =>
  accountId === "000000000000"
    ? {}
    : { Authorization: `AWS4-HMAC-SHA256 Credential=${accountId}/20000101/us-east-1/tarn/aws4_request, SignedHeaders=host, Signature=0` };

function parseBaseUrl(raw: string, rootOnly: boolean): string {
  const input = raw.trim();
  if (!input) return "";
  try {
    const url = new URL(input);
    if (url.hostname === "0.0.0.0" || url.hostname === "::" || url.hostname === "[::]") url.hostname = "127.0.0.1";
    if (rootOnly) {
      url.pathname = "/";
      url.search = "";
      url.hash = "";
    }
    return url.toString().replace(/\/$/, "");
  } catch {
    return rootOnly ? "" : input.replace(/\/$/, "");
  }
}

const rawBase = typeof import.meta !== "undefined" && import.meta.env?.VITE_TARN_API_BASE ? String(import.meta.env.VITE_TARN_API_BASE) : "";
const configuredBase = parseBaseUrl(rawBase, false);
const awsProtocolBase = parseBaseUrl(configuredBase, true);

const endpoint = (path: string) => `${configuredBase}${path}`;
const enc = encodeURIComponent;

function qs(entries: Record<string, string | number | boolean | string[] | undefined>): string {
  const params = new URLSearchParams();
  for (const [k, v] of Object.entries(entries)) {
    if (v === undefined || v === "" || v === false) continue;
    if (Array.isArray(v)) {
      if (v.length) params.set(k, v.join(","));
    } else {
      params.set(k, String(v));
    }
  }
  const s = params.toString();
  return s ? `?${s}` : "";
}

async function extractJSONError(response: Response, fallback: string): Promise<string> {
  try {
    const body = (await response.json()) as { error?: string; message?: string };
    return body.error ?? body.message ?? fallback;
  } catch {
    return fallback;
  }
}

type ReqOpts = {
  method?: string;
  body?: unknown;
  headers?: Record<string, string>;
  signal?: AbortSignal;
  account?: string | false;
  fallback?: string;
  void?: boolean;
};

async function req<R>(path: string, opts: ReqOpts = {}): Promise<R> {
  const hasBody = opts.body !== undefined;
  const headers: Record<string, string> = {
    Accept: "application/json",
    ...(hasBody ? { "Content-Type": "application/json" } : {}),
    ...(opts.account === false ? {} : accountHeaders(opts.account)),
    ...(opts.headers ?? {}),
  };
  const response = await fetch(endpoint(path), {
    method: opts.method ?? "GET",
    headers,
    body: hasBody ? JSON.stringify(opts.body) : undefined,
    signal: opts.signal,
  });
  if (!response.ok) {
    const base = opts.fallback ? `${opts.fallback}: HTTP ${response.status}` : `HTTP ${response.status}`;
    throw new Error(await extractJSONError(response, base));
  }
  return (opts.void ? undefined : await response.json()) as R;
}

const admin = <R>(path: string, opts?: ReqOpts) => req<R>(`/_tarn/admin${path}`, opts);

/** Instance APIs use their own owner session, independently of emulated accounts. */
export const fetchInstanceResource = (path: string, init: RequestInit = {}): Promise<Response> =>
  fetch(endpoint(path), { ...init, credentials: "same-origin" });

/** Fetch a backend resource using the configured base and the currently selected account. */
export function fetchAccountResource(path: string, init: RequestInit = {}): Promise<Response> {
  const headers = new Headers(init.headers);
  for (const [name, value] of Object.entries(accountHeaders())) headers.set(name, value);
  return fetch(endpoint(path), { ...init, headers });
}

/** Thrown when the selected account has been archived on the server. */
export class AccountArchivedError extends Error {
  constructor() {
    super("This account is archived. Restore it from Settings to use it again.");
    this.name = "AccountArchivedError";
  }
}

export interface ServerAccount {
  id: string;
  default: boolean;
  loaded: boolean;
  archived: boolean;
  archivedAt?: string;
  lastActivityAt?: string;
  resources: Record<string, number>;
  resourceTotal: number;
}

export async function fetchAccounts(signal?: AbortSignal): Promise<ServerAccount[]> {
  const body = await admin<{ accounts?: ServerAccount[] }>("/accounts", { signal, account: false, fallback: "Failed to load accounts" });
  return Array.isArray(body.accounts) ? body.accounts : [];
}

export interface MCPSession {
  id: string;
  clientName?: string;
  clientVersion?: string;
  serverVersion?: string;
  pid?: number;
  connectedAt: string;
  lastSeenAt: string;
}

export interface TarnConnections {
  secretsProxy: {
    enabled: boolean;
    address: string;
    requireToken: boolean;
    defaultToken: boolean;
    requests: number;
    denied: number;
    lastRequestAt?: string;
    lastSecretId?: string;
    lastCaller?: string;
    lastStatus?: number;
  };
  mcp: { sessions: MCPSession[] };
}

export async function fetchConnections(signal?: AbortSignal): Promise<TarnConnections> {
  const body = await admin<TarnConnections>("/connections", { signal, account: false, fallback: "Failed to load connections" });
  return { ...body, mcp: { sessions: Array.isArray(body.mcp?.sessions) ? body.mcp.sessions : [] } };
}

export async function changeAccount(id: string, action: "archive" | "restore" | "delete"): Promise<ServerAccount[]> {
  const base = `/accounts/${enc(id)}`;
  const body = await admin<{ accounts?: ServerAccount[] }>(action === "delete" ? base : `${base}/${action}`, {
    method: action === "delete" ? "DELETE" : "POST",
    account: false,
    fallback: `Failed to ${action} account`,
  });
  return Array.isArray(body.accounts) ? body.accounts : [];
}

let lastOverview: { key: string; etag: string; data: T.OverviewResponse } | null = null;

export async function fetchOverview(signal?: AbortSignal): Promise<T.OverviewResponse> {
  const overviewURL = endpoint("/_tarn/admin/overview");
  const accountKey = `${overviewURL}|${_activeAccountId}`;
  const conditional = lastOverview?.key === accountKey ? lastOverview : null;
  const response = await fetch(overviewURL, {
    method: "GET",
    headers: { Accept: "application/json", ...(conditional ? { "If-None-Match": conditional.etag } : {}), ...accountHeaders() },
    signal,
  });

  if (response.status === 404) {
    const health = await fetch(endpoint("/_tarn/health"), {
      method: "GET",
      headers: { Accept: "application/json", ...accountHeaders() },
      signal,
    }).catch(() => null);
    if (health?.ok) {
      throw new Error("Connected to Tarn, but this instance does not expose /_tarn/admin/overview yet. Rebuild and restart Tarn from the latest code.");
    }
  }
  if (response.headers.get("x-amzn-ErrorType") === "AccountArchived") throw new AccountArchivedError();
  if (response.status === 304 && conditional) return conditional.data;
  if (!response.ok) throw new Error(await extractJSONError(response, `HTTP ${response.status}`));

  const overview = (await response.json()) as T.OverviewResponse;
  const etag = response.headers.get("ETag");
  lastOverview = etag ? { key: accountKey, etag, data: overview } : null;
  await Promise.all(
    overview.queues
      .filter((q) => q.approxVisible + q.approxInFlight + q.approxDelayed > 0 && !(Array.isArray(q.recentMessages) && q.recentMessages.length > 0))
      .map(async (q) => {
        try {
          q.recentMessages = await fetchQueueMessages(q.name, signal);
        } catch {
          // Keep overview data even if queue detail fetch fails.
        }
      }),
  );
  return overview;
}

export async function fetchQueueMessages(queueName: string, signal?: AbortSignal): Promise<T.QueueMessageSummary[]> {
  const payload = await admin<T.QueueMessagesResponse>(`/queues/${enc(queueName)}/messages?limit=20`, { signal, fallback: "Failed to load queue messages" });
  return Array.isArray(payload?.messages) ? payload.messages : [];
}

export async function fetchSecretValue(secretName: string, signal?: AbortSignal): Promise<T.SecretValueResult> {
  const payload = await admin<T.SecretValueResult>(`/secrets/${enc(secretName)}/value`, { signal, fallback: "Failed to load secret value" });
  return { name: payload.name ?? secretName, value: payload.value ?? "", valueType: payload.valueType ?? "string" };
}

export const fetchFunctionEnvironment = (functionName: string, signal?: AbortSignal) =>
  admin<T.FunctionEnvironmentResult>(`/functions/${enc(functionName)}/environment`, { signal, fallback: "Failed to load function environment" });

export const invokeFunction = (functionName: string, body: T.InvokeFunctionInput, signal?: AbortSignal) =>
  admin<T.InvokeFunctionResult>(`/functions/${enc(functionName)}/invoke`, { method: "POST", body, signal, fallback: "Failed to invoke function" });

export const sendQueueMessage = (queueName: string, body: T.SendQueueMessageInput, signal?: AbortSignal) =>
  admin<T.SendQueueMessageResult>(`/queues/${enc(queueName)}/send`, { method: "POST", body, signal, fallback: "Failed to send queue message" });

export const purgeQueue = (queueName: string, signal?: AbortSignal) =>
  admin<void>(`/queues/${enc(queueName)}/purge`, { method: "POST", signal, void: true, fallback: "Failed to purge queue" });

export const deleteQueueMessage = (queueName: string, messageId: string, signal?: AbortSignal) =>
  admin<void>(`/queues/${enc(queueName)}/messages/${enc(messageId)}`, { method: "DELETE", signal, void: true, fallback: "Failed to delete queue message" });

export const redriveQueueMessages = (queueName: string, targetQueue?: string, maxMessages?: number, signal?: AbortSignal) =>
  admin<T.RedriveQueueResult>(`/queues/${enc(queueName)}/redrive`, {
    method: "POST",
    body: { targetQueue, maxMessages },
    signal,
    fallback: "Failed to redrive messages",
  });

export const fetchOpenAPI = (apiId: string, signal?: AbortSignal) =>
  admin<unknown>(`/openapi/${enc(apiId)}`, { signal, fallback: "Failed to load OpenAPI spec" });

export interface TryOperationRequest {
  method: string;
  path: string;
  query?: Record<string, string>;
  headers?: Record<string, string>;
  body?: string;
}

export interface TryOperationResponse {
  status: number;
  headers: Record<string, string>;
  body: string;
  truncated?: boolean;
  durationMs: number;
  url: string;
}

export const tryOperation = (apiId: string, body: TryOperationRequest, signal?: AbortSignal) =>
  admin<TryOperationResponse>(`/openapi/${enc(apiId)}/try`, { method: "POST", body, signal, fallback: "Request failed" });

export async function fetchLogGroups(signal?: AbortSignal): Promise<T.LogGroupSummary[]> {
  const data = await admin<unknown>("/logs/groups", { signal, fallback: "Failed to load log groups" });
  return Array.isArray(data) ? (data as T.LogGroupSummary[]) : [];
}

export interface FetchLogEventsParams {
  limit?: number;
  offset?: number;
  level?: string;
  pattern?: string;
  stream?: string;
  cursor?: string;
  order?: "asc" | "desc";
  groups?: string[];
}

export const fetchLogEvents = (groupName: string, params: FetchLogEventsParams = {}, signal?: AbortSignal) =>
  admin<T.LogEventsResponse>(`/logs/events/${enc(groupName)}${qs({ ...params, groups: undefined })}`, { signal, fallback: "Failed to load log events" });

export const fetchAllLogEvents = (params: FetchLogEventsParams = {}, signal?: AbortSignal) =>
  admin<T.LogEventsResponse>(`/logs/events-all${qs({ ...params, offset: undefined })}`, { signal, fallback: "Failed to load log events" });

export interface LogGroupScanResult {
  groupName: string;
  matchCount: number;
  totalEvents: number;
  lastMatch?: string;
  sampleEvents: T.LogEvent[];
}

export interface LogScanResult {
  pattern: string;
  totalMatches: number;
  totalScanned: number;
  durationMs: number;
  groups: LogGroupScanResult[];
}

export interface ScanLogsParams {
  pattern: string;
  level?: string;
  groups?: string[];
  samples?: number;
  startTime?: string;
  endTime?: string;
}

export const scanLogs = (params: ScanLogsParams, signal?: AbortSignal) =>
  admin<LogScanResult>(`/logs/scan${qs({ ...params })}`, { signal, fallback: "Failed to scan logs" });

export type LogSummarySample = Record<string, unknown> & { timestamp: string; logGroup?: string };

export interface LogSummaryGroup {
  key: string;
  count: number;
  levels: Record<string, number>;
  logGroups: string[];
  firstAt: string;
  lastAt: string;
  errors: LogSummarySample[];
  errorsDropped: number;
  first: LogSummarySample;
  last: LogSummarySample;
}

export interface LogSummary {
  groupBy: string;
  window: { from?: string; to?: string };
  totals: {
    eventsScanned: number;
    eventsGrouped: number;
    ungrouped: number;
    runtimeFiltered?: number;
    groups: number;
    groupsReturned: number;
    errorGroups: number;
    truncatedScan?: boolean;
  };
  groups: LogSummaryGroup[];
  ungroupedSample: LogSummarySample[];
}

export interface LogSummaryParams {
  groupBy: string;
  fields?: string;
  flatten?: string;
  groups?: string[];
  level?: string;
  pattern?: string;
  stream?: string;
  since?: string;
  until?: string;
  maxGroups?: number;
  maxErrorsPerGroup?: number;
  includeRuntime?: boolean;
}

export const fetchLogSummary = (params: LogSummaryParams, signal?: AbortSignal) =>
  admin<LogSummary>(`/logs/summary${qs({ ...params })}`, { signal, fallback: "Failed to summarise logs" });

export const pruneOldLogs = (retentionMinutes: number, signal?: AbortSignal) =>
  admin<void>(`/logs/prune?retention=${retentionMinutes}`, { method: "POST", signal, void: true, fallback: "Failed to prune logs" });

export const clearLogGroup = (groupName: string, signal?: AbortSignal) =>
  admin<void>(`/logs/events/${enc(groupName)}`, { method: "DELETE", signal, void: true, fallback: "Failed to clear logs" });

export async function fetchTraceForLog(
  params: { signal?: AbortSignal } & ({ traceId: string } | { functionName: string; timestamp: string }),
): Promise<T.RequestTrace | null> {
  const query = "traceId" in params ? qs({ traceId: params.traceId }) : qs({ function: params.functionName, ts: params.timestamp });
  const response = await fetch(endpoint(`/_tarn/admin/traces/for-log${query}`), {
    headers: { Accept: "application/json", ...accountHeaders() },
    signal: params.signal,
  });
  return response.ok ? ((await response.json()) as T.RequestTrace) : null;
}

export interface PutEventBridgeRuleInput {
  name: string;
  scheduleExpression: string;
  eventPattern?: string;
  state?: "ENABLED" | "DISABLED";
  description?: string;
}

export interface EventBridgeTargetInput {
  id: string;
  arn: string;
  input?: string;
  inputPath?: string;
  inputTransformer?: { inputPathsMap?: Record<string, string>; inputTemplate: string };
}

export interface EventBridgeBatchFailedEntry {
  targetId?: string;
  errorCode?: string;
  errorMessage?: string;
}

export interface EventBridgeBatchResult {
  failedEntryCount: number;
  failedEntries: EventBridgeBatchFailedEntry[];
}

type RawBatchResult = {
  FailedEntryCount?: number;
  FailedEntries?: Array<{ TargetId?: string; ErrorCode?: string; ErrorMessage?: string }>;
};

const toBatchResult = (payload: RawBatchResult): EventBridgeBatchResult => ({
  failedEntryCount: payload.FailedEntryCount ?? 0,
  failedEntries: payload.FailedEntries?.map((e) => ({ targetId: e.TargetId, errorCode: e.ErrorCode, errorMessage: e.ErrorMessage })) ?? [],
});

async function eventBridgeCall<R = unknown>(action: string, body: unknown): Promise<R> {
  const headers = { "Content-Type": "application/x-amz-json-1.1", "X-Amz-Target": `AWSEvents.${action}`, Accept: "application/json", ...accountHeaders() };
  const payload = JSON.stringify(body ?? {});
  const urls = [...new Set([endpoint("/_tarn/events"), ...(awsProtocolBase ? [`${awsProtocolBase}/_tarn/events`, `${awsProtocolBase}/`] : [])])];

  let response: Response | null = null;
  for (let i = 0; i < urls.length; i++) {
    response = await fetch(urls[i], { method: "POST", headers, body: payload });
    if (response.status !== 405 || i === urls.length - 1) break;
  }
  if (!response) throw new Error(`AWSEvents.${action} failed: no response`);
  if (!response.ok) {
    const fallback = `AWSEvents.${action} failed: HTTP ${response.status}`;
    let msg = fallback;
    try {
      const err = (await response.json()) as { __type?: string; message?: string; error?: string };
      const code = err.__type?.trim() ?? "";
      const bodyMsg = err.message?.trim() || err.error?.trim() || fallback;
      msg = code ? `${code}: ${bodyMsg}` : bodyMsg;
    } catch {}
    throw new Error(msg);
  }
  return (await response.json()) as R;
}

export async function putEventBridgeRule(input: PutEventBridgeRuleInput): Promise<{ ruleArn: string }> {
  const payload = await eventBridgeCall<{ RuleArn?: string }>("PutRule", {
    Name: input.name,
    ScheduleExpression: input.scheduleExpression,
    EventPattern: input.eventPattern,
    State: input.state,
    Description: input.description ?? "",
    EventBusName: "default",
  });
  return { ruleArn: payload.RuleArn ?? "" };
}

export const deleteEventBridgeRule = async (Name: string): Promise<void> => {
  await eventBridgeCall("DeleteRule", { Name, EventBusName: "default" });
};
export const enableEventBridgeRule = async (Name: string): Promise<void> => {
  await eventBridgeCall("EnableRule", { Name, EventBusName: "default" });
};
export const disableEventBridgeRule = async (Name: string): Promise<void> => {
  await eventBridgeCall("DisableRule", { Name, EventBusName: "default" });
};

export const putEventBridgeTargets = async (ruleName: string, targets: EventBridgeTargetInput[]): Promise<EventBridgeBatchResult> =>
  toBatchResult(
    await eventBridgeCall<RawBatchResult>("PutTargets", {
      Rule: ruleName,
      EventBusName: "default",
      Targets: targets.map((t) => ({
        Id: t.id,
        Arn: t.arn,
        Input: t.input,
        InputPath: t.inputPath,
        InputTransformer: t.inputTransformer ? { InputPathsMap: t.inputTransformer.inputPathsMap, InputTemplate: t.inputTransformer.inputTemplate } : undefined,
      })),
    }),
  );

export const removeEventBridgeTargets = async (ruleName: string, ids: string[]): Promise<EventBridgeBatchResult> =>
  toBatchResult(await eventBridgeCall<RawBatchResult>("RemoveTargets", { Rule: ruleName, EventBusName: "default", Ids: ids }));

export const fireEventBridgeRule = (ruleName: string) => admin<T.EventBridgeFireResult>("/eventbridge/fire", { method: "POST", body: { ruleName } });

export const runEventBridgeRace = (ruleName: string, runs: number, concurrency: number) =>
  admin<T.EventBridgeRaceResult>("/eventbridge/race", { method: "POST", body: { ruleName, runs, concurrency } });

export const startEventBridgePipe = (name: string) =>
  req<void>(`/v1/pipes/${enc(name)}/start`, { method: "POST", void: true });
export const stopEventBridgePipe = (name: string) =>
  req<void>(`/v1/pipes/${enc(name)}/stop`, { method: "POST", void: true });
export const deleteEventBridgePipe = (name: string) =>
  req<void>(`/v1/pipes/${enc(name)}`, { method: "DELETE", void: true });

export interface SetDisruptorInput {
  queue?: string;
  queues?: string[];
  enabled: boolean;
  failureRate: number;
  code?: string;
}

export async function fetchDisruptorRules(signal?: AbortSignal): Promise<T.DisruptorRule[]> {
  const payload = await admin<{ rules?: T.DisruptorRule[] }>("/sqs/disruptor", { signal });
  return Array.isArray(payload?.rules) ? payload.rules : [];
}

export async function setDisruptorRules(body: SetDisruptorInput): Promise<T.DisruptorRule[]> {
  const payload = await admin<{ rules?: T.DisruptorRule[] }>("/sqs/disruptor", { method: "PUT", body });
  return Array.isArray(payload?.rules) ? payload.rules : [];
}

export function clearDisruptorRules(queues?: string[]): Promise<void> {
  if (!queues?.length) return admin<void>("/sqs/disruptor?all=true", { method: "DELETE", void: true });
  if (queues.length === 1) return admin<void>(`/sqs/disruptor?queue=${enc(queues[0])}`, { method: "DELETE", void: true });
  return admin<void>("/sqs/disruptor", { method: "DELETE", body: { queues }, void: true });
}

export interface ECSContainerOverrideInput {
  name: string;
  command?: string[];
  environment?: { name: string; value: string }[];
}

export interface RunECSTaskInput {
  cluster?: string;
  taskDefinition: string;
  count?: number;
  launchType?: string;
  overrides?: { containerOverrides: ECSContainerOverrideInput[] };
}

export type ECSEnvTarget = { task: string } | { taskDefinition: string };

export const describeECSTaskDefinition = (family: string, signal?: AbortSignal) =>
  admin<T.ECSTaskDefinitionDetail>(`/ecs/task-definitions/${enc(family)}`, { signal });

export const fetchECSEnvironment = (target: ECSEnvTarget, signal?: AbortSignal) =>
  admin<T.ECSEnvironmentView>(`/ecs/environment${qs(target)}`, { signal });

export async function revealECSSecrets(target: ECSEnvTarget, container: string, signal?: AbortSignal): Promise<T.ECSSecretReveal> {
  const payload = await admin<T.ECSSecretReveal>(`/ecs/environment/reveal${qs({ ...target, container })}`, { method: "POST", signal });
  return { container: payload.container ?? container, values: payload.values ?? {}, errors: payload.errors ?? {} };
}

export const stopECSTask = (body: { cluster?: string; task: string; reason?: string }) =>
  admin<void>("/ecs/stop-task", { method: "POST", body, void: true });

export async function runECSTask(body: RunECSTaskInput): Promise<T.ECSRunTaskResult> {
  const payload = await admin<T.ECSRunTaskResult>("/ecs/run-task", { method: "POST", body });
  return { tasks: payload.tasks ?? [], failures: payload.failures ?? [] };
}

export async function fetchUserServices({ signal, accountId = _activeAccountId }: { signal?: AbortSignal; accountId?: string } = {}): Promise<T.UserService[]> {
  const payload = await admin<{ services?: T.UserService[] }>("/infrastructure/services", { signal, account: accountId });
  return Array.isArray(payload?.services) ? payload.services : [];
}

export async function saveUserServices({ services, accountId = _activeAccountId }: { services: T.UserService[]; accountId?: string }): Promise<T.UserService[]> {
  const payload = await admin<{ services?: T.UserService[] }>("/infrastructure/services", { method: "PUT", body: { services }, account: accountId });
  return Array.isArray(payload?.services) ? payload.services : [];
}

// ── Cognito ──────────────────────────────────────────────────────
const pool = (id: string) => `/cognito/pools/${enc(id)}`;
export const fetchCognitoPool = (poolId: string, signal?: AbortSignal) =>
  admin<T.CognitoPoolDetail>(pool(poolId), { signal, fallback: "Failed to load user pool" });
export const fetchCognitoClientSecret = (poolId: string, clientId: string) =>
  admin<{ clientSecret: string }>(`${pool(poolId)}/clients/${enc(clientId)}/secret`, { fallback: "Failed to load client secret" });
export const cognitoUserAction = (poolId: string, username: string, action: T.CognitoUserAction, body?: { password: string; permanent: boolean }) =>
  admin<{ ok: boolean }>(`${pool(poolId)}/users/${enc(username)}/${action}`, { method: "POST", body, fallback: "User action failed" });
export const mintCognitoTokens = (poolId: string, clientId: string, username: string) =>
  admin<T.CognitoTokens>(`${pool(poolId)}/tokens`, { method: "POST", body: { clientId, username }, fallback: "Failed to mint tokens" });
export const decodeCognitoToken = (token: string) =>
  admin<T.CognitoDecodedToken>("/cognito/decode", { method: "POST", body: { token }, fallback: "Failed to decode token" });

// ── DynamoDB ─────────────────────────────────────────────────────
const ddb = (table: string, tail = "") => `/dynamodb/tables/${enc(table)}${tail}`;
export const fetchDynamoTableDetail = (tableName: string, signal?: AbortSignal) =>
  admin<T.DynamoTableDetailResponse>(ddb(tableName), { signal, fallback: "Failed to load table detail" });
export const scanDynamoTable = (tableName: string, body: T.DynamoReadRequest = {}, signal?: AbortSignal) =>
  admin<T.DynamoReadResponse>(ddb(tableName, "/scan"), { method: "POST", body, signal, fallback: "DynamoDB scan failed" });
export const queryDynamoTable = (tableName: string, body: T.DynamoReadRequest, signal?: AbortSignal) =>
  admin<T.DynamoReadResponse>(ddb(tableName, "/query"), { method: "POST", body, signal, fallback: "DynamoDB query failed" });
export const getDynamoItem = (tableName: string, key: T.DynamoItem, signal?: AbortSignal) =>
  admin<{ found: boolean; item: T.DynamoItem | null }>(ddb(tableName, "/items/get"), { method: "POST", body: { key }, signal, fallback: "Failed to get item" });
export const putDynamoItem = (
  tableName: string,
  body: { item: T.DynamoItem; conditionExpression?: string; expressionAttributeNames?: Record<string, string>; expressionAttributeValues?: T.DynamoItem },
) => admin<{ ok: boolean; attributes?: T.DynamoItem }>(ddb(tableName, "/items"), { method: "PUT", body, fallback: "Failed to put item" });
export const updateDynamoItem = (
  tableName: string,
  body: {
    key: T.DynamoItem;
    updateExpression: string;
    conditionExpression?: string;
    expressionAttributeNames?: Record<string, string>;
    expressionAttributeValues?: T.DynamoItem;
    returnValues?: string;
  },
) => admin<{ ok: boolean; attributes?: T.DynamoItem }>(ddb(tableName, "/items"), { method: "PATCH", body, fallback: "Failed to update item" });
export const deleteDynamoItem = (tableName: string, key: T.DynamoItem, conditionExpression?: string) =>
  admin<{ ok: boolean; attributes?: T.DynamoItem }>(ddb(tableName, "/items/delete"), { method: "POST", body: { key, conditionExpression }, fallback: "Failed to delete item" });
export const fetchDynamoStreamRecords = (
  tableName: string,
  params: { iteratorType?: "TRIM_HORIZON" | "LATEST" | "AT_SEQUENCE_NUMBER" | "AFTER_SEQUENCE_NUMBER"; sequenceNumber?: string; shardId?: string; shardIterator?: string; limit?: number } = {},
  signal?: AbortSignal,
) => admin<T.DynamoStreamRecordsResponse>(ddb(tableName, `/stream/records${qs({ ...params })}`), { signal, fallback: "Failed to load stream records" });

// ── Redis ────────────────────────────────────────────────────────
const redisTarget = (id: string, tail = "") => `/redis/targets/${enc(id)}${tail}`;
export const saveRedisViewerSettings = (enabled: boolean) =>
  admin<{ enabled: boolean }>("/redis/settings", { method: "PUT", body: { enabled }, fallback: "Failed to update Redis viewer setting" });
export function fetchRedisTargetDetail(targetId: string, auth: T.RedisAuthOptions = {}, signal?: AbortSignal): Promise<T.RedisTargetDetailResponse> {
  const headers: Record<string, string> = {};
  if (auth.username) headers["X-Tarn-Redis-Username"] = auth.username;
  if (auth.password) headers["X-Tarn-Redis-Password"] = auth.password;
  return admin<T.RedisTargetDetailResponse>(
    redisTarget(targetId, qs({ db: auth.db && auth.db > 0 ? auth.db : undefined, tls: auth.tls ? "true" : undefined })),
    { headers, signal, fallback: "Failed to load Redis target" },
  );
}
export const scanRedisKeys = (targetId: string, body: T.RedisScanRequest, signal?: AbortSignal) =>
  admin<T.RedisScanResponse>(redisTarget(targetId, "/scan"), { method: "POST", body, signal, fallback: "Redis scan failed" });
export const getRedisKey = (
  targetId: string,
  body: T.RedisAuthOptions & { key: string; limit?: number; cursor?: string; offset?: number; match?: string },
  signal?: AbortSignal,
) => admin<T.RedisKeyDetail>(redisTarget(targetId, "/keys/get"), { method: "POST", body, signal, fallback: "Failed to inspect key" });
export const mutateRedisKey = (targetId: string, body: T.RedisMutateKeyRequest) =>
  admin<{ ok: boolean; key: string; action: string }>(redisTarget(targetId, "/keys/mutate"), { method: "POST", body, fallback: "Failed to mutate key" });
export const setRedisKey = (targetId: string, body: T.RedisSetKeyRequest) =>
  admin<{ ok: boolean; key: string }>(redisTarget(targetId, "/keys"), { method: "PUT", body, fallback: "Failed to save key" });
export const deleteRedisKeys = (targetId: string, body: T.RedisAuthOptions & { keys: string[] }) =>
  admin<{ ok: boolean; deleted: number }>(redisTarget(targetId, "/keys/delete"), { method: "POST", body, fallback: "Failed to delete key" });
export const execRedisCommand = (targetId: string, body: T.RedisAuthOptions & { command: string }, signal?: AbortSignal) =>
  admin<T.RedisCommandResult>(redisTarget(targetId, "/command"), { method: "POST", body, signal, fallback: "Redis command failed" });
