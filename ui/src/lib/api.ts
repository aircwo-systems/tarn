import type {
  UserService,
  DisruptorRule,
  ECSTaskDefinitionDetail,
  ECSEnvironmentView,
  ECSSecretReveal,
  ECSRunTaskResult,
  EventBridgeFireResult,
  EventBridgeRaceResult,
  OverviewResponse,
  QueueMessagesResponse,
  QueueMessageSummary,
  SecretValueResult,
  FunctionEnvironmentResult,
  LogGroupSummary,
  LogEventsResponse,
  LogEvent,
  RequestTrace,
  InvokeFunctionInput,
  InvokeFunctionResult,
  SendQueueMessageInput,
  SendQueueMessageResult,
  RedriveQueueResult,
  CognitoPoolDetail,
  CognitoUserAction,
  CognitoTokens,
  CognitoDecodedToken,
  DynamoTableDetailResponse,
  DynamoReadRequest,
  DynamoReadResponse,
  DynamoItem,
  DynamoStreamRecordsResponse,
  RedisAuthOptions,
  RedisTargetDetailResponse,
  RedisScanRequest,
  RedisScanResponse,
  RedisKeyDetail,
  RedisSetKeyRequest,
  RedisMutateKeyRequest,
  RedisCommandResult,
} from "#lib/types";

let _activeAccountId = "000000000000";

export function setApiAccount(id: string) {
  _activeAccountId = id;
}

function accountHeaders(accountId = _activeAccountId): Record<string, string> {
  if (accountId === "000000000000") return {};
  return {
    Authorization: `AWS4-HMAC-SHA256 Credential=${accountId}/20000101/us-east-1/tarn/aws4_request, SignedHeaders=host, Signature=0`,
  };
}

const configuredBase = normalizeBase(
  typeof import.meta !== "undefined" && import.meta.env?.VITE_TARN_API_BASE
    ? String(import.meta.env.VITE_TARN_API_BASE)
    : "",
);
const awsProtocolBase = normalizeAWSProtocolBase(configuredBase);

function endpoint(path: string): string {
  return `${configuredBase}${path}`;
}

/** Instance APIs use their own owner session, independently of emulated accounts. */
export function fetchInstanceResource(path: string, init: RequestInit = {}): Promise<Response> {
  return fetch(endpoint(path), { ...init, credentials: "same-origin" });
}

/** Fetch a backend resource using the configured base and the currently selected account. */
export function fetchAccountResource(path: string, init: RequestInit = {}): Promise<Response> {
  const headers = new Headers(init.headers);
  for (const [name, value] of Object.entries(accountHeaders())) headers.set(name, value);
  return fetch(endpoint(path), { ...init, headers });
}

function awsEndpoint(path: string): string {
  return `${awsProtocolBase}${path}`;
}

/** Thrown when the selected account has been archived on the server. */
export class AccountArchivedError extends Error {
  constructor() {
    super("This account is archived. Restore it from Settings to use it again.");
    this.name = "AccountArchivedError";
  }
}

/** An account as the server tracks it. */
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
  const response = await fetch(endpoint("/_tarn/admin/accounts"), {
    method: "GET",
    headers: { Accept: "application/json" },
    signal,
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `Failed to load accounts: HTTP ${response.status}`));
  }
  const body = (await response.json()) as { accounts?: ServerAccount[] };
  return Array.isArray(body.accounts) ? body.accounts : [];
}

/** An MCP server (`tarn mcp`) currently heartbeating into this instance. */
export interface MCPSession {
  id: string;
  clientName?: string;
  clientVersion?: string;
  serverVersion?: string;
  pid?: number;
  connectedAt: string;
  lastSeenAt: string;
}

/** Instance-wide client links: the local secrets proxy and MCP servers. */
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
  const response = await fetch(endpoint("/_tarn/admin/connections"), {
    method: "GET",
    headers: { Accept: "application/json" },
    signal,
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `Failed to load connections: HTTP ${response.status}`));
  }
  const body = (await response.json()) as TarnConnections;
  return { ...body, mcp: { sessions: Array.isArray(body.mcp?.sessions) ? body.mcp.sessions : [] } };
}

/** Archives, restores or deletes an account, returning the updated list. */
export async function changeAccount(id: string, action: "archive" | "restore" | "delete"): Promise<ServerAccount[]> {
  const base = `/_tarn/admin/accounts/${encodeURIComponent(id)}`;
  const response = await fetch(endpoint(action === "delete" ? base : `${base}/${action}`), {
    method: action === "delete" ? "DELETE" : "POST",
    headers: { Accept: "application/json" },
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `Failed to ${action} account: HTTP ${response.status}`));
  }
  const body = (await response.json()) as { accounts?: ServerAccount[] };
  return Array.isArray(body.accounts) ? body.accounts : [];
}

// The overview answers 304 when nothing has changed since the last poll, keyed
// on an ETag the server hashes from the response body. The last response is
// kept per account so a 304 can be answered from it, and so a poll that
// returns nothing new costs no body and no recomputation server-side.
let lastOverview: { key: string; etag: string; data: OverviewResponse } | null = null;

export async function fetchOverview(signal?: AbortSignal): Promise<OverviewResponse> {
  const overviewPath = "/_tarn/admin/overview";
  const healthPath = "/_tarn/health";
  const overviewURL = endpoint(overviewPath);
  const accountKey = overviewURL + "|" + _activeAccountId;
  const conditional =
    lastOverview && lastOverview.key === accountKey ? lastOverview : null;
  const response = await fetch(overviewURL, {
    method: "GET",
    headers: {
      Accept: "application/json",
      ...(conditional ? { "If-None-Match": conditional.etag } : {}),
      ...accountHeaders(),
    },
    signal,
  });

  if (response.status === 404) {
    const healthURL = endpoint(healthPath);
    const health = await fetch(healthURL, {
      method: "GET",
      headers: {
        Accept: "application/json",
        ...accountHeaders(),
      },
      signal,
    }).catch(() => null);

    if (health?.ok) {
      throw new Error(
        "Connected to Tarn, but this instance does not expose /_tarn/admin/overview yet. Rebuild and restart Tarn from the latest code.",
      );
    }
  }

  if (response.headers.get("x-amzn-ErrorType") === "AccountArchived") {
    throw new AccountArchivedError();
  }
  // Checked before !response.ok, because a 304 is not an "ok" response.
  if (response.status === 304 && conditional) {
    // Nothing changed. The body is the one already held, so there is nothing to
    // re-hydrate and nothing to replace.
    return conditional.data;
  }
  if (!response.ok) {
    let message = `HTTP ${response.status}`;
    try {
      const body = (await response.json()) as { error?: string };
      if (body?.error) {
        message = body.error;
      }
    } catch {
      // Ignore non-JSON error bodies.
    }
    throw new Error(message);
  }

  const overview = (await response.json()) as OverviewResponse;
  const etag = response.headers.get("ETag");
  lastOverview = etag ? { key: accountKey, etag, data: overview } : null;
  await hydrateQueueMessages(overview, signal);
  return overview;
}

export async function fetchQueueMessages(
  queueName: string,
  signal?: AbortSignal,
): Promise<QueueMessageSummary[]> {
  const messagesPath = `/_tarn/admin/queues/${encodeURIComponent(queueName)}/messages?limit=20`;
  const response = await fetch(endpoint(messagesPath), {
    method: "GET",
    headers: {
      Accept: "application/json",
      ...accountHeaders(),
    },
    signal,
  });

  if (!response.ok) {
    throw new Error(`Failed to load queue messages: HTTP ${response.status}`);
  }

  const payload = (await response.json()) as QueueMessagesResponse;
  if (!Array.isArray(payload?.messages)) {
    return [];
  }
  return payload.messages;
}

export async function fetchSecretValue(
  secretName: string,
  signal?: AbortSignal,
): Promise<SecretValueResult> {
  const secretPath = `/_tarn/admin/secrets/${encodeURIComponent(secretName)}/value`;
  const response = await fetch(endpoint(secretPath), {
    method: "GET",
    headers: {
      Accept: "application/json",
      ...accountHeaders(),
    },
    signal,
  });

  if (!response.ok) {
    let message = `Failed to load secret value: HTTP ${response.status}`;
    try {
      const body = (await response.json()) as { error?: string };
      if (body?.error) {
        message = body.error;
      }
    } catch {
      // Ignore non-JSON error bodies.
    }
    throw new Error(message);
  }

  const payload = (await response.json()) as SecretValueResult;
  return {
    name: payload.name ?? secretName,
    value: payload.value ?? "",
    valueType: payload.valueType ?? "string",
  };
}

export async function fetchFunctionEnvironment(
  functionName: string,
  signal?: AbortSignal,
): Promise<FunctionEnvironmentResult> {
  const path = `/_tarn/admin/functions/${encodeURIComponent(functionName)}/environment`;
  const response = await fetch(endpoint(path), {
    method: "GET",
    headers: {
      Accept: "application/json",
      ...accountHeaders(),
    },
    signal,
  });
  if (!response.ok) {
    throw new Error(`Failed to load function environment: HTTP ${response.status}`);
  }
  return (await response.json()) as FunctionEnvironmentResult;
}

export async function invokeFunction(
  functionName: string,
  input: InvokeFunctionInput,
  signal?: AbortSignal,
): Promise<InvokeFunctionResult> {
  const path = `/_tarn/admin/functions/${encodeURIComponent(functionName)}/invoke`;
  const response = await fetch(endpoint(path), {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      Accept: "application/json",
      ...accountHeaders(),
    },
    body: JSON.stringify(input),
    signal,
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `Failed to invoke function: HTTP ${response.status}`));
  }
  return (await response.json()) as InvokeFunctionResult;
}

export async function sendQueueMessage(
  queueName: string,
  input: SendQueueMessageInput,
  signal?: AbortSignal,
): Promise<SendQueueMessageResult> {
  const path = `/_tarn/admin/queues/${encodeURIComponent(queueName)}/send`;
  const response = await fetch(endpoint(path), {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      Accept: "application/json",
      ...accountHeaders(),
    },
    body: JSON.stringify(input),
    signal,
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `Failed to send queue message: HTTP ${response.status}`));
  }
  return (await response.json()) as SendQueueMessageResult;
}

export async function purgeQueue(
  queueName: string,
  signal?: AbortSignal,
): Promise<void> {
  const path = `/_tarn/admin/queues/${encodeURIComponent(queueName)}/purge`;
  const response = await fetch(endpoint(path), {
    method: "POST",
    headers: {
      Accept: "application/json",
      ...accountHeaders(),
    },
    signal,
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `Failed to purge queue: HTTP ${response.status}`));
  }
}

export async function deleteQueueMessage(
  queueName: string,
  messageId: string,
  signal?: AbortSignal,
): Promise<void> {
  const path = `/_tarn/admin/queues/${encodeURIComponent(queueName)}/messages/${encodeURIComponent(messageId)}`;
  const response = await fetch(endpoint(path), {
    method: "DELETE",
    headers: {
      Accept: "application/json",
      ...accountHeaders(),
    },
    signal,
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `Failed to delete queue message: HTTP ${response.status}`));
  }
}

export async function redriveQueueMessages(
  queueName: string,
  targetQueue?: string,
  maxMessages?: number,
  signal?: AbortSignal,
): Promise<RedriveQueueResult> {
  const path = `/_tarn/admin/queues/${encodeURIComponent(queueName)}/redrive`;
  const response = await fetch(endpoint(path), {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      Accept: "application/json",
      ...accountHeaders(),
    },
    body: JSON.stringify({ targetQueue, maxMessages }),
    signal,
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `Failed to redrive messages: HTTP ${response.status}`));
  }
  return (await response.json()) as RedriveQueueResult;
}

export async function fetchOpenAPI(apiId: string, signal?: AbortSignal): Promise<unknown> {
  const response = await fetch(endpoint(`/_tarn/admin/openapi/${encodeURIComponent(apiId)}`), {
    method: "GET",
    headers: { Accept: "application/json", ...accountHeaders() },
    signal,
  });
  if (!response.ok) {
    throw new Error(`Failed to load OpenAPI spec: HTTP ${response.status}`);
  }
  return response.json();
}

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

export async function tryOperation(
  apiId: string,
  request: TryOperationRequest,
  signal?: AbortSignal,
): Promise<TryOperationResponse> {
  const response = await fetch(endpoint(`/_tarn/admin/openapi/${encodeURIComponent(apiId)}/try`), {
    method: "POST",
    headers: { Accept: "application/json", "Content-Type": "application/json", ...accountHeaders() },
    body: JSON.stringify(request),
    signal,
  });
  const data = await response.json().catch(() => ({}));
  if (!response.ok) {
    throw new Error(data.error ?? `Request failed: HTTP ${response.status}`);
  }
  return data as TryOperationResponse;
}

export async function fetchLogGroups(signal?: AbortSignal): Promise<LogGroupSummary[]> {
  const response = await fetch(endpoint("/_tarn/admin/logs/groups"), {
    method: "GET",
    headers: { Accept: "application/json", ...accountHeaders() },
    signal,
  });
  if (!response.ok) {
    throw new Error(`Failed to load log groups: HTTP ${response.status}`);
  }
  const data = await response.json();
  return Array.isArray(data) ? data : [];
}

export interface FetchLogEventsParams {
  limit?: number;
  offset?: number; // Deprecated
  level?: string;
  pattern?: string;
  stream?: string;
  cursor?: string;
  order?: "asc" | "desc";
  groups?: string[];
}

export async function fetchLogEvents(
  groupName: string,
  params: FetchLogEventsParams = {},
  signal?: AbortSignal,
): Promise<LogEventsResponse> {
  const query = new URLSearchParams();
  if (params.limit) query.set("limit", String(params.limit));
  if (params.offset) query.set("offset", String(params.offset)); // Deprecated
  if (params.level) query.set("level", params.level);
  if (params.pattern) query.set("pattern", params.pattern);
  if (params.stream) query.set("stream", params.stream);
  if (params.cursor) query.set("cursor", params.cursor);
  if (params.order) query.set("order", params.order);

  const qs = query.toString();
  const url = endpoint(
    `/_tarn/admin/logs/events/${encodeURIComponent(groupName)}${qs ? "?" + qs : ""}`,
  );
  const response = await fetch(url, {
    method: "GET",
    headers: { Accept: "application/json", ...accountHeaders() },
    signal,
  });
  if (!response.ok) {
    throw new Error(`Failed to load log events: HTTP ${response.status}`);
  }
  return (await response.json()) as LogEventsResponse;
}

export async function fetchAllLogEvents(
  params: FetchLogEventsParams = {},
  signal?: AbortSignal,
): Promise<LogEventsResponse> {
  const query = new URLSearchParams();
  if (params.limit) query.set("limit", String(params.limit));
  if (params.level) query.set("level", params.level);
  if (params.pattern) query.set("pattern", params.pattern);
  if (params.stream) query.set("stream", params.stream);
  if (params.cursor) query.set("cursor", params.cursor);
  if (params.order) query.set("order", params.order);
  if (params.groups && params.groups.length > 0) query.set("groups", params.groups.join(","));

  const qs = query.toString();
  const url = endpoint(`/_tarn/admin/logs/events-all${qs ? "?" + qs : ""}`);
  const response = await fetch(url, {
    method: "GET",
    headers: { Accept: "application/json", ...accountHeaders() },
    signal,
  });
  if (!response.ok) {
    throw new Error(`Failed to load log events: HTTP ${response.status}`);
  }
  return (await response.json()) as LogEventsResponse;
}

export interface LogGroupScanResult {
  groupName: string;
  matchCount: number;
  totalEvents: number;
  lastMatch?: string;
  sampleEvents: LogEvent[];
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

export async function scanLogs(
  params: ScanLogsParams,
  signal?: AbortSignal,
): Promise<LogScanResult> {
  const query = new URLSearchParams();
  if (params.pattern) query.set("pattern", params.pattern);
  if (params.level) query.set("level", params.level);
  if (params.samples !== undefined) query.set("samples", String(params.samples));
  if (params.startTime) query.set("startTime", params.startTime);
  if (params.endTime) query.set("endTime", params.endTime);
  if (params.groups && params.groups.length > 0) query.set("groups", params.groups.join(","));

  const qs = query.toString();
  const url = endpoint(`/_tarn/admin/logs/scan${qs ? "?" + qs : ""}`);
  const response = await fetch(url, {
    method: "GET",
    headers: { Accept: "application/json", ...accountHeaders() },
    signal,
  });
  if (!response.ok) {
    throw new Error(`Failed to scan logs: HTTP ${response.status}`);
  }
  return (await response.json()) as LogScanResult;
}

/** A sample event from a log summary: the projected fields plus timestamp. */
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

export async function fetchLogSummary(params: LogSummaryParams, signal?: AbortSignal): Promise<LogSummary> {
  const query = new URLSearchParams({ groupBy: params.groupBy });
  if (params.fields) query.set("fields", params.fields);
  if (params.flatten) query.set("flatten", params.flatten);
  if (params.groups && params.groups.length > 0) query.set("groups", params.groups.join(","));
  if (params.level) query.set("level", params.level);
  if (params.pattern) query.set("pattern", params.pattern);
  if (params.stream) query.set("stream", params.stream);
  if (params.since) query.set("since", params.since);
  if (params.until) query.set("until", params.until);
  if (params.maxGroups) query.set("maxGroups", String(params.maxGroups));
  if (params.maxErrorsPerGroup) query.set("maxErrorsPerGroup", String(params.maxErrorsPerGroup));
  if (params.includeRuntime) query.set("includeRuntime", "true");

  const response = await fetch(endpoint(`/_tarn/admin/logs/summary?${query}`), {
    method: "GET",
    headers: { Accept: "application/json", ...accountHeaders() },
    signal,
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `Failed to summarise logs: HTTP ${response.status}`));
  }
  return (await response.json()) as LogSummary;
}

export async function pruneOldLogs(retentionMinutes: number, signal?: AbortSignal): Promise<void> {
  const url = endpoint(`/_tarn/admin/logs/prune?retention=${retentionMinutes}`);
  const response = await fetch(url, {
    method: "POST",
    headers: { Accept: "application/json", ...accountHeaders() },
    signal,
  });
  if (!response.ok) {
    throw new Error(`Failed to prune logs: HTTP ${response.status}`);
  }
}

export async function clearLogGroup(groupName: string, signal?: AbortSignal): Promise<void> {
  const url = endpoint(`/_tarn/admin/logs/events/${encodeURIComponent(groupName)}`);
  const response = await fetch(url, {
    method: "DELETE",
    headers: { Accept: "application/json", ...accountHeaders() },
    signal,
  });
  if (!response.ok) {
    throw new Error(`Failed to clear logs: HTTP ${response.status}`);
  }
}

export async function fetchTraceForLog(
  params: { signal?: AbortSignal } & (
    | { traceId: string }
    | { functionName: string; timestamp: string }
  ),
): Promise<RequestTrace | null> {
  const qs = "traceId" in params
    ? new URLSearchParams({ traceId: params.traceId })
    : new URLSearchParams({ function: params.functionName, ts: params.timestamp });
  const response = await fetch(endpoint(`/_tarn/admin/traces/for-log?${qs}`), {
    headers: { Accept: "application/json", ...accountHeaders() },
    signal: params.signal,
  });
  if (!response.ok) return null;
  return response.json();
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
  inputTransformer?: {
    inputPathsMap?: Record<string, string>;
    inputTemplate: string;
  };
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

export async function putEventBridgeRule(
  input: PutEventBridgeRuleInput,
): Promise<{ ruleArn: string }> {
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

export async function deleteEventBridgeRule(ruleName: string): Promise<void> {
  await eventBridgeCall("DeleteRule", {
    Name: ruleName,
    EventBusName: "default",
  });
}

export async function enableEventBridgeRule(ruleName: string): Promise<void> {
  await eventBridgeCall("EnableRule", {
    Name: ruleName,
    EventBusName: "default",
  });
}

export async function disableEventBridgeRule(ruleName: string): Promise<void> {
  await eventBridgeCall("DisableRule", {
    Name: ruleName,
    EventBusName: "default",
  });
}

export async function putEventBridgeTargets(
  ruleName: string,
  targets: EventBridgeTargetInput[],
): Promise<EventBridgeBatchResult> {
  const payload = await eventBridgeCall<{
    FailedEntryCount?: number;
    FailedEntries?: Array<{
      TargetId?: string;
      ErrorCode?: string;
      ErrorMessage?: string;
    }>;
  }>("PutTargets", {
    Rule: ruleName,
    EventBusName: "default",
    Targets: targets.map((target) => ({
      Id: target.id,
      Arn: target.arn,
      Input: target.input,
      InputPath: target.inputPath,
      InputTransformer: target.inputTransformer
        ? {
            InputPathsMap: target.inputTransformer.inputPathsMap,
            InputTemplate: target.inputTransformer.inputTemplate,
          }
        : undefined,
    })),
  });
  return {
    failedEntryCount: payload.FailedEntryCount ?? 0,
    failedEntries:
      payload.FailedEntries?.map((entry) => ({
        targetId: entry.TargetId,
        errorCode: entry.ErrorCode,
        errorMessage: entry.ErrorMessage,
      })) ?? [],
  };
}

export async function removeEventBridgeTargets(
  ruleName: string,
  ids: string[],
): Promise<EventBridgeBatchResult> {
  const payload = await eventBridgeCall<{
    FailedEntryCount?: number;
    FailedEntries?: Array<{
      TargetId?: string;
      ErrorCode?: string;
      ErrorMessage?: string;
    }>;
  }>("RemoveTargets", {
    Rule: ruleName,
    EventBusName: "default",
    Ids: ids,
  });

  return {
    failedEntryCount: payload.FailedEntryCount ?? 0,
    failedEntries:
      payload.FailedEntries?.map((entry) => ({
        targetId: entry.TargetId,
        errorCode: entry.ErrorCode,
        errorMessage: entry.ErrorMessage,
      })) ?? [],
  };
}

export async function fireEventBridgeRule(ruleName: string): Promise<EventBridgeFireResult> {
  const response = await fetch(endpoint("/_tarn/admin/eventbridge/fire"), {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      Accept: "application/json",
      ...accountHeaders(),
    },
    body: JSON.stringify({ ruleName }),
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `HTTP ${response.status}`));
  }
  return (await response.json()) as EventBridgeFireResult;
}

export async function runEventBridgeRace(
  ruleName: string,
  runs: number,
  concurrency: number,
): Promise<EventBridgeRaceResult> {
  const response = await fetch(endpoint("/_tarn/admin/eventbridge/race"), {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      Accept: "application/json",
      ...accountHeaders(),
    },
    body: JSON.stringify({ ruleName, runs, concurrency }),
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `HTTP ${response.status}`));
  }
  return (await response.json()) as EventBridgeRaceResult;
}

export async function fetchDisruptorRules(signal?: AbortSignal): Promise<DisruptorRule[]> {
  const response = await fetch(endpoint("/_tarn/admin/sqs/disruptor"), {
    method: "GET",
    headers: { Accept: "application/json", ...accountHeaders() },
    signal,
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `HTTP ${response.status}`));
  }
  const payload = (await response.json()) as { rules?: DisruptorRule[] };
  return Array.isArray(payload?.rules) ? payload.rules : [];
}

export interface SetDisruptorInput {
  queue?: string;
  queues?: string[];
  enabled: boolean;
  failureRate: number;
  code?: string;
}

export async function setDisruptorRules(input: SetDisruptorInput): Promise<DisruptorRule[]> {
  const response = await fetch(endpoint("/_tarn/admin/sqs/disruptor"), {
    method: "PUT",
    headers: {
      "Content-Type": "application/json",
      Accept: "application/json",
      ...accountHeaders(),
    },
    body: JSON.stringify(input),
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `HTTP ${response.status}`));
  }
  const payload = (await response.json()) as { rules?: DisruptorRule[] };
  return Array.isArray(payload?.rules) ? payload.rules : [];
}

export async function clearDisruptorRules(queues?: string[]): Promise<void> {
  let url = endpoint("/_tarn/admin/sqs/disruptor");
  let init: RequestInit;
  if (!queues || queues.length === 0) {
    url += "?all=true";
    init = { method: "DELETE", headers: { Accept: "application/json", ...accountHeaders() } };
  } else if (queues.length === 1) {
    url += `?queue=${encodeURIComponent(queues[0])}`;
    init = { method: "DELETE", headers: { Accept: "application/json", ...accountHeaders() } };
  } else {
    init = {
      method: "DELETE",
      headers: {
        "Content-Type": "application/json",
        Accept: "application/json",
        ...accountHeaders(),
      },
      body: JSON.stringify({ queues }),
    };
  }
  const response = await fetch(url, init);
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `HTTP ${response.status}`));
  }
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
  overrides?: {
    containerOverrides: ECSContainerOverrideInput[];
  };
}

export async function describeECSTaskDefinition(
  family: string,
  signal?: AbortSignal,
): Promise<ECSTaskDefinitionDetail> {
  const response = await fetch(
    endpoint(`/_tarn/admin/ecs/task-definitions/${encodeURIComponent(family)}`),
    {
      method: "GET",
      headers: { Accept: "application/json", ...accountHeaders() },
      signal,
    },
  );
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `HTTP ${response.status}`));
  }
  return (await response.json()) as ECSTaskDefinitionDetail;
}

/** What an ECS environment request is about: a task's launch, or a task definition revision. */
export type ECSEnvTarget = { task: string } | { taskDefinition: string };

function ecsEnvQuery(target: ECSEnvTarget, extra: Record<string, string> = {}): string {
  return new URLSearchParams({ ...target, ...extra }).toString();
}

export async function fetchECSEnvironment(target: ECSEnvTarget, signal?: AbortSignal): Promise<ECSEnvironmentView> {
  const response = await fetch(endpoint(`/_tarn/admin/ecs/environment?${ecsEnvQuery(target)}`), {
    method: "GET",
    headers: { Accept: "application/json", ...accountHeaders() },
    signal,
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `HTTP ${response.status}`));
  }
  return (await response.json()) as ECSEnvironmentView;
}

/** Resolves one container's secret references to their current values. */
export async function revealECSSecrets(target: ECSEnvTarget, container: string, signal?: AbortSignal): Promise<ECSSecretReveal> {
  const response = await fetch(endpoint(`/_tarn/admin/ecs/environment/reveal?${ecsEnvQuery(target, { container })}`), {
    method: "POST",
    headers: { Accept: "application/json", ...accountHeaders() },
    signal,
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `HTTP ${response.status}`));
  }
  const payload = (await response.json()) as ECSSecretReveal;
  return { container: payload.container ?? container, values: payload.values ?? {}, errors: payload.errors ?? {} };
}

export async function stopECSTask(input: { cluster?: string; task: string; reason?: string }): Promise<void> {
  const response = await fetch(endpoint("/_tarn/admin/ecs/stop-task"), {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      Accept: "application/json",
      ...accountHeaders(),
    },
    body: JSON.stringify(input),
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `HTTP ${response.status}`));
  }
}

export async function runECSTask(input: RunECSTaskInput): Promise<ECSRunTaskResult> {
  const response = await fetch(endpoint("/_tarn/admin/ecs/run-task"), {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      Accept: "application/json",
      ...accountHeaders(),
    },
    body: JSON.stringify(input),
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `HTTP ${response.status}`));
  }
  const payload = (await response.json()) as ECSRunTaskResult;
  return { tasks: payload.tasks ?? [], failures: payload.failures ?? [] };
}

async function hydrateQueueMessages(
  overview: OverviewResponse,
  signal?: AbortSignal,
): Promise<void> {
  const queuesToHydrate = overview.queues.filter((queue) => {
    const totalMessages = queue.approxVisible + queue.approxInFlight + queue.approxDelayed;
    const hasRecentMessages =
      Array.isArray(queue.recentMessages) && queue.recentMessages.length > 0;
    return totalMessages > 0 && !hasRecentMessages;
  });

  await Promise.all(
    queuesToHydrate.map(async (queue) => {
      try {
        queue.recentMessages = await fetchQueueMessages(queue.name, signal);
      } catch {
        // Keep overview data even if queue detail fetch fails.
      }
    }),
  );
}

function normalizeBase(raw: string): string {
  const input = raw.trim();
  if (!input) return "";

  try {
    const url = new URL(input);
    if (url.hostname === "0.0.0.0" || url.hostname === "::" || url.hostname === "[::]") {
      url.hostname = "127.0.0.1";
    }
    return url.toString().replace(/\/$/, "");
  } catch {
    return input.replace(/\/$/, "");
  }
}

function normalizeAWSProtocolBase(base: string): string {
  const input = base.trim();
  if (!input) return "";

  try {
    const url = new URL(input);
    if (url.hostname === "0.0.0.0" || url.hostname === "::" || url.hostname === "[::]") {
      url.hostname = "127.0.0.1";
    }
    url.pathname = "/";
    url.search = "";
    url.hash = "";
    return url.toString().replace(/\/$/, "");
  } catch {
    // Relative base paths are typically dashboard/admin prefixes.
    // AWS JSON protocol actions should target the API root.
    return "";
  }
}

async function eventBridgeCall<T = unknown>(action: string, body: unknown): Promise<T> {
  const headers = {
    "Content-Type": "application/x-amz-json-1.1",
    "X-Amz-Target": `AWSEvents.${action}`,
    Accept: "application/json",
    ...accountHeaders(),
  };
  const payload = JSON.stringify(body ?? {});
  const candidateURLs = [endpoint("/_tarn/events")];
  if (awsProtocolBase) {
    const protocolScopedPath = awsEndpoint("/_tarn/events");
    if (!candidateURLs.includes(protocolScopedPath)) {
      candidateURLs.push(protocolScopedPath);
    }
    const protocolRoot = awsEndpoint("/");
    if (!candidateURLs.includes(protocolRoot)) {
      candidateURLs.push(protocolRoot);
    }
  }

  let response: Response | null = null;
  for (let i = 0; i < candidateURLs.length; i++) {
    response = await fetch(candidateURLs[i], {
      method: "POST",
      headers,
      body: payload,
    });
    if (response.status !== 405 || i === candidateURLs.length - 1) {
      break;
    }
  }

  if (!response) {
    throw new Error(`AWSEvents.${action} failed: no response`);
  }

  if (!response.ok) {
    const fallback = `AWSEvents.${action} failed: HTTP ${response.status}`;
    throw new Error(await extractAMZError(response, fallback));
  }

  return (await response.json()) as T;
}

async function extractAMZError(response: Response, fallback: string): Promise<string> {
  try {
    const body = (await response.json()) as {
      __type?: string;
      message?: string;
      error?: string;
    };
    const code = body.__type?.trim() ?? "";
    const message = body.message?.trim() || body.error?.trim() || fallback;
    return code ? `${code}: ${message}` : message;
  } catch {
    return fallback;
  }
}

async function extractJSONError(response: Response, fallback: string): Promise<string> {
  try {
    const body = (await response.json()) as {
      error?: string;
      message?: string;
    };
    return body.error ?? body.message ?? fallback;
  } catch {
    return fallback;
  }
}

export async function fetchUserServices({ signal, accountId = _activeAccountId }: { signal?: AbortSignal; accountId?: string } = {}): Promise<UserService[]> {
  const response = await fetch(endpoint("/_tarn/admin/infrastructure/services"), {
    method: "GET",
    headers: { Accept: "application/json", ...accountHeaders(accountId) },
    signal,
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `HTTP ${response.status}`));
  }
  const payload = (await response.json()) as { services?: UserService[] };
  return Array.isArray(payload?.services) ? payload.services : [];
}

export async function saveUserServices({ services, accountId = _activeAccountId }: { services: UserService[]; accountId?: string }): Promise<UserService[]> {
  const response = await fetch(endpoint("/_tarn/admin/infrastructure/services"), {
    method: "PUT",
    headers: { "Content-Type": "application/json", Accept: "application/json", ...accountHeaders(accountId) },
    body: JSON.stringify({ services }),
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `HTTP ${response.status}`));
  }
  const payload = (await response.json()) as { services?: UserService[] };
  return Array.isArray(payload?.services) ? payload.services : [];
}

// ── Cognito ──────────────────────────────────────────────────────

async function cognitoAdmin<T>(path: string, init: RequestInit, fallback: string): Promise<T> {
  const response = await fetch(endpoint(`/_tarn/admin/cognito${path}`), {
    ...init,
    headers: { Accept: "application/json", "Content-Type": "application/json", ...accountHeaders(), ...(init.headers ?? {}) },
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `${fallback}: HTTP ${response.status}`));
  }
  return (await response.json()) as T;
}

const poolPath = (poolId: string) => `/pools/${encodeURIComponent(poolId)}`;

export function fetchCognitoPool(poolId: string, signal?: AbortSignal): Promise<CognitoPoolDetail> {
  return cognitoAdmin(poolPath(poolId), { method: "GET", signal }, "Failed to load user pool");
}

export function fetchCognitoClientSecret(poolId: string, clientId: string): Promise<{ clientSecret: string }> {
  return cognitoAdmin(`${poolPath(poolId)}/clients/${encodeURIComponent(clientId)}/secret`, { method: "GET" }, "Failed to load client secret");
}

export function cognitoUserAction(
  poolId: string,
  username: string,
  action: CognitoUserAction,
  body?: { password: string; permanent: boolean },
): Promise<{ ok: boolean }> {
  return cognitoAdmin(
    `${poolPath(poolId)}/users/${encodeURIComponent(username)}/${action}`,
    { method: "POST", body: body ? JSON.stringify(body) : undefined },
    "User action failed",
  );
}

export function mintCognitoTokens(poolId: string, clientId: string, username: string): Promise<CognitoTokens> {
  return cognitoAdmin(`${poolPath(poolId)}/tokens`, { method: "POST", body: JSON.stringify({ clientId, username }) }, "Failed to mint tokens");
}

export function decodeCognitoToken(token: string): Promise<CognitoDecodedToken> {
  return cognitoAdmin("/decode", { method: "POST", body: JSON.stringify({ token }) }, "Failed to decode token");
}

// ── DynamoDB Built-in Viewer ──────────────────────────────────────────

async function dynamoAdmin<T>(path: string, init: RequestInit, fallback: string): Promise<T> {
  const response = await fetch(endpoint(`/_tarn/admin/dynamodb${path}`), {
    ...init,
    headers: {
      Accept: "application/json",
      "Content-Type": "application/json",
      ...accountHeaders(),
      ...(init.headers ?? {}),
    },
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `${fallback}: HTTP ${response.status}`));
  }
  return (await response.json()) as T;
}

export function fetchDynamoTableDetail(
  tableName: string,
  signal?: AbortSignal,
): Promise<DynamoTableDetailResponse> {
  return dynamoAdmin(
    `/tables/${encodeURIComponent(tableName)}`,
    { method: "GET", signal },
    "Failed to load table detail",
  );
}

export function scanDynamoTable(
  tableName: string,
  req: DynamoReadRequest = {},
  signal?: AbortSignal,
): Promise<DynamoReadResponse> {
  return dynamoAdmin(
    `/tables/${encodeURIComponent(tableName)}/scan`,
    { method: "POST", body: JSON.stringify(req), signal },
    "DynamoDB scan failed",
  );
}

export function queryDynamoTable(
  tableName: string,
  req: DynamoReadRequest,
  signal?: AbortSignal,
): Promise<DynamoReadResponse> {
  return dynamoAdmin(
    `/tables/${encodeURIComponent(tableName)}/query`,
    { method: "POST", body: JSON.stringify(req), signal },
    "DynamoDB query failed",
  );
}

export function getDynamoItem(
  tableName: string,
  key: DynamoItem,
  signal?: AbortSignal,
): Promise<{ found: boolean; item: DynamoItem | null }> {
  return dynamoAdmin(
    `/tables/${encodeURIComponent(tableName)}/items/get`,
    { method: "POST", body: JSON.stringify({ key }), signal },
    "Failed to get item",
  );
}

export function putDynamoItem(
  tableName: string,
  input: {
    item: DynamoItem;
    conditionExpression?: string;
    expressionAttributeNames?: Record<string, string>;
    expressionAttributeValues?: DynamoItem;
  },
): Promise<{ ok: boolean; attributes?: DynamoItem }> {
  return dynamoAdmin(
    `/tables/${encodeURIComponent(tableName)}/items`,
    { method: "PUT", body: JSON.stringify(input) },
    "Failed to put item",
  );
}

export function updateDynamoItem(
  tableName: string,
  input: {
    key: DynamoItem;
    updateExpression: string;
    conditionExpression?: string;
    expressionAttributeNames?: Record<string, string>;
    expressionAttributeValues?: DynamoItem;
    returnValues?: string;
  },
): Promise<{ ok: boolean; attributes?: DynamoItem }> {
  return dynamoAdmin(
    `/tables/${encodeURIComponent(tableName)}/items`,
    { method: "PATCH", body: JSON.stringify(input) },
    "Failed to update item",
  );
}

export function deleteDynamoItem(
  tableName: string,
  key: DynamoItem,
  conditionExpression?: string,
): Promise<{ ok: boolean; attributes?: DynamoItem }> {
  return dynamoAdmin(
    `/tables/${encodeURIComponent(tableName)}/items/delete`,
    { method: "POST", body: JSON.stringify({ key, conditionExpression }) },
    "Failed to delete item",
  );
}

export function fetchDynamoStreamRecords(
  tableName: string,
  params: {
    iteratorType?: "TRIM_HORIZON" | "LATEST" | "AT_SEQUENCE_NUMBER" | "AFTER_SEQUENCE_NUMBER";
    sequenceNumber?: string;
    shardId?: string;
    shardIterator?: string;
    limit?: number;
  } = {},
  signal?: AbortSignal,
): Promise<DynamoStreamRecordsResponse> {
  const qs = new URLSearchParams();
  if (params.iteratorType) qs.set("iteratorType", params.iteratorType);
  if (params.sequenceNumber) qs.set("sequenceNumber", params.sequenceNumber);
  if (params.shardId) qs.set("shardId", params.shardId);
  if (params.shardIterator) qs.set("shardIterator", params.shardIterator);
  if (params.limit) qs.set("limit", String(params.limit));
  const suffix = qs.toString();
  return dynamoAdmin(
    `/tables/${encodeURIComponent(tableName)}/stream/records${suffix ? `?${suffix}` : ""}`,
    { method: "GET", signal },
    "Failed to load stream records",
  );
}

// ── Redis Built-in Viewer ─────────────────────────────────────────────

async function redisAdmin<T>(path: string, init: RequestInit, fallback: string): Promise<T> {
  const response = await fetch(endpoint(`/_tarn/admin/redis${path}`), {
    ...init,
    headers: {
      Accept: "application/json",
      "Content-Type": "application/json",
      ...accountHeaders(),
      ...(init.headers ?? {}),
    },
  });
  if (!response.ok) {
    throw new Error(await extractJSONError(response, `${fallback}: HTTP ${response.status}`));
  }
  return (await response.json()) as T;
}

export function saveRedisViewerSettings(enabled: boolean): Promise<{ enabled: boolean }> {
  return redisAdmin(
    "/settings",
    { method: "PUT", body: JSON.stringify({ enabled }) },
    "Failed to update Redis viewer setting",
  );
}

export function fetchRedisTargetDetail(
  targetId: string,
  auth: RedisAuthOptions = {},
  signal?: AbortSignal,
): Promise<RedisTargetDetailResponse> {
  const qs = new URLSearchParams();
  if (auth.db && auth.db > 0) qs.set("db", String(auth.db));
  if (auth.tls) qs.set("tls", "true");
  const suffix = qs.toString();
  const headers: Record<string, string> = {};
  if (auth.username) headers["X-Tarn-Redis-Username"] = auth.username;
  if (auth.password) headers["X-Tarn-Redis-Password"] = auth.password;
  return redisAdmin(
    `/targets/${encodeURIComponent(targetId)}${suffix ? `?${suffix}` : ""}`,
    { method: "GET", headers, signal },
    "Failed to load Redis target",
  );
}

export function scanRedisKeys(
  targetId: string,
  req: RedisScanRequest,
  signal?: AbortSignal,
): Promise<RedisScanResponse> {
  return redisAdmin(
    `/targets/${encodeURIComponent(targetId)}/scan`,
    { method: "POST", body: JSON.stringify(req), signal },
    "Redis scan failed",
  );
}

export function getRedisKey(
  targetId: string,
  req: RedisAuthOptions & { key: string; limit?: number; cursor?: string; offset?: number; match?: string },
  signal?: AbortSignal,
): Promise<RedisKeyDetail> {
  return redisAdmin(
    `/targets/${encodeURIComponent(targetId)}/keys/get`,
    { method: "POST", body: JSON.stringify(req), signal },
    "Failed to inspect key",
  );
}

export function mutateRedisKey(
  targetId: string,
  req: RedisMutateKeyRequest,
): Promise<{ ok: boolean; key: string; action: string }> {
  return redisAdmin(
    `/targets/${encodeURIComponent(targetId)}/keys/mutate`,
    { method: "POST", body: JSON.stringify(req) },
    "Failed to mutate key",
  );
}

export function setRedisKey(
  targetId: string,
  req: RedisSetKeyRequest,
): Promise<{ ok: boolean; key: string }> {
  return redisAdmin(
    `/targets/${encodeURIComponent(targetId)}/keys`,
    { method: "PUT", body: JSON.stringify(req) },
    "Failed to save key",
  );
}

export function deleteRedisKeys(
  targetId: string,
  req: RedisAuthOptions & { keys: string[] },
): Promise<{ ok: boolean; deleted: number }> {
  return redisAdmin(
    `/targets/${encodeURIComponent(targetId)}/keys/delete`,
    { method: "POST", body: JSON.stringify(req) },
    "Failed to delete key",
  );
}

export function execRedisCommand(
  targetId: string,
  req: RedisAuthOptions & { command: string },
  signal?: AbortSignal,
): Promise<RedisCommandResult> {
  return redisAdmin(
    `/targets/${encodeURIComponent(targetId)}/command`,
    { method: "POST", body: JSON.stringify(req), signal },
    "Redis command failed",
  );
}

