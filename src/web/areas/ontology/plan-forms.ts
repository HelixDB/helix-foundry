import type * as wfe from "../../../shared/wfe";
import {
  eventsConfig,
  eventsTable,
  isEventSource,
  piecesSet,
} from "../data/model";
import { andList, fileRead, readKindOf, setLabel } from "../documents/model";
import type { FinishedBase } from "./finished-base";
import {
  expandPlan,
  sourceKey,
  validatePlanDraft,
  type BaseSubgraph,
  type PlanProblem,
} from "./plan-model";
import type * as subgraphs from "./subgraphs";

// What the pages that start a subgraph plan decide (contract 4.49.0, wfe.ts
// "Ontology: subgraphs"): which of Generate's modes apply to the ontology,
// the sources a plan can name, the one-subgraph plans of Add and Redraft
// and what they check, the advice on planning for a goal, and where a
// planning generation's page goes. Pure: nothing here reads the network,
// storage or the clock.

// ---------------------------------------------------------------- Generate's modes

/**
 * How Generate drafts: the whole ontology at once (`draft`), a plan the
 * agent proposes for an ontology with no finished version (`plan`), or one
 * subgraph added to, or redrafted in, a split one (`add`, `redraft`).
 */
export type GenerateMode = "draft" | "plan" | "add" | "redraft";

/**
 * Which modes Generate offers, by the ontology's newest finished
 * version (FinishedBase): none while the deployment doesn't draft subgraphs
 * (`off`, also for a grantee, who isn't told), nothing yet while the
 * versions are read (`loading`); One draft or Plan subgraphs with no
 * finished version (`first`); with a split one, One draft, Add or Redraft
 * (`split`); with an unsplit one, Plan subgraphs disabled until it is split
 * (`unsplit`).
 */
export type GenerateModes =
  | { kind: "off" }
  | { kind: "loading" }
  | { kind: "first" }
  | { kind: "unsplit"; versionId: string }
  | { kind: "split"; versionId: string };

/**
 * Why a plan doesn't start from the ontology's newest version: that one, or
 * several, stopped before they finished. Undefined when none did.
 *
 * @example
 * stoppedText({ version: { id: "a", version: 2 }, stopped: [{ id: "b", version: 3 }] });
 * // "Version 3 stopped before it finished, so this builds on version 2, the newest finished one."
 * stoppedText({ version: null, stopped: [{ id: "a", version: 1 }] });
 * // "Version 1 stopped before it finished, so a plan starts from your sources, as a first draft does."
 */
export function stoppedText({
  version,
  stopped,
}: FinishedBase): string | undefined {
  if (!stopped.length) return undefined;
  const numbers = stopped.map((v) => String(v.version || 0)).reverse();
  return `${numbers.length > 1 ? "Versions" : "Version"} ${andList(numbers)} stopped before ${numbers.length > 1 ? "they" : "it"} finished, so ${
    version
      ? `this builds on version ${version.version || 0}, the newest finished one`
      : "a plan starts from your sources, as a first draft does"
  }.`;
}

/**
 * Generate's modes for an ontology (GenerateModes): `subgraphPlans` is the
 * ontology list's flag, `base` its FinishedBase (undefined while read).
 *
 * @example
 * generateModes(true, { version: null, stopped: [] }); // { kind: "first" }
 * generateModes(true, { version: { id: "v", subgraphs: [{ name: "core" }] }, stopped: [] }); // { kind: "split", versionId: "v" }
 * generateModes(false, undefined); // { kind: "off" }
 */
export function generateModes(
  subgraphPlans: boolean | undefined,
  base: FinishedBase | undefined,
): GenerateModes {
  if (!subgraphPlans) return { kind: "off" };
  if (!base) return { kind: "loading" };
  if (!base.version) return { kind: "first" };
  return {
    kind: base.version.subgraphs?.length ? "split" : "unsplit",
    versionId: base.version.id,
  };
}

/** What each mode is called on Generate's control. */
export const MODE_WORDS: Record<GenerateMode, string> = {
  draft: "One draft",
  plan: "Plan subgraphs",
  add: "Add a subgraph",
  redraft: "Redraft a subgraph",
};

/**
 * The modes Generate's control lists, in order, each with whether it can
 * be chosen (Plan subgraphs over an unsplit version can't). None where it
 * shows no control (`off`, `loading`).
 *
 * @example
 * modeChoices({ kind: "unsplit", versionId: "v" });
 * // [{ mode: "draft", disabled: false }, { mode: "plan", disabled: true }]
 */
export function modeChoices(
  modes: GenerateModes,
): { mode: GenerateMode; disabled: boolean }[] {
  switch (modes.kind) {
    case "off":
    case "loading":
      return [];
    case "first":
      return [
        { mode: "draft", disabled: false },
        { mode: "plan", disabled: false },
      ];
    case "unsplit":
      return [
        { mode: "draft", disabled: false },
        { mode: "plan", disabled: true },
      ];
    case "split":
      return [
        { mode: "draft", disabled: false },
        { mode: "add", disabled: false },
        { mode: "redraft", disabled: false },
      ];
  }
}

/**
 * The mode Generate shows: the one asked for (`?mode=`) while it can be
 * chosen, else One draft.
 *
 * @example
 * modeOf("add", { kind: "split", versionId: "v" }); // "add"
 * modeOf("add", { kind: "first" }); // "draft"
 * modeOf("plan", { kind: "unsplit", versionId: "v" }); // "draft"
 */
export function modeOf(
  asked: string | null,
  modes: GenerateModes,
): GenerateMode {
  const found = modeChoices(modes).find((c) => c.mode === asked);
  return found && !found.disabled ? found.mode : "draft";
}

// ---------------------------------------------------------------- Sources

/**
 * One source a plan can name, as its source grid lists it: the reference a
 * plan sends, its identity (sourceKey), the row's words and the group it
 * shows under (a connection, API sources, a set's files, document sets).
 * `gone`: a source a plan named that the workspace no longer offers, kept
 * so it can be taken out.
 */
export type SourceOption = {
  key: string;
  ref: wfe.PlanSourceRef;
  label: string;
  group: string;
  detail?: string;
  gone?: true;
};

/** What the sources a plan can name are read from (sample ones left out by the caller). */
export type SourceFacts = {
  connectors: readonly wfe.Connector[];
  sets: readonly wfe.FoundryDocumentSet[];
  documents: readonly wfe.FoundryDocument[];
};

const count = (n: number, one: string, many = one + "s") =>
  `${n.toLocaleString("en")} ${n === 1 ? one : many}`;

/**
 * Every source a plan can name, in the grid's order: each synced table of
 * a connection (by connection), each API source as records (once its table
 * has rows) and as documents (once it has a text field and pieces in its
 * set), each table file that has been read (by its set), then each document
 * set that is no API source's own. As GenerateOntology reads them, so the
 * steps' StepInput resolves the same.
 *
 * @example
 * planSourceOptions({
 *   connectors: [{ id: "c", kind: "postgres", name: "Shop", tables: [{ name: "public.orders", rowCount: "3" }] }],
 *   sets: [{ id: "g", name: "General", documents: 2 }],
 *   documents: [],
 * }).map((o) => o.key);
 * // ["table:c\u0000public.orders", "set:g"]
 */
export function planSourceOptions(facts: SourceFacts): SourceOption[] {
  const option = (
    ref: wfe.PlanSourceRef,
    label: string,
    group: string,
    detail?: string,
  ): SourceOption => ({
    key: sourceKey(ref)!,
    ref,
    label,
    group,
    ...(detail ? { detail } : {}),
  });
  const name = (c: wfe.Connector) => c.name || c.kind || c.id;
  const tables = facts.connectors
    .filter((c) => !isEventSource(c.kind || ""))
    .flatMap((c) =>
      (c.tables || [])
        .filter((t) => t.name)
        .map((t) =>
          option(
            { table: { connectorId: c.id, table: t.name } },
            t.name,
            name(c),
            t.rowCount !== undefined && t.rowCount !== ""
              ? count(Number(t.rowCount), "row")
              : undefined,
          ),
        ),
    );
  const events = facts.connectors
    .filter((c) => isEventSource(c.kind || ""))
    .flatMap((c) => [
      ...(Number(eventsTable(c)?.rowCount || 0) > 0
        ? [
            option(
              {
                eventSource: {
                  connectorId: c.id,
                  mode: "FOUNDRY_EVENT_SOURCE_MODE_STRUCTURED",
                },
              },
              `${name(c)} as records`,
              "API sources",
              count(Number(eventsTable(c)!.rowCount), "record"),
            ),
          ]
        : []),
      ...(eventsConfig(c).textField &&
      (piecesSet(facts.sets, c.id)?.documents || 0) > 0
        ? [
            option(
              {
                eventSource: {
                  connectorId: c.id,
                  mode: "FOUNDRY_EVENT_SOURCE_MODE_EXTRACTION",
                },
              },
              `${name(c)} as documents`,
              "API sources",
              count(piecesSet(facts.sets, c.id)!.documents!, "document"),
            ),
          ]
        : []),
    ]);
  const own = facts.sets.filter(
    (s) => !isEventSource(s.connector?.connectorKind || ""),
  );
  const files = own.flatMap((s) =>
    facts.documents.flatMap((d) => {
      if (d.setId !== s.id || readKindOf(d) !== "table") return [];
      const read = fileRead(d);
      return read.state === "ready"
        ? [
            option(
              { file: d.id },
              d.name || d.id,
              `Files in ${setLabel(s)}`,
              read.rows === undefined ? undefined : count(read.rows, "row"),
            ),
          ]
        : [];
    }),
  );
  const sets = own.map((s) =>
    option(
      { set: s.id },
      setLabel(s),
      "Document sets",
      count(s.documents || 0, "document"),
    ),
  );
  return [...tables, ...events, ...files, ...sets];
}

/**
 * The grid's rows: `options`, then each source of `named` they don't hold
 * (one a plan or a version names that the workspace no longer offers), as
 * gone, under "No longer available", so it can be unticked. A reference
 * that holds no source is dropped.
 *
 * @example
 * withNamed([], [{ table: { connectorId: "x", table: "old" } }]).map((o) => [o.label, o.gone]);
 * // [["old", true]]
 */
export function withNamed(
  options: readonly SourceOption[],
  named: readonly wfe.PlanSourceRef[],
): SourceOption[] {
  const known = new Set(options.map((o) => o.key)),
    gone: SourceOption[] = [];
  for (const ref of named) {
    const key = sourceKey(ref);
    if (key === null || known.has(key)) continue;
    known.add(key);
    gone.push({
      key,
      ref,
      label:
        ref.table?.table ||
        ref.file ||
        ref.set ||
        ref.eventSource?.connectorId ||
        key,
      group: "No longer available",
      gone: true,
    });
  }
  return [...options, ...gone];
}

// ---------------------------------------------------------------- Add and Redraft

/**
 * Add a subgraph or Redraft a subgraph, as its form holds it: a new
 * subgraph's name, description and uses, or the subgraph redrafted and
 * whether those using it are redrafted after it; either with a goal (what
 * to draft or change) and its sources.
 */
export type SubgraphForm =
  | {
      kind: "add";
      name: string;
      description: string;
      uses: readonly string[];
      goal: string;
      sources: readonly wfe.PlanSourceRef[];
    }
  | {
      kind: "redraft";
      subgraph: string;
      includeDependents: boolean;
      goal: string;
      sources: readonly wfe.PlanSourceRef[];
    };

/**
 * The one-entry plan a form makes over `base` (the newest finished version's
 * subgraphs, planBaseOf): a new subgraph drafted, or one redrafted, which
 * keeps its description and uses as the version has them. Names and goal
 * trimmed; an empty goal is left out.
 *
 * @example
 * subgraphPlanDraft({ kind: "add", name: " sales ", description: "Orders.", uses: ["core"], goal: "", sources: [] }, []);
 * // { entries: [{ name: "sales", description: "Orders.", uses: ["core"], sources: [], mode: "draft" }] }
 */
export function subgraphPlanDraft(
  form: SubgraphForm,
  base: readonly BaseSubgraph[],
): wfe.DraftPlan {
  const goal = form.goal.trim();
  const entry: wfe.PlanEntry =
    form.kind === "add"
      ? {
          name: form.name.trim(),
          description: form.description.trim(),
          uses: [...form.uses],
          sources: [...form.sources],
          mode: "draft",
        }
      : ((own) => ({
          name: form.subgraph,
          description: own?.description ?? "",
          uses: [...(own?.uses ?? [])],
          sources: [...form.sources],
          mode: "redraft",
        }))(base.find((s) => s.name === form.subgraph));
  return {
    ...(goal ? { goal } : {}),
    entries: [entry],
    ...(form.kind === "redraft" && form.includeDependents
      ? { includeDependents: true }
      : {}),
  };
}

/**
 * What a form's plan would be refused for, in the WFE's words, each beside
 * what it is about: the backend's checks of a plan made over `base`
 * (expanded with its dependents first). The caps a stored plan is held to
 * aren't known before it exists: the WFE checks them. A new subgraph also
 * needs a description, which the form asks for before it sends.
 *
 * @example
 * subgraphFormProblems({ kind: "add", name: "sales", description: "", uses: [], goal: "", sources: [{ set: "g" }] }, [])
 *   .map((p) => p.message);
 * // ["this ontology isn't split into subgraphs yet: split it on the version's Subgraphs tab first", "Say what sales holds."]
 */
export function subgraphFormProblems(
  form: SubgraphForm,
  base: readonly BaseSubgraph[],
): PlanProblem[] {
  const plan = expandPlan(subgraphPlanDraft(form, base), base);
  // A blank description is the form's to say: a new subgraph's in its own
  // words below, and a redraft's only when its subgraph is gone, which the
  // name's problem already says.
  const blank = !plan.entries[0]?.description;
  const problems = validatePlanDraft(plan, base, {}).filter(
    (p) => !(blank && p.entry === 0 && p.field === "description"),
  );
  if (form.kind === "add" && blank)
    problems.push({
      entry: 0,
      field: "description",
      message: `Say what ${form.name.trim() || "the subgraph"} holds.`,
    });
  return problems;
}

/**
 * The subgraphs a redraft of `name` redrafts after it (includeDependents):
 * those of `base` that use it, directly or through others, in the order
 * the backend drafts them.
 *
 * @example
 * // base: core; sales uses core; support uses sales.
 * redraftedAfter("core", base); // ["sales", "support"]
 */
export function redraftedAfter(
  name: string,
  base: readonly BaseSubgraph[],
): string[] {
  return expandPlan(
    {
      entries: [
        {
          name,
          description: "",
          uses: [],
          sources: [],
          mode: "redraft",
        },
      ],
      includeDependents: true,
    },
    base,
  )
    .entries.slice(1)
    .map((e) => e.name);
}

/**
 * What other subgraphs read of `name` in a split version: the types it
 * exports, and the subgraphs that use it. A scoped redraft may only add to
 * that, so the Redraft form says it.
 *
 * @example
 * redraftReads(layout, "core"); // "billing reads Contract and Customer of core."
 * redraftReads(layout, "billing"); // "No other subgraph reads billing."
 */
export function redraftReads(layout: subgraphs.Layout, name: string): string {
  const all = layout.kind === "split" ? layout.subgraphs : [],
    exports = all.find((s) => s.name === name)?.exports ?? [],
    readers = all.filter((s) => s.uses.includes(name)).map((s) => s.name);
  if (!readers.length) return `No other subgraph reads ${name}.`;
  return `${andList(readers)} ${readers.length === 1 ? "reads" : "read"} ${
    exports.length ? andList([...exports].sort()) : "nothing it exports"
  } of ${name}.`;
}

/** What a scoped redraft can't do, said wherever one starts. */
export const REDRAFT_LIMIT =
  "Changes to what other subgraphs read need One draft on the whole ontology.";

/** The review decisions a redraft may drop (M12), said before it starts. */
export const REDRAFT_DECISIONS =
  "Review decisions on types this redraft renames or removes are dropped when the new version is made current.";

// ---------------------------------------------------------------- Advice

/**
 * The advice asked for a goal over a draft's sources (Generate's or the
 * wizard's request), or null without a goal: the WFE wants one, and
 * there's nothing to advise on. With no connector chosen the WFE reads
 * every connection: the advice has no way to say none.
 *
 * @example
 * adviceRequest("  Sales and support ", { noConnectors: true, documentSetIds: ["g"] });
 * // { goal: "Sales and support", connectorIds: [], documentSetIds: ["g"], eventSources: [] }
 * adviceRequest(" ", { noConnectors: true, documentSetIds: [] }); // null
 */
export function adviceRequest(
  goal: string,
  sources: Pick<
    wfe.GenerateOntologyRequest,
    "connectorIds" | "documentSetIds" | "eventSources"
  > | null,
): wfe.AdviseOntologyPlanRequest | null {
  const trimmed = goal.trim();
  if (!trimmed || !sources) return null;
  return {
    goal: trimmed,
    connectorIds: [...(sources.connectorIds || [])],
    documentSetIds: [...(sources.documentSetIds || [])],
    eventSources: [...(sources.eventSources || [])],
  };
}

/**
 * The advice's callout, only when it suggests planning: its reason, the
 * one sentence the WFE's model writes naming the domains the goal spans
 * (shown as written, ending in one stop), then what planning does. Null
 * for one draft, or a plan with no reason.
 *
 * @example
 * adviceText({ suggest: "ONTOLOGY_PLAN_SUGGESTION_PLAN", reason: "The goal spans sales, support and staffing." });
 * // "The goal spans sales, support and staffing. Planning subgraphs first drafts each part on its own."
 * adviceText({ suggest: "ONTOLOGY_PLAN_SUGGESTION_ONE_DRAFT" }); // null
 */
export function adviceText(advice: wfe.PlanAdvice | undefined): string | null {
  if (advice?.suggest !== "ONTOLOGY_PLAN_SUGGESTION_PLAN") return null;
  const reason = advice.reason.trim().replace(/[.!]+$/, "");
  return reason
    ? `${reason}. Planning subgraphs first drafts each part on its own.`
    : null;
}

// ---------------------------------------------------------------- Proposals

/**
 * Where a planning generation's page stands: still proposing (`live`),
 * its plan stored (`plan`: the page goes to it), a split proposal (`split`:
 * its page is the split editor of `versionId`, which reads it), or ended
 * without a plan (`failed` with why, `cancelled`).
 */
export type ProposalState =
  | { kind: "live" }
  | { kind: "plan"; planId: string }
  | { kind: "split"; versionId: string }
  | { kind: "failed"; error: string }
  | { kind: "cancelled" };

/**
 * A planning generation's state (ProposalState), or null for any other
 * generation. A failure says the WFE's error, else the result's
 * (`failedWith`, the proposal's own failure), else that none was given.
 *
 * @example
 * proposalState({ id: "g", status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED", propose: { kind: "draft", proposedPlanId: "p" } });
 * // { kind: "plan", planId: "p" }
 * proposalState({ id: "g", status: "ONTOLOGY_GENERATION_STATUS_RUNNING" }); // null
 */
export function proposalState(
  g: Pick<wfe.OntologyGeneration, "status" | "error" | "propose">,
  failedWith?: string,
): ProposalState | null {
  const p = g.propose;
  if (!p) return null;
  if (p.kind === "split")
    return p.versionId
      ? { kind: "split", versionId: p.versionId }
      : { kind: "failed", error: "This proposal names no version." };
  if (p.proposedPlanId) return { kind: "plan", planId: p.proposedPlanId };
  switch (g.status) {
    case "ONTOLOGY_GENERATION_STATUS_SUCCEEDED":
      return { kind: "failed", error: "The agent stored no plan." };
    case "ONTOLOGY_GENERATION_STATUS_FAILED":
      return {
        kind: "failed",
        error: g.error || failedWith || "The agent stopped without saying why.",
      };
    case "ONTOLOGY_GENERATION_STATUS_CANCELLED":
      return { kind: "cancelled" };
    default:
      return { kind: "live" };
  }
}
