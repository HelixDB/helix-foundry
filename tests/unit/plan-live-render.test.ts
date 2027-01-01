import { createElement, type ReactElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderToStaticMarkup } from "react-dom/server";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it } from "vitest";
import contracts from "../../mock/fixtures/agent-bundle-contracts.json";
import {
  JobDock,
  generationEnding,
  generationRunning,
} from "@/web/areas/ontology/job-dock";
import { readAgentBundle } from "@/web/areas/ontology/model";
import {
  PlanCallout,
  PlanLiveNote,
  isPlanLive,
} from "@/web/areas/ontology/plan-live";
import { ontologyQueries, planQueries } from "@/web/areas/ontology/queries";
import { InOntology } from "@/web/areas/ontology/scope";
import { SplitEditor } from "@/web/areas/ontology/split-editor";
import { AgentEdit } from "@/web/areas/ontology/version-edit";
import { ApiError } from "@/web/api";
import { WorkspaceContext, type WorkspaceRole } from "@/web/ui";
import type {
  FoundryOntology,
  FoundryOntologyLivePlan,
  OntologyEdit,
  OntologyGeneration,
  OntologyPlan,
  OntologyVersion,
} from "@/shared/wfe";

// An ontology's live subgraph plan where it isn't the page (contract
// 4.49.0): the overview's and the setup's callout, the job dock's card of a
// plan that waits, a plan's proposals and steps in the dock, and the other
// writers (the Edit tab, the split editor) waiting while a plan runs or
// holds.

const render = (
  element: ReactElement,
  {
    role = "owner",
    ontology = { id: "ont_1", name: "Contracts" },
    client = new QueryClient(),
    url = "/",
  }: {
    role?: WorkspaceRole;
    ontology?: FoundryOntology;
    client?: QueryClient;
    url?: string;
  } = {},
) =>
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
        createElement(
          MemoryRouter,
          { initialEntries: [url] },
          createElement(InOntology, { ontology, children: element }),
        ),
      ),
    ),
  );

const entry = (name: string) => ({
  name,
  description: `What ${name} holds.`,
  sources: [{ set: "s" }],
  mode: "draft" as const,
});
const plan = (over: Partial<OntologyPlan>): OntologyPlan =>
  ({
    id: "plan_1",
    state: "running",
    revision: 2,
    createdAt: new Date(Date.now() - 3_600_000).toISOString(),
    plan: { entries: [entry("core"), entry("sales")] },
    steps: [],
    ...over,
  }) as OntologyPlan;
/** A query client holding `p` as its plan's read. */
const holding = (p: OntologyPlan) => {
  const client = new QueryClient();
  client.setQueryData(planQueries.plan("ws_1", "ont_1", p.id).queryKey, {
    plan: p,
  });
  return client;
};

describe("a live plan's callout", () => {
  it("asks for a proposed plan's review, by an owner or admin", () => {
    const live: FoundryOntologyLivePlan = { id: "plan_1", state: "proposed" };
    const html = render(createElement(PlanCallout, { plan: live }), {
      client: holding(plan({ state: "proposed" })),
    });
    expect(html).toContain("Review the subgraph plan");
    expect(html).toContain("2 subgraphs, proposed");
    expect(html).toContain("Nothing is drafted until you confirm it.");
    expect(html).toContain('href="/ontology/ont_1/plans/plan_1"');
    expect(html).toContain(">Review the plan<");
    // A member waits for an owner or admin, and only opens it.
    const member = render(createElement(PlanCallout, { plan: live }), {
      role: "member",
    });
    expect(member).toContain("Proposed. Nothing is drafted until an owner");
    expect(member).toContain(">Open the plan<");
  });

  it("sums a running plan's lanes up, or names its step until it is read", () => {
    const live: FoundryOntologyLivePlan = {
      id: "plan_1",
      state: "running",
      entryName: "sales",
    };
    const read = render(createElement(PlanCallout, { plan: live }), {
      client: holding(
        plan({
          steps: [
            {
              generationId: "g0",
              entry: 0,
              status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
              finished: true,
              resultVersionId: "v1",
            },
            {
              generationId: "g1",
              entry: 1,
              status: "ONTOLOGY_GENERATION_STATUS_RUNNING",
            },
          ],
        }),
      ),
    });
    expect(read).toContain("Drafting subgraphs");
    expect(read).toContain(
      "1 of 2 subgraphs drafted. Drafting sales. The plan runs on its own.",
    );
    expect(render(createElement(PlanCallout, { plan: live }))).toContain(
      "Drafting sales. The plan runs on its own.",
    );
    expect(
      render(
        createElement(PlanCallout, {
          plan: { id: "plan_1", state: "running" },
        }),
      ),
    ).toContain("Each subgraph is drafted in its turn.");
  });

  it("says what a hold says, a stop in the danger tone, and who can continue", () => {
    const live: FoundryOntologyLivePlan = {
      id: "plan_1",
      state: "holding",
      holdReason: "failed",
      entryName: "sales",
    };
    const failed = plan({
      state: "holding",
      holdReason: "failed",
      holdEntry: 1,
      holdDetail: "the model refused",
    });
    const html = render(createElement(PlanCallout, { plan: live }), {
      client: holding(failed),
    });
    expect(html).toContain("The subgraph plan stopped");
    expect(html).toContain("sales failed: the model refused");
    expect(html).toContain('role="alert"');
    expect(html).not.toContain("An owner or admin can continue it.");
    expect(
      render(createElement(PlanCallout, { plan: live }), {
        client: holding(failed),
        role: "member",
      }),
    ).toContain("An owner or admin can continue it.");
    // Until the plan is read, the ontology's summary of the hold.
    const unread = render(
      createElement(PlanCallout, {
        plan: { ...live, holdReason: "review", entryName: "core" },
      }),
    );
    expect(unread).toContain("The subgraph plan is waiting");
    expect(unread).toContain("core is drafted. Review it, then continue.");
  });

  it("shows a refusal that leads with a subgraph's name as the backend wrote it", () => {
    const live: FoundryOntologyLivePlan = {
      id: "plan_1",
      state: "holding",
      holdReason: "refused",
      entryName: "sales",
    };
    const html = render(createElement(PlanCallout, { plan: live }), {
      client: holding(
        plan({
          state: "holding",
          holdReason: "refused",
          holdEntry: 1,
          holdDetail: "sales reads the connector Stripe, which was deleted",
        }),
      ),
    });
    expect(html).toContain(
      "sales reads the connector Stripe, which was deleted.",
    );
    expect(html).not.toContain("Sales reads");
  });

  it("says a running plan asked to pause finishes its step first", () => {
    const html = render(
      createElement(PlanCallout, {
        plan: { id: "plan_1", state: "running" },
      }),
      {
        client: holding(
          plan({
            pauseRequested: true,
            steps: [
              {
                generationId: "g1",
                entry: 1,
                status: "ONTOLOGY_GENERATION_STATUS_RUNNING",
              },
            ],
          }),
        ),
      },
    );
    expect(html).toContain("Pausing the subgraph plan");
    expect(html).toContain("Paused: sales finishes first.");
  });
});

describe("why a write waits for a plan", () => {
  it("links to the plan, or to the ontology until it is known", () => {
    expect(
      render(
        createElement(PlanLiveNote, {
          plan: { id: "plan_1", state: "holding", holdReason: "review" },
        }),
      ),
    ).toContain(
      'A subgraph plan is running: <a href="/ontology/ont_1/plans/plan_1" data-discover="true">open it</a>.',
    );
    expect(render(createElement(PlanLiveNote, { plan: undefined }))).toContain(
      '<a href="/ontology/ont_1" data-discover="true">open it</a>',
    );
  });

  it("tells the WFE's refusal by its reason, never its words", () => {
    expect(
      isPlanLive(
        new ApiError("a subgraph plan is running", 400, 9, [
          { reason: "FOUNDRY_SUBGRAPH_PLAN_LIVE" },
        ]),
      ),
    ).toBe(true);
    expect(
      isPlanLive(new ApiError("a subgraph plan is running on this", 400, 9)),
    ).toBe(false);
    expect(isPlanLive(new Error("offline"))).toBe(false);
  });

  const WHOLE = {
    id: "ver_1",
    version: 1,
    format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
    definition: { ...contracts },
  } satisfies OntologyVersion;
  const whole = readAgentBundle(WHOLE.definition);
  const running: FoundryOntology = {
    id: "ont_1",
    name: "Contracts",
    livePlan: { id: "plan_1", state: "running", entryName: "core" },
  };

  it("keeps the Edit tab's Preview and Create off while a plan runs or holds", () => {
    const tab = (ontology: FoundryOntology) =>
      render(
        createElement(AgentEdit, {
          bundle: whole,
          version: WHOLE,
          edits: [{ remove: { itemId: "rule.invoiced" } }] as OntologyEdit[],
          setEdits: () => {},
          run: null,
          setRun: () => {},
          tryBase: null,
          setTryBase: () => {},
        }),
        { ontology },
      );
    const html = tab(running);
    expect(html).toContain(
      '<a href="/ontology/ont_1/plans/plan_1" data-discover="true">open it</a>',
    );
    expect(html).toMatch(
      /<button[^>]*disabled=""[^>]*>Preview edits<\/button>/,
    );
    expect(html).toMatch(
      /<button[^>]*disabled=""[^>]*>Create version<\/button>/,
    );
    // A proposed plan writes nothing yet: nothing waits for it.
    const proposed = tab({
      ...running,
      livePlan: { id: "plan_1", state: "proposed" },
    });
    expect(proposed).not.toContain("A subgraph plan is running");
    expect(proposed).not.toMatch(
      /<button[^>]*disabled=""[^>]*>Preview edits<\/button>/,
    );
  });

  it("keeps the split editor's Check and Propose with the agent off while a plan runs or holds", () => {
    const editor = (ontology: FoundryOntology) =>
      render(
        createElement(SplitEditor, {
          bundle: whole,
          version: WHOLE,
          sources: {
            key: "",
            resolve: () => undefined,
            member: () => ({ name: "", detail: "" }),
          } as never,
          draft: null,
          setDraft: () => {},
          run: null,
          setRun: () => {},
          editsStaged: false,
          onClose: () => {},
        }),
        { ontology },
      );
    const html = editor({
      ...running,
      livePlan: {
        id: "plan_1",
        state: "holding",
        holdReason: "review",
        entryName: "core",
      },
    });
    expect(html).toContain(
      '<a href="/ontology/ont_1/plans/plan_1" data-discover="true">open it</a>',
    );
    expect(html).toMatch(/<button[^>]*disabled=""[^>]*>Check<\/button>/);
    expect(html).toMatch(
      /<button(?=[^>]*disabled="")(?=[^>]*title="A subgraph plan is running: open it\.")[^>]*>/,
    );
    expect(editor({ id: "ont_1", name: "Contracts" })).not.toContain(
      "A subgraph plan is running",
    );
  });
});

describe("a plan in the job dock", () => {
  const g = (over: Partial<OntologyGeneration>): OntologyGeneration => ({
    id: "gen_1",
    status: "ONTOLOGY_GENERATION_STATUS_RUNNING",
    ...over,
  });

  it("says what each kind of generation is doing", () => {
    expect(generationRunning(g({ propose: { kind: "draft" } }))).toBe(
      "Proposing subgraphs",
    );
    expect(generationRunning(g({ propose: { kind: "split" } }))).toBe(
      "Proposing a split into subgraphs",
    );
    expect(
      generationRunning(g({ planStep: { mode: "draft", subgraph: "core" } })),
    ).toBe("Drafting “core”");
    expect(
      generationRunning(g({ planStep: { mode: "redraft", subgraph: "core" } })),
    ).toBe("Redrafting “core”");
    expect(
      generationRunning(
        g({
          planStep: { mode: "exports", subgraph: "core" },
          revision: { dryRun: false },
        }),
      ),
    ).toBe("Adding exports to “core”");
    expect(generationRunning(g({ planStep: {} }))).toBe("Drafting a subgraph");
    expect(
      generationRunning(g({ revision: { dryRun: false, split: true } })),
    ).toBe("Splitting into subgraphs");
    expect(generationRunning(g({ revision: { dryRun: true } }))).toBe(
      "Creating an edited version",
    );
    expect(generationRunning(g({ title: "Late orders" }))).toBe(
      "Drafting “Late orders”",
    );
    expect(generationRunning(g({}))).toBe("Drafting an ontology");
  });

  it("ends a proposal at its plan or split, or at its page when it failed", () => {
    const ended = (over: Partial<OntologyGeneration>) =>
      generationEnding(g(over), "ont_1");
    expect(
      ended({
        status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
        propose: { kind: "draft", proposedPlanId: "plan_1" },
      }),
    ).toEqual({
      tone: "done",
      title: "Subgraph plan ready to review",
      go: "/ontology/ont_1/plans/plan_1",
      label: "Review it",
    });
    expect(
      ended({
        status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
        propose: { kind: "split", versionId: "ver_1" },
      }),
    ).toEqual({
      tone: "done",
      title: "Split proposal ready",
      go: "/ontology/ont_1/versions/ver_1?tab=subgraphs&split=edit&proposal=gen_1",
      label: "Review it",
    });
    // A plan the WFE didn't name yet: its proposal's page.
    expect(
      ended({
        status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
        propose: { kind: "draft" },
      })?.go,
    ).toBe("/ontology/ont_1/generations/gen_1");
    expect(
      ended({
        status: "ONTOLOGY_GENERATION_STATUS_FAILED",
        propose: { kind: "draft" },
      }),
    ).toEqual({
      tone: "failed",
      title: "The proposal failed",
      go: "/ontology/ont_1/generations/gen_1",
      label: "See why",
    });
    expect(ended({ propose: { kind: "draft" } })).toBeNull();
  });

  it("ends a step at its plan, and one that asks at its questions", () => {
    const ended = (over: Partial<OntologyGeneration>) =>
      generationEnding(g(over), "ont_1");
    const step = { planId: "plan_1", mode: "draft" as const, subgraph: "core" };
    expect(
      ended({ status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED", planStep: step }),
    ).toEqual({
      tone: "done",
      title: "“core” drafted",
      go: "/ontology/ont_1/plans/plan_1",
      label: "Open the plan",
    });
    expect(
      ended({ status: "ONTOLOGY_GENERATION_STATUS_FAILED", planStep: step }),
    ).toMatchObject({ tone: "failed", title: "“core” didn’t draft" });
    expect(
      ended({
        status: "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT",
        planStep: step,
      }),
    ).toEqual({
      tone: "done",
      title: "“core” has questions for you",
      go: "/ontology/ont_1/generations/gen_1",
      label: "Answer them",
    });
    // A step that lost its plan's id ends at its page.
    expect(
      ended({ status: "ONTOLOGY_GENERATION_STATUS_CANCELLED", planStep: {} }),
    ).toMatchObject({
      title: "A subgraph didn’t draft",
      go: "/ontology/ont_1/generations/gen_1",
    });
  });

  const withList = (ontologies: FoundryOntology[]) => {
    const client = new QueryClient();
    client.setQueryData(ontologyQueries.list("ws_1").queryKey, { ontologies });
    return client;
  };
  const waiting: FoundryOntology = {
    id: "ont_2",
    name: "Sales graph",
    livePlan: {
      id: "plan_9",
      state: "holding",
      holdReason: "ceiling",
      entryName: "sales",
    },
  };

  it("shows a plan that waits for a person, from the cached ontology list", () => {
    const html = render(createElement(JobDock), {
      client: withList([
        waiting,
        {
          id: "ont_3",
          name: "Running",
          livePlan: { id: "plan_3", state: "running" },
        },
        { id: "ont_4", name: "None" },
      ]),
    });
    expect(html).toContain('aria-label="Jobs in progress"');
    expect(html).toContain("A subgraph plan is waiting");
    expect(html).toContain("Sales graph");
    expect(html).toContain("It has used more AI than it was expected to.");
    expect(html).toContain('href="/ontology/ont_2/plans/plan_9"');
    expect(html).not.toContain("plan_3");
    expect(html).toContain('aria-label="Dismiss A subgraph plan is waiting"');
  });

  it("shows nothing on the plan's own page, or with nothing waiting", () => {
    expect(
      render(createElement(JobDock), {
        client: withList([waiting]),
        url: "/ontology/ont_2/plans/plan_9",
      }),
    ).toBe("");
    expect(render(createElement(JobDock), { client: withList([]) })).toBe("");
    expect(render(createElement(JobDock))).toBe("");
  });
});
