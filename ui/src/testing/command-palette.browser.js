import { mount, unmount } from "svelte";
import CommandPalette from "#lib/components/layout/command-palette.svelte";

// Run in a dashboard dev-server tab:
// await (await import('/src/testing/command-palette.browser.js')).checkCommandPalette()
const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const assert = (condition, message) => {
  if (!condition) throw new Error(message);
};

/** Moving the selection pill must not re-run the effect that resets the palette on open. */
export async function checkCommandPalette() {
  const host = document.createElement("div");
  document.body.append(host);
  const visited = [];
  const component = mount(CommandPalette, {
    target: host,
    props: { open: true, onNavigate: (target) => visited.push(target) },
  });
  const selected = () => document.querySelector('[role="option"][aria-selected="true"]');
  const press = async (key) => {
    document.activeElement.dispatchEvent(
      new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }),
    );
    await pause(80);
  };
  try {
    await pause(300);
    const input = document.activeElement;
    assert(input instanceof HTMLInputElement, "Palette did not focus its search input");

    const first = selected()?.id || selected()?.textContent;
    await press("ArrowDown");
    await press("ArrowDown");
    assert((selected()?.id || selected()?.textContent) !== first, "Arrow keys did not move the selection");

    input.value = "settings";
    input.dispatchEvent(new Event("input", { bubbles: true }));
    await pause(200);
    assert(input.value === "settings", "Search text was erased");
    assert(/settings/i.test(selected()?.textContent ?? ""), "Search did not select a match");

    await press("Enter");
    assert(visited.length === 1 && visited[0].startsWith("settings"), `Enter opened ${visited[0] ?? "nothing"}`);
    return { passed: ["arrow selection", "search text kept", "enter opens match"] };
  } finally {
    await unmount(component);
    host.remove();
  }
}
