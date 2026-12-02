import { createElement, type ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderToStaticMarkup } from "react-dom/server";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it } from "vitest";
import { FlowStep } from "@/web/areas/ontology/parts";
import { ontologyQueries } from "@/web/areas/ontology/queries";
import { SAMPLE } from "@/web/areas/ontology/sample";
import { SampleBanner } from "@/web/areas/ontology/sample-banner";
import { SampleTour } from "@/web/areas/ontology/sample-tour";
import { WorkspaceContext } from "@/web/ui";

// The sample tour holds still while it runs: its banner shows on its own page
// from the path alone, before any read says the sample exists, and its steps
// (`kept`) are open in every state, so none opens as the walk moves on.

const WS = "ws_1";

function render(
  node: ReactNode,
  {
    path = "/ontology/sample",
    role = "owner",
    qc = new QueryClient(),
  }: { path?: string; role?: "owner" | "admin" | "member"; qc?: QueryClient },
) {
  return renderToStaticMarkup(
    createElement(
      QueryClientProvider,
      { client: qc },
      createElement(
        WorkspaceContext.Provider,
        {
          value: {
            id: WS,
            slug: "acme",
            name: "Acme",
            role,
            user: { id: "usr_1", name: "Ada", email: "ada@example.com" },
            onboarding: false,
            grantee: false,
            granted: [],
            partial: [],
            workflows: true,
            notify: () => {},
          },
        },
        createElement(MemoryRouter, { initialEntries: [path] }, node),
      ),
    ),
  );
}

describe("SampleBanner", () => {
  const banner = createElement(SampleBanner);

  it("shows on the tour's page at once, with nowhere to go back to", () => {
    for (const role of ["owner", "admin"] as const) {
      const html = render(banner, { role });
      expect(html).toContain('aria-label="Sample data"');
      expect(html).toContain("you’re exploring Acme Corp");
      expect(html).not.toContain("<a ");
    }
  });

  it("shows nothing on the tour's page to a member, whose page it isn't", () => {
    expect(render(banner, { role: "member" })).toBe("");
  });

  it("waits for the sample elsewhere", () => {
    expect(render(banner, { path: "/data" })).toBe("");
    // Named as the sample, not yet confirmed by its generations.
    const qc = new QueryClient();
    qc.setQueryData(ontologyQueries.list(WS).queryKey, {
      ontologies: [{ id: "o1", name: SAMPLE.ontology }],
    });
    expect(render(banner, { path: "/data", qc })).toBe("");
    qc.setQueryData(ontologyQueries.generations(WS, "o1").queryKey, {
      generations: [{ id: "g1", sample: SAMPLE.id }],
    });
    const html = render(banner, { path: "/data", qc });
    expect(html).toContain('aria-label="Sample data"');
    expect(html).toContain('href="/ontology/sample"');
    expect(html).toContain("Back to getting started");
  });
});

describe("FlowStep", () => {
  const step = (
    state: "done" | "current" | "running" | "upcoming",
    kept?: boolean,
  ) =>
    render(
      createElement(
        FlowStep,
        { number: 1, title: "Step", text: "What it asks", state, kept },
        createElement("p", null, "Body"),
      ),
      {},
    ).includes("<p>Body</p>");

  it("opens a kept step in every state", () => {
    for (const state of ["done", "current", "running", "upcoming"] as const)
      expect(step(state, true), state).toBe(true);
  });

  it("opens any other step only while it is current or running", () => {
    expect(step("current")).toBe(true);
    expect(step("running")).toBe(true);
    expect(step("done")).toBe(false);
    expect(step("upcoming")).toBe(false);
  });
});

describe("SampleTour, before its first reads end", () => {
  const html = render(createElement(SampleTour), {});

  it("says nothing is being made while it checks what an earlier visit made", () => {
    expect(html).toContain(
      "Customers, contacts, subscriptions, invoices, support tickets and usage.",
    );
    expect(html).toContain(`${SAMPLE.documents.length} documents: contracts`);
    expect(html).not.toContain("Connecting to Acme Corp’s database");
    expect(html).not.toContain("Uploading:");
    expect(html).toContain("Checking…");
    expect(html).not.toContain("Not started");
  });

  it("lays out the ontology's paragraph and holds the schema's place", () => {
    expect(html).toContain("models Acme Corp as types and the");
    expect(html).toMatch(
      /class="on-tour-schema"><div class="on-tour-schema-frame"><p class="on-tour-schema-wait">Checking what an earlier visit made…<\/p>/,
    );
  });

  it("lists every one of the sample's tables and documents in the load's feed", () => {
    const items = [
      ...html.matchAll(/class="feed-item-name" title="([^"]+)"/g),
    ].map((m) => m[1]);
    expect(items).toEqual([...SAMPLE.database.tables, ...SAMPLE.documents]);
  });

  it("offers no question yet", () => {
    expect(html).not.toContain("Ask once loaded");
  });
});
