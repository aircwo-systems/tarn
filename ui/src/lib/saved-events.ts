import type { SavedTestEvent } from "#lib/types";

const storageKey = (accountId: string, fn: string) => `tarn:saved-events:v1:${accountId?.trim() || "000000000000"}:${fn?.trim() || ""}`;

const writeEvents = (accountId: string, fn: string, events: SavedTestEvent[]) => {
  if (typeof localStorage === "undefined") return;
  try { localStorage.setItem(storageKey(accountId, fn), JSON.stringify(events)); } catch {}
};

export function loadSavedEvents(accountId: string, fn: string): SavedTestEvent[] {
  if (typeof localStorage === "undefined") return [];
  try {
    const parsed = JSON.parse(localStorage.getItem(storageKey(accountId, fn)) ?? "[]");
    return Array.isArray(parsed)
      ? parsed.filter((i): i is SavedTestEvent => Boolean(i && typeof i.id === "string" && typeof i.name === "string" && typeof i.payload === "string"))
      : [];
  } catch { return []; }
}

export function saveTestEvent(accountId: string, fn: string, event: { name: string; payload: string; source?: string }): SavedTestEvent {
  const next: SavedTestEvent = {
    id: `event-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`,
    name: event.name.trim() || "Untitled Event",
    payload: event.payload,
    createdAt: new Date().toISOString(),
    source: event.source,
  };
  writeEvents(accountId, fn, [next, ...loadSavedEvents(accountId, fn)]);
  return next;
}

export function deleteSavedEvent(accountId: string, fn: string, eventId: string): void {
  writeEvents(accountId, fn, loadSavedEvents(accountId, fn).filter((e) => e.id !== eventId));
}
