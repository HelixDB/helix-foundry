import { createElement } from "react";
import { renderToString } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import { Opening, opensShell } from "@/web/shell/shell-skeleton";

// The frame in the page's HTML: the shell's, on every page that has it.

describe("the opening frame", () => {
  it.each(["/", "/ask/o1", "/data", "/settings", "/slack/link", "/loginx"])(
    "%s opens on the shell",
    (path) => expect(opensShell(path)).toBe(true),
  );

  it.each(["/login", "/login/sign-up", "/workspaces"])(
    "%s has none",
    (path) => {
      expect(opensShell(path)).toBe(false);
      expect(renderToString(createElement(Opening, { path }))).toBe(
        '<div class="hf-app"></div>',
      );
    },
  );

  it("is the skeleton from its start, whatever browser it is for", () => {
    const html = renderToString(
      createElement(Opening, { path: "/ask", first: true }),
    );
    expect(html).toContain('aria-label="Loading Helix Foundry"');
    expect(html).toContain("--hf-skeleton-age:0ms");
  });

  describe("once the app runs", () => {
    afterEach(() => vi.unstubAllGlobals());
    // What a skeleton takes over from: the frame shown, whose bones' own
    // animation has run `ran` milliseconds, `age` into it as it took over.
    const after = (frame: { age: string; ran: number } | null) => {
      vi.stubGlobal("localStorage", { getItem: () => "350" });
      vi.stubGlobal("document", {
        querySelector: () =>
          frame && {
            style: { getPropertyValue: () => frame.age },
            querySelector: () => ({
              getAnimations: () => [{ currentTime: frame.ran }],
            }),
          },
      });
      return renderToString(createElement(Opening, { path: "/ask" }));
    };

    it("carries on from the skeleton it replaces, whatever that carried on from", () => {
      expect(after({ age: "0ms", ran: 40 })).toContain(
        "--hf-skeleton-age:40ms",
      );
      expect(after({ age: "900ms", ran: 100 })).toContain(
        "--hf-skeleton-age:1000ms",
      );
      expect(after(null)).toContain("--hf-skeleton-age:0ms");
    });

    it("is as wide as the sidebar is now", () => {
      expect(after(null)).toContain("--hf-sidebar-width:350px");
    });
  });
});
