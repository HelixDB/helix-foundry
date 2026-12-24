import { createElement, useState } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useStoredState } from "@/web/kit";

// The kit's useStoredState as its key changes under it, which is how the
// shell reads what a workspace keeps: the sidebar stays as the workspace
// switches. Each value stays its own key's. What it writes is
// tests/e2e/threads.spec.ts's.

const store = new Map<string, string>();
beforeEach(() => {
  store.clear();
  vi.stubGlobal("localStorage", {
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => void store.set(k, v),
    removeItem: (k: string) => void store.delete(k),
  });
});
afterEach(() => vi.unstubAllGlobals());

/** What the hook gives as its key goes through `keys`, one render each. */
function through(
  keys: readonly string[],
  each?: (
    i: number,
    set: ReturnType<typeof useStoredState>[1],
    value: string,
  ) => void,
) {
  const seen: string[] = [];
  function Switching() {
    // Moves on as it renders, so one component, its state kept, reads each
    // key in turn.
    const [i, setI] = useState(0);
    const [value, set] = useStoredState(keys[i]!, "none");
    seen.push(`${keys[i]}=${value}`);
    each?.(i, set, value);
    if (i < keys.length - 1) setI(i + 1);
    return null;
  }
  renderToStaticMarkup(createElement(Switching));
  return [...new Set(seen)];
}

describe("useStoredState", () => {
  it("reads its key's own value as the key changes, from the first render on", () => {
    store.set("closed:a", "deals");
    store.set("closed:b", "old");
    expect(through(["closed:a", "closed:b", "closed:c", "closed:a"])).toEqual([
      "closed:a=deals",
      "closed:b=old",
      "closed:c=none",
    ]);
  });

  it("takes nothing from a setter kept from an earlier key", () => {
    store.set("closed:a", "deals");
    store.set("closed:b", "old");
    let kept: ReturnType<typeof useStoredState>[1] | undefined,
      late = false;
    const seen = through(["closed:a", "closed:b", "closed:b"], (i, set) => {
      if (i === 0) kept = set;
      else if (!late) {
        late = true;
        kept!("a's");
      }
    });
    expect(seen).toEqual(["closed:a=deals", "closed:b=old"]);
  });
});
