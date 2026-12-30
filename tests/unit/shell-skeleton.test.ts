import { createElement } from "react";
import { renderToString } from "react-dom/server";
import { describe, expect, it } from "vitest";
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
});
