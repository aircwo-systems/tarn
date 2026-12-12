import type { LogEvent } from "./types";

const storageKey = (accountId: string) => `tarn:pinned-logs:v2:${accountId}`;
export interface PinnedLog { accountId: string; id: string; group: string; event: LogEvent }

export const pinnedLogId = (group: string, eventKey: string, accountId: string) => `${accountId}\n${group}\n${eventKey}`;

export const pinEventKey = (group: string, event: LogEvent, key: string) =>
  event.streamName.startsWith(`${group}/`)
    ? key.replace(`${event.timestamp}|${event.streamName}|`, `${event.timestamp}|${event.streamName.slice(group.length + 1)}|`)
    : key;

export const pinEventSnapshot = (group: string, event: LogEvent): LogEvent => ({
  ...event,
  streamName: event.streamName.startsWith(`${group}/`) ? event.streamName.slice(group.length + 1) : event.streamName,
});

export const pinsForView = (pins: PinnedLog[], groups: string[] | null, order: "asc" | "desc") => {
  const dir = order === "desc" ? -1 : 1;
  return pins
    .filter((p) => groups === null || groups.includes(p.group))
    .sort((a, b) => dir * (Date.parse(a.event.timestamp) - Date.parse(b.event.timestamp)) || a.id.localeCompare(b.id));
};

export function pinnedLogRow(pin: PinnedLog, showGroup: boolean): { event: LogEvent; key: string } {
  const key = pin.id.slice(`${pin.accountId}\n${pin.group}\n`.length);
  if (!showGroup) return { event: pin.event, key };
  const event = { ...pin.event, streamName: `${pin.group}/${pin.event.streamName}` };
  return { event, key: key.replace(`${event.timestamp}|${pin.event.streamName}|`, `${event.timestamp}|${event.streamName}|`) };
}

export function pinContextRows(pin: PinnedLog, older: LogEvent[], newer: LogEvent[], showGroup: boolean, order: "asc" | "desc") {
  const { event: selected, key: selectedKey } = pinnedLogRow(pin, showGroup);
  const dir = order === "desc" ? -1 : 1;
  const events = [...older, selected, ...newer].sort((a, b) => dir * (Date.parse(a.timestamp) - Date.parse(b.timestamp)));
  return { events, selectedIndex: events.indexOf(selected), selectedKey };
}

export const nextPinnedIndex = (pins: PinnedLog[], currentId: string) =>
  pins.length ? (pins.findIndex((p) => p.id === currentId) + 1) % pins.length : -1;

export function readPinnedLogs(accountId: string): PinnedLog[] {
  if (typeof localStorage === "undefined") return [];
  try {
    const value: unknown = JSON.parse(localStorage.getItem(storageKey(accountId)) ?? "[]");
    return Array.isArray(value) ? value.filter(isPinnedLog).filter((p) => p.accountId === accountId) : [];
  } catch { return []; }
}

export const savePinnedLogs = (pins: PinnedLog[], accountId: string) => localStorage.setItem(storageKey(accountId), JSON.stringify(pins));

function isPinnedLog(v: unknown): v is PinnedLog {
  if (typeof v !== "object" || v === null) return false;
  const o = v as Record<string, unknown>;
  if (typeof o.accountId !== "string" || typeof o.id !== "string" || typeof o.group !== "string") return false;
  if (!o.id.startsWith(`${o.accountId}\n${o.group}\n`) || typeof o.event !== "object" || o.event === null) return false;
  const e = o.event as Record<string, unknown>;
  return typeof e.timestamp === "string" && typeof e.message === "string" && typeof e.level === "string" && typeof e.streamName === "string";
}
