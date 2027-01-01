import { QueryClient } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { prefetchPage } from "@/web/page-queries";

// What a visit reads ahead for the page its URL opens.

const WS = "/papi/v1/workspaces/w1/foundry";
let asked: string[], stored: Record<string, string>;

beforeEach(() => {
  asked = [];
  stored = {};
  vi.stubGlobal("localStorage", {
    getItem: (k: string) => stored[k] ?? null,
    setItem: (k: string, v: string) => void (stored[k] = v),
  });
  vi.stubGlobal("fetch", async (url: string) => {
    asked.push(url);
    // Refused, as for a page the user may not read.
    return Response.json({ code: 7, message: "no" }, { status: 403 });
  });
});
afterEach(() => vi.unstubAllGlobals());

const open = async (url: string) => {
  const [pathname, query] = url.split("?") as [string, string?];
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  prefetchPage(qc, "w1", { pathname, search: query ? `?${query}` : "" });
  // The thread's reads are loaded with Founder's code.
  await vi.dynamicImportSettled();
  await new Promise((r) => setTimeout(r));
  return asked.sort();
};

describe("prefetchPage", () => {
  it.each([
    ["/dashboards", [`${WS}/dashboards`]],
    ["/dashboards/d1", [`${WS}/dashboards/d1`]],
    ["/ontology/o1", [`${WS}/ontologies/o1/loads`]],
    ["/ontology/o1/loads/l1", [`${WS}/ontologies/o1/loads`]],
    ["/explore/o1/records", [`${WS}/ontologies/o1/loads`]],
    ["/ask/o1", [`${WS}/ontologies/o1/loads`]],
    [
      "/ask/o1?chat=t1",
      [`${WS}/agent/threads/t1`, `${WS}/ontologies/o1/loads`],
    ],
    ["/settings/members", []],
    ["/data", []],
    // A person's own Gmail, and Google's return from it: nothing ahead.
    ["/data/gmail", []],
    ["/gmail/connected", []],
    ["/ontology/new", []],
    ["/ontology/sample", []],
  ])("%s", async (url, reads) => {
    expect(await open(url)).toEqual(reads);
  });

  it.each(["/", "/ask", "/explore", "/ontology"])(
    "%s reads the ontology last opened, or none",
    async (url) => {
      expect(await open(url)).toEqual([]);
      stored["foundry.ontology.last.v1:w1"] = "o9";
      expect(await open(url)).toEqual([`${WS}/ontologies/o9/loads`]);
    },
  );
});
