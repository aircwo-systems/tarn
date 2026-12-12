import { getContext, setContext } from "svelte";
import { activity, workers, workspaces } from "./fixtures";
import type { Activity, Worker } from "./models";

const demoContext = Symbol("dashboard-demo");

/** Create once per layout instance. Never put user state in a server module singleton. */
export function createDemo() {
  const data = $state({
    workers: structuredClone([...workers]),
    activity: structuredClone([...activity]),
    workspaces: structuredClone([...workspaces]),
    activeWorkspace: "default",
  });

  function changeWorker(worker: Worker) {
    const current = data.workers.find((item) => item.id === worker.id);
    if (!current) return;
    const start = current.status === "paused" || current.status === "error";
    current.status = start ? "running" : "paused";
    current.currentTask = start ? "Processing queued work" : null;
    const event: Activity = {
      id: crypto.randomUUID(),
      timestamp: new Date().toISOString(),
      level: start ? "success" : "warning",
      resource: current.name,
      message: start
        ? "Worker resumed in the demo session."
        : "Worker paused in the demo session.",
    };
    data.activity.unshift(event);
  }

  function archiveWorkspace(id: string, archived: boolean) {
    const current = data.workspaces.find((item) => item.id === id);
    if (!current || id === "default") return;
    current.archivedAt = archived ? new Date().toISOString() : null;
    if (archived && data.activeWorkspace === id)
      data.activeWorkspace = "default";
  }

  function deleteWorkspace(id: string) {
    if (id === "default") return;
    data.workspaces = data.workspaces.filter((item) => item.id !== id);
    if (data.activeWorkspace === id) data.activeWorkspace = "default";
  }

  function reset() {
    data.workers = structuredClone([...workers]);
    data.activity = structuredClone([...activity]);
    data.workspaces = structuredClone([...workspaces]);
    data.activeWorkspace = "default";
  }

  return setContext(demoContext, {
    data,
    changeWorker,
    archiveWorkspace,
    deleteWorkspace,
    reset,
  });
}

export function getDemo() {
  return getContext<ReturnType<typeof createDemo>>(demoContext);
}
