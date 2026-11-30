import { mount, tick, unmount } from "svelte";
import EcsEnvironment from "#lib/components/ecs/ecs-environment.svelte";
import { refresh } from "#lib/state.svelte";

// Run from a dashboard dev-server tab.
// await (await import('/src/testing/ecs-environment.browser.js')).checkEcsEnvironment()
export async function checkEcsEnvironment() {
  const host = document.createElement("div");
  document.body.append(host);
  const originalFetch = window.fetch;
  const pending = [];
  const overview = { ecs: { tasks: [], services: [], clusters: [], taskDefinitions: [] } };
  let resolved = false;
  let unchangedOverview = false;
  window.fetch = async (input, init) => {
    const url = new URL(String(input), location.origin);
    if (url.pathname.endsWith("/admin/overview")) {
      if (unchangedOverview) return new Response(null, { status: 304 });
      return Response.json(overview, { headers: { ETag: '"same-ecs-overview"' } });
    }
    if (url.pathname.endsWith("/ecs/environment/reveal")) {
      const container = url.searchParams.get("container");
      return new Promise((resolve) => {
        pending.push(() => resolve(Response.json({ container, values: { TOKEN: `value-for-${container}` }, errors: {} })));
      });
    }
    if (url.pathname.endsWith("/ecs/environment")) {
      return Response.json({
        family: "demo",
        revision: 1,
        containers: ["api", "worker"].map((name) => ({
          name,
          entries: [{ name: "TOKEN", source: "secret", valueFrom: name, resolved }],
        })),
      });
    }
    return originalFetch(input, init);
  };
  const component = mount(EcsEnvironment, {
    target: host,
    props: { target: { taskDefinition: "demo:1" }, kind: "service" },
  });
  const reveal = () => host.querySelector('button[aria-label="Reveal TOKEN"]');
  const waitFor = async (predicate) => {
    const deadline = Date.now() + 3000;
    while (!predicate()) {
      if (Date.now() > deadline) throw new Error("Timed out waiting for the environment panel");
      await new Promise((resolve) => setTimeout(resolve, 10));
    }
  };
  try {
    await refresh();
    await waitFor(() => host.textContent.includes("reference") && !reveal());
    resolved = true;
    unchangedOverview = true;
    await refresh();
    await waitFor(reveal);
    reveal().click();
    await waitFor(() => pending.length === 1);
    [...host.querySelectorAll('[role="tab"]')].find((tab) => tab.textContent.includes("worker")).click();
    await tick();
    pending.shift()();
    await new Promise((resolve) => setTimeout(resolve, 20));
    if (host.textContent.includes("value-for-api")) {
      throw new Error("The worker displayed the API container's reveal");
    }
    reveal().click();
    await waitFor(() => pending.length === 1);
    pending.shift()();
    await waitFor(() => host.textContent.includes("value-for-worker"));
    return "ECS refreshes after a 304 and keeps reveals scoped to the selected container";
  } finally {
    await unmount(component);
    for (const resolve of pending) resolve();
    window.fetch = originalFetch;
    host.remove();
  }
}
