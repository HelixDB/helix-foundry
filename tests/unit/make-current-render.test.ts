import { createElement, type ReactElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderToStaticMarkup } from "react-dom/server";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it } from "vitest";
import {
  UnverifiedWarning,
  useMakeCurrentConfirm,
  useUnverifiedSubgraphs,
  type Unverified,
} from "@/web/areas/ontology/make-current";
import { ontologyQueries } from "@/web/areas/ontology/queries";
import { InOntology } from "@/web/areas/ontology/scope";
import { WorkspaceContext } from "@/web/ui";
import type { OntologyVersionSubgraph, OntologyVersion } from "@/shared/wfe";

// Make current's warning of unverified subgraphs (contract 4.49.0,
// ./make-current.tsx): what it reads of the version the page asks about,
// what it says, and that it waits for a click before it reads or asks
// anything. Clicking through it is the e2e's (subgraphs and
// subgraph-plans specs): a server render runs no effects.

const render = (element: ReactElement, client = new QueryClient()) =>
  renderToStaticMarkup(
    createElement(
      QueryClientProvider,
      { client },
      createElement(
        WorkspaceContext.Provider,
        {
          value: {
            id: "ws_1",
            slug: "acme",
            name: "Acme",
            role: "owner",
            user: { id: "usr_1", name: "Ada", email: "ada@example.com" },
            onboarding: false,
            grantee: false,
            granted: [],
            partial: [],
            workflows: true,
            notify: () => {},
          },
        },
        createElement(
          MemoryRouter,
          null,
          createElement(InOntology, {
            ontology: { id: "ont_1", name: "Contracts" },
            children: element,
          }),
        ),
      ),
    ),
  );

const VERIFIED = {
  state: "ONTOLOGY_SUBGRAPH_REVIEW_STATE_VERIFIED",
  byName: "Ada Lovelace",
  at: "2026-12-01T00:00:00Z",
} as const;

/** A query client holding version `id` with `subgraphs`, as a page read it. */
const reading = (id: string, subgraphs?: OntologyVersionSubgraph[]) => {
  const client = new QueryClient();
  client.setQueryData(ontologyQueries.version("ws_1", "ont_1", id).queryKey, {
    version: { id, version: 3, subgraphs } as OntologyVersion,
  });
  return client;
};

/** What useUnverifiedSubgraphs says, as JSON in a <pre>. */
function Probe({
  versionId,
  enabled,
}: {
  versionId: string;
  enabled: boolean;
}) {
  return createElement(
    "pre",
    null,
    JSON.stringify(useUnverifiedSubgraphs(versionId, enabled)),
  );
}
const probe = (versionId: string, enabled: boolean, client?: QueryClient) =>
  JSON.parse(
    render(createElement(Probe, { versionId, enabled }), client)
      .replace(/^<pre>|<\/pre>$/g, "")
      .replaceAll("&quot;", '"'),
  ) as Unverified;

describe("useUnverifiedSubgraphs", () => {
  it("lists the read version's subgraphs nobody verified at their digest", () => {
    const client = reading("ver_3", [
      { name: "core", digest: "sha256:1", review: VERIFIED },
      { name: "sales", digest: "sha256:2" },
      {
        name: "support",
        digest: "sha256:3",
        review: {
          ...VERIFIED,
          state: "ONTOLOGY_SUBGRAPH_REVIEW_STATE_CHANGED",
        },
      },
      { name: "old" },
    ]);
    expect(probe("ver_3", true, client)).toEqual({
      state: "known",
      subgraphs: [
        { name: "sales", status: { state: "drafted" } },
        {
          name: "support",
          status: {
            state: "changed",
            byName: "Ada Lovelace",
            at: "2026-12-01T00:00:00Z",
          },
        },
        { name: "old", status: { state: "unverifiable" } },
      ],
    });
  });

  it("knows of none for a whole version, or one every subgraph of is verified", () => {
    expect(probe("ver_3", true, reading("ver_3"))).toEqual({
      state: "known",
      subgraphs: [],
    });
    expect(
      probe(
        "ver_3",
        true,
        reading("ver_3", [
          { name: "core", digest: "sha256:1", review: VERIFIED },
        ]),
      ),
    ).toEqual({ state: "known", subgraphs: [] });
  });

  it("is loading while a version asked for is read", () => {
    expect(probe("ver_3", true)).toEqual({ state: "loading" });
  });

  it("knows of none, reading nothing, until it is asked, or with no version", () => {
    expect(probe("ver_3", false)).toEqual({ state: "known", subgraphs: [] });
    expect(probe("", true)).toEqual({ state: "known", subgraphs: [] });
    // Not asked, a version the page already read still says what it holds.
    const client = reading("ver_3", [{ name: "sales", digest: "sha256:2" }]);
    expect(probe("ver_3", false, client)).toEqual({
      state: "known",
      subgraphs: [{ name: "sales", status: { state: "drafted" } }],
    });
  });

  it("knows of none when the version can't be read: the warning never blocks", () => {
    // A failed read stays failed on mount, as it is once its retries end.
    const client = new QueryClient({
      defaultOptions: { queries: { retryOnMount: false } },
    });
    const key = ontologyQueries.version("ws_1", "ont_1", "ver_3").queryKey;
    client
      .getQueryCache()
      .build(client, { queryKey: key })
      .setState({ status: "error", error: new Error("gone"), data: undefined });
    expect(probe("ver_3", true, client)).toEqual({
      state: "known",
      subgraphs: [],
    });
  });
});

describe("UnverifiedWarning", () => {
  const warn = (unverified: Unverified) =>
    render(createElement(UnverifiedWarning, { unverified }));

  it("says it checks while the version is read", () => {
    const html = warn({ state: "loading" });
    expect(html).toContain('role="status"');
    expect(html).toContain("Checking its subgraphs…");
  });

  it("says nothing when every subgraph is verified", () => {
    expect(warn({ state: "known", subgraphs: [] })).toBe("");
  });

  it("names one unverified subgraph, with its status, and that it can go on", () => {
    const html = warn({
      state: "known",
      subgraphs: [{ name: "sales", status: { state: "drafted" } }],
    });
    expect(html).toContain('role="note" aria-label="Unverified subgraphs"');
    expect(html).toContain("sales isn’t verified");
    expect(html).toContain(">Drafted<");
    expect(html).toContain(
      "You can make it current anyway. To verify it, check it",
    );
  });

  it("counts several, each with its status", () => {
    const html = warn({
      state: "known",
      subgraphs: [
        {
          name: "support",
          status: { state: "changed", byName: "Ada", at: null },
        },
        { name: "old", status: { state: "unverifiable" } },
      ],
    });
    expect(html).toContain("2 subgraphs aren’t verified");
    expect(html).toContain(">Changed since verified<");
    expect(html).toContain(">Not verifiable<");
    expect(html).toContain("To verify them, check each");
  });
});

describe("useMakeCurrentConfirm", () => {
  function Button({ versionId }: { versionId: string }) {
    const confirm = useMakeCurrentConfirm(versionId, "Make version 3 current?");
    return createElement(
      "p",
      null,
      `checking:${confirm.checking}`,
      confirm.dialog || null,
    );
  }

  it("reads nothing and shows no dialog until it is asked", () => {
    // Even with unverified subgraphs in the cache: nothing until a click.
    const client = reading("ver_3", [{ name: "sales", digest: "sha256:2" }]);
    expect(render(createElement(Button, { versionId: "ver_3" }), client)).toBe(
      "<p>checking:false</p>",
    );
    expect(
      client
        .getQueryCache()
        .findAll()
        .every((q) => q.state.fetchStatus === "idle"),
    ).toBe(true);
  });
});
