import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { handleArrowNav } from "./section-helpers";
import { handleStackSearchKey } from "./components/stack/stack-model";

const items = [{ id: "a" }, { id: "b" }, { id: "c" }];

function press(key, currentId, horizontal) {
  let selected = null;
  let prevented = false;
  const event = { key, preventDefault: () => (prevented = true) };
  handleArrowNav(event, items, currentId, (i) => i.id, (id) => (selected = id), horizontal);
  return { selected, prevented };
}

describe("list arrow keys", () => {
  test("up and down move and stop at the ends", () => {
    expect(press("ArrowDown", "a").selected).toBe("b");
    expect(press("ArrowDown", "c").selected).toBe("c");
    expect(press("ArrowUp", "b").selected).toBe("a");
    expect(press("ArrowUp", "a").selected).toBe("a");
  });

  test("lists leave left and right to the filter input", () => {
    for (const key of ["ArrowLeft", "ArrowRight"]) {
      expect(press(key, "b")).toEqual({ selected: null, prevented: false });
    }
  });

  test("chip rows also move with left and right", () => {
    expect(press("ArrowRight", "a", true)).toEqual({ selected: "b", prevented: true });
    expect(press("ArrowLeft", "b", true)).toEqual({ selected: "a", prevented: true });
  });
});

describe("stack search Escape", () => {
  const original = globalThis.HTMLElement;
  class FakeElement {
    tagName = "INPUT";
    blurred = false;
    blur() {
      this.blurred = true;
    }
  }
  beforeEach(() => (globalThis.HTMLElement = FakeElement));
  afterEach(() => (globalThis.HTMLElement = original));

  function escape(query, onEscEmpty) {
    const target = new FakeElement();
    let cleared = false;
    handleStackSearchKey({ key: "Escape", target }, () => query, () => (cleared = true), () => {}, onEscEmpty);
    return { cleared, blurred: target.blurred };
  }

  test("clears the search and leaves the input", () => {
    expect(escape("sqs")).toEqual({ cleared: true, blurred: true });
  });

  test("keeps focus in unrelated inputs when there is nothing to clear", () => {
    expect(escape("")).toEqual({ cleared: false, blurred: false });
  });

  test("runs the empty-search action when one is given", () => {
    let unpinned = false;
    expect(escape("", () => (unpinned = true))).toEqual({ cleared: false, blurred: true });
    expect(unpinned).toBe(true);
  });
});
