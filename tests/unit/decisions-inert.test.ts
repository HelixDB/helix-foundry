import { Suspense, createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it } from "vitest";
import { FindingList } from "@/web/areas/decisions/list";
import { Segments } from "@/web/areas/decisions/hunt";
import { Words } from "@/web/areas/decisions/proof";
import { parseFindingResponse } from "@/web/areas/decisions/model";
import { decisionsShell } from "@/web/areas/decisions/shell";

// Text the data can carry (an entity's name, a value's words, a goal's name)
// reaches the page as text: it is escaped wherever a finding is drawn, and
// never becomes an element.

const EVIL = `<img src=x onerror=alert(1)><script>alert(2)</script> [x](javascript:alert(3)) {{slot}}`;
const ESCAPED = "&lt;img src=x onerror=alert(1)&gt;";

const lead = parseFindingResponse({
  finding: {
    fingerprint: "f".repeat(64),
    kind: "FOUNDRY_FINDING_KIND_LEAD",
    family: "FOUNDRY_FINDING_FAMILY_HUNT",
    tab: "FOUNDRY_FINDING_TAB_LEADS",
    status: "FOUNDRY_FINDING_STATUS_NEW",
    origin: "FOUNDRY_FINDING_ORIGIN_SEEDED",
    challenge: "FOUNDRY_FINDING_CHALLENGE_NONE",
    goalId: "g1",
    segments: [
      { text: EVIL },
      { value: { display: EVIL, slot: "n", evidence: "e1", pointer: "/n" } },
    ],
    targets: [{ type: "Company", id: "co1", label: EVIL }],
    loadId: "load_1",
    versionId: "v1",
    runId: "run_1",
    askedOn: "2026-11-01",
    lead: {
      goalId: "g1",
      subject: { type: "Company", id: "co1", label: EVIL },
      criteriaRev: 1,
      alt: 0,
      match: ["c1"],
      gap: ["c2"],
    },
  },
});
if (!lead.ok) throw new Error(lead.failure.detail);

const html = (node: Parameters<typeof renderToStaticMarkup>[0]) =>
  renderToStaticMarkup(
    createElement(MemoryRouter, { initialEntries: ["/"] }, node),
  );
const inert = (markup: string) => {
  expect(markup).toContain(ESCAPED);
  expect(markup).not.toMatch(/<(img|script|a href="javascript)/);
  expect(markup).not.toContain("onerror=alert(1)>");
};

describe("a finding's text is drawn inert", () => {
  it("in a list row: its words, its values, its subject's name and its goal's name", () => {
    const markup = html(
      createElement(FindingList, {
        findings: [lead.value],
        ontologyId: "o1",
        view: {},
        goals: new Map([["g1", EVIL]]),
      }),
    );
    inert(markup);
    // The subject, the words, the value and the goal each carry it once.
    expect(markup.split(ESCAPED)).toHaveLength(5);
  });

  it("in the words of a page and of a hunt's examples", () => {
    inert(html(createElement(Words, { segments: lead.value.base.segments })));
    inert(
      html(createElement(Segments, { segments: lead.value.base.segments })),
    );
  });
});

describe("the Decisions sidebar entry", () => {
  it("loads its list lazily, showing the fallback until it has", async () => {
    // With its module already loaded, the lazy load settles in a tick.
    await import("@/web/areas/decisions/sidebar");
    const entry = decisionsShell.sidebar!.decisions!;
    expect(entry.label).toBe("Decisions");
    expect(
      renderToStaticMarkup(
        createElement(
          Suspense,
          { fallback: "loading" },
          createElement(entry.component),
        ),
      ),
    ).toBe("loading");
    await new Promise((resolve) => setTimeout(resolve, 10));
  });
});
