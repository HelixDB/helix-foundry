import { afterEach, describe, expect, it, vi } from "vitest";
import { FONT_BOOT, FONT_KEY, parseFont } from "@/shared/font";
import { PREVIEWS_KEY, parsePreviews } from "@/web/shell/page-preview-model";

// Settings › Appearance's own choices, each kept per browser: the font (what
// a stored value means, how it is stored, the boot script the layouts run
// before first paint, and the watcher that tells the explorer's canvas) and
// whether the sidebar shows page previews. The theme is theme.test.ts's.

/** A localStorage that holds values in a Map, or throws like a blocked one. */
function fakeStorage(blocked = false) {
  const values = new Map<string, string>();
  const guard = () => {
    if (blocked) throw new DOMException("blocked", "SecurityError");
  };
  return {
    values,
    getItem: (k: string) => (guard(), values.get(k) ?? null),
    setItem: (k: string, v: string) => (guard(), void values.set(k, v)),
    removeItem: (k: string) => (guard(), void values.delete(k)),
  };
}

type StorageChange = { key: string | null; newValue: string | null };

/** <html>'s dataset, a MutationObserver that reports its writes, and tabs. */
function fakePage() {
  const observers: (() => void)[] = [];
  const storageEvents = new Set<(e: StorageChange) => void>();
  const dataset = new Proxy({} as Record<string, string>, {
    set(target, key: string, value) {
      target[key] = value;
      observers.forEach((o) => o());
      return true;
    },
    deleteProperty(target, key: string) {
      delete target[key];
      observers.forEach((o) => o());
      return true;
    },
  });
  vi.stubGlobal("window", {
    addEventListener: (type: string, f: (e: StorageChange) => void) => {
      if (type === "storage") storageEvents.add(f);
    },
  });
  vi.stubGlobal("document", { documentElement: { dataset } });
  vi.stubGlobal(
    "MutationObserver",
    class {
      constructor(private callback: () => void) {}
      observe() {
        observers.push(this.callback);
      }
    },
  );
  return {
    dataset,
    // Another tab writes the choice.
    otherTab(key: string | null, newValue: string | null) {
      storageEvents.forEach((f) => f({ key, newValue }));
    },
  };
}

// shell/font.ts keeps one watcher per page: each test loads it afresh.
const loadShellFont = async () => {
  vi.resetModules();
  return import("@/web/shell/font");
};

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("parseFont", () => {
  it("reads geist as stored, anything else as Helix Mono", () => {
    expect(parseFont("geist")).toBe("geist");
    for (const raw of [null, undefined, "", "helix-mono", "Geist", "comic"])
      expect(parseFont(raw)).toBe("helix-mono");
  });
});

describe("FONT_BOOT", () => {
  const boot = (storage: ReturnType<typeof fakeStorage>) => {
    const root = { dataset: {} as Record<string, string> };
    new Function("localStorage", "document", FONT_BOOT)(storage, {
      documentElement: root,
    });
    return root.dataset.font;
  };

  it("puts a stored Geist on <html> before first paint", () => {
    const storage = fakeStorage();
    storage.values.set(FONT_KEY, "geist");
    expect(boot(storage)).toBe("geist");
  });

  it("leaves Helix Mono, an unknown value and blocked storage unset", () => {
    const mono = fakeStorage();
    mono.values.set(FONT_KEY, "helix-mono");
    const unknown = fakeStorage();
    unknown.values.set(FONT_KEY, "<script>");
    expect(boot(fakeStorage())).toBeUndefined();
    expect(boot(mono)).toBeUndefined();
    expect(boot(unknown)).toBeUndefined();
    expect(() => boot(fakeStorage(true))).not.toThrow();
    expect(boot(fakeStorage(true))).toBeUndefined();
  });
});

describe("writeFont and applyFont", () => {
  it("stores Geist, and clears the key for Helix Mono", async () => {
    const storage = fakeStorage();
    vi.stubGlobal("localStorage", storage);
    const { writeFont } = await loadShellFont();
    writeFont("geist");
    expect(storage.values.get(FONT_KEY)).toBe("geist");
    writeFont("helix-mono");
    expect(storage.values.has(FONT_KEY)).toBe(false);
  });

  it("keeps working when storage is blocked", async () => {
    vi.stubGlobal("localStorage", fakeStorage(true));
    const { writeFont } = await loadShellFont();
    expect(() => writeFont("geist")).not.toThrow();
  });

  it("sets data-font for Geist and removes it for Helix Mono", async () => {
    const page = fakePage();
    const { applyFont } = await loadShellFont();
    applyFont("geist");
    expect(page.dataset.font).toBe("geist");
    applyFont("helix-mono");
    expect(page.dataset.font).toBeUndefined();
  });
});

describe("currentFont and subscribeFont", () => {
  it("is Helix Mono without a document", async () => {
    const { currentFont, subscribeFont } = await loadShellFont();
    expect(currentFont()).toBe("helix-mono");
    const unsubscribe = subscribeFont(() => {});
    expect(unsubscribe).toBeTypeOf("function");
    unsubscribe();
  });

  it("reads what the boot script put on <html>", async () => {
    const page = fakePage();
    page.dataset.font = "geist";
    const { currentFont } = await loadShellFont();
    expect(currentFont()).toBe("geist");
  });

  it("tells listeners once per change, until they unsubscribe", async () => {
    fakePage();
    const { applyFont, currentFont, subscribeFont } = await loadShellFont();
    const listener = vi.fn();
    const unsubscribe = subscribeFont(listener);
    applyFont("geist");
    expect(currentFont()).toBe("geist");
    expect(listener).toHaveBeenCalledTimes(1);
    // The same choice again changes nothing.
    applyFont("geist");
    expect(listener).toHaveBeenCalledTimes(1);
    applyFont("helix-mono");
    expect(listener).toHaveBeenCalledTimes(2);
    unsubscribe();
    applyFont("geist");
    expect(listener).toHaveBeenCalledTimes(2);
  });

  it("applies a choice another tab stores, and ignores other keys", async () => {
    const page = fakePage();
    const { currentFont, subscribeFont } = await loadShellFont();
    const listener = vi.fn();
    subscribeFont(listener);
    page.otherTab(FONT_KEY, "geist");
    expect(page.dataset.font).toBe("geist");
    expect(currentFont()).toBe("geist");
    expect(listener).toHaveBeenCalledTimes(1);
    page.otherTab("foundry.theme", "dark");
    expect(listener).toHaveBeenCalledTimes(1);
    // Cleared there (Helix Mono chosen): Helix Mono here.
    page.otherTab(FONT_KEY, null);
    expect(page.dataset.font).toBeUndefined();
    expect(listener).toHaveBeenCalledTimes(2);
    // Storage cleared there (no key): Helix Mono here too.
    page.otherTab(FONT_KEY, "geist");
    page.otherTab(null, null);
    expect(page.dataset.font).toBeUndefined();
    expect(listener).toHaveBeenCalledTimes(4);
  });
});

describe("parsePreviews", () => {
  it("is on unless the browser stored off", () => {
    expect(PREVIEWS_KEY).toBe("foundry.sidebar.previews");
    expect(parsePreviews("off")).toBe(false);
    for (const raw of [null, undefined, "", "on", "Off", "false"])
      expect(parsePreviews(raw)).toBe(true);
  });
});

describe("previewsOn and setPreviews", () => {
  const load = async () => {
    vi.resetModules();
    return import("@/web/shell/page-preview-setting");
  };

  it("stores off, and clears the key when on again", async () => {
    const storage = fakeStorage();
    vi.stubGlobal("localStorage", storage);
    const { previewsOn, setPreviews } = await load();
    expect(previewsOn()).toBe(true);
    setPreviews(false);
    expect(storage.values.get(PREVIEWS_KEY)).toBe("off");
    expect(previewsOn()).toBe(false);
    setPreviews(true);
    expect(storage.values.has(PREVIEWS_KEY)).toBe(false);
    expect(previewsOn()).toBe(true);
  });

  it("keeps this tab's choice for the visit when storage is blocked", async () => {
    vi.stubGlobal("localStorage", fakeStorage(true));
    const { previewsOn, setPreviews } = await load();
    expect(previewsOn()).toBe(true);
    setPreviews(false);
    expect(previewsOn()).toBe(false);
    setPreviews(true);
    expect(previewsOn()).toBe(true);
  });
});
