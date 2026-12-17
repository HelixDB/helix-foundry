import type {
  AgentBundleDefinition,
  OntologyPartition,
  PlanEntry,
  PlanSourceRef,
  PlanStepMode,
  PlanWanted,
} from "../../src/shared/wfe";
import {
  mappingSource,
  readAgentBundle,
  type AgentBundle,
} from "../../src/web/areas/ontology/model";
import * as subgraphs from "../../src/web/areas/ontology/subgraphs";
import { splitDefinition } from "./ontology-revise";

// The version a subgraph plan's step makes in the mock (./ontology.ts runs
// the step as a generation; ./ontology-plans.ts runs the plan). The mock's
// agent drafts no turn: a step's version is made of what the mock can draw.
//
// - A redraft keeps its base as it is: the mock's agent finds nothing to
//   change in a subgraph. A step carrying a stopped one on does the same
//   when its base declares its subgraph, and drafts it as below when not.
// - An exports step (a revision adding what a step wanted) cuts its base
//   by the partition it was queued with (exportsPartition).
// - In a plan made over no version, a step drafts the sources of every new
//   subgraph up to its own (./ontology-agent.ts draftFromTables), and cuts
//   the draft into those subgraphs: a type stays where the base has it,
//   else goes to the first subgraph holding the source its mapping reads
//   (a type only documents fill, to the first holding one of the sets),
//   else to the step's.
// - Over a version the plan didn't draft (Add a subgraph), the base gains
//   the new subgraph, holding nothing yet.
//
// Where the cut crosses subgraphs, the mock's agent exports the types and
// adds the uses its links and lookups need, which a scoped turn would ask
// for instead (exports_wanted). A cut it still can't make fails the step.

/** What a step's version is made from. */
export type StepVersionInput = {
  // The version it builds on (the plan's head); undefined for none.
  head: { id: string; definition: Record<string, unknown> } | undefined;
  entries: readonly PlanEntry[];
  entry: number;
  mode: PlanStepMode;
  // The plan was made over no version: its steps draft its sources.
  fromScratch: boolean;
  // The mock's draft of these entries' sources.
  draft: (entries: readonly PlanEntry[]) => AgentBundleDefinition;
  // The agent's id for what a source names (a table's src_, a file's or a
  // set's id), as mappings and routes name it.
  agentId: (ref: PlanSourceRef) => string | undefined;
  // An exports step's partition of its head (exportsPartition).
  partition?: OntologyPartition;
};

const FIX_ROUNDS = 24;

/** A step's new definition, or why the step fails. */
export function stepDefinition(
  input: StepVersionInput,
): { definition: Record<string, unknown> } | { error: string } {
  const { head, entries, entry, mode } = input,
    own = entries[entry];
  if (!own) return { error: "internal: this step names no entry of its plan" };
  if (mode === "exports") {
    if (!head) return { error: "the base version of this step can't be read" };
    if (!input.partition)
      return { error: "internal: an exports step carries no partition" };
    return cut(head.definition, structuredClone(input.partition), own.name);
  }
  const declared =
    !!head &&
    subgraphs
      .subgraphsOf(readAgentBundle(head.definition).layout)
      .some((s) => s.name === own.name);
  if (mode === "redraft" || (mode === "continue" && declared)) {
    if (!head) return { error: "the base version of this step can't be read" };
    return {
      definition: {
        ...structuredClone(head.definition),
        parent_version_id: head.id,
      },
    };
  }
  if (!input.fromScratch) {
    if (!head) return { error: "the base version of this step can't be read" };
    const layout = readAgentBundle(head.definition).layout;
    if (layout.kind !== "split")
      return { error: "the base version of this step isn't split" };
    const partition = subgraphs.planOf(layout);
    partition.subgraphs[own.name] = {
      description: own.description,
      ...(own.uses?.length ? { uses: [...own.uses] } : {}),
    };
    return cut(head.definition, partition, own.name);
  }
  // Every new subgraph so far, in the plan's order.
  const drafted = entries.slice(0, entry + 1).filter((e) => e.mode === "draft"),
    names = new Set(drafted.map((e) => e.name));
  const definition = input.draft(drafted) as Record<string, unknown>;
  const bundle = readAgentBundle(definition),
    headLayout = head ? readAgentBundle(head.definition).layout : undefined;
  const kept =
    headLayout?.kind === "split" ? headLayout.homes.types : new Map();
  const holder = (id: string | undefined) =>
    id === undefined
      ? undefined
      : drafted.find((e) => e.sources.some((s) => input.agentId(s) === id))
          ?.name;
  const homes = new Map<string, string>();
  const mappings = bundle.mappings.ok ? bundle.mappings.value : [];
  for (const m of mappings) {
    const home = holder(mappingSource(mappings, m));
    for (const b of m.bindings)
      if (b.missing === "create" && home && !homes.has(b.type))
        homes.set(b.type, home);
  }
  for (const r of bundle.routes.ok ? bundle.routes.value : []) {
    const home =
      r.documents.kind === "sets"
        ? r.documents.ids.map(holder).find((h) => h !== undefined)
        : undefined;
    for (const t of r.types)
      if (home && !homes.has(t.name)) homes.set(t.name, home);
  }
  const types = bundle.ontology.ok ? bundle.ontology.value.types : [];
  const partition: OntologyPartition = {
    subgraphs: Object.fromEntries(
      drafted.map((e) => [
        e.name,
        {
          description: e.description,
          ...(e.uses?.length
            ? { uses: e.uses.filter((u) => names.has(u)) }
            : {}),
        },
      ]),
    ),
    homes: {
      types: Object.fromEntries(
        types.map((t) => {
          const was = kept.get(t.name);
          return [
            t.name,
            was && names.has(was) ? was : (homes.get(t.name) ?? own.name),
          ];
        }),
      ),
    },
  };
  return cut(definition, partition, own.name);
}

/**
 * Adds to `partition`, in place, the exports and uses its crossings over
 * `bundle` need (a link's end another subgraph doesn't export, a link or
 * lookup into a subgraph it doesn't use), as many rounds as that takes. A
 * crossing no export or use clears (a use that would close a loop) stays.
 */
export function addCrossings(
  bundle: AgentBundle,
  partition: OntologyPartition,
) {
  const add = (subgraph: string, key: "uses" | "exports", value: string) => {
    const s = partition.subgraphs[subgraph];
    if (!s || subgraph === value) return false;
    const list = (s[key] ||= []);
    if (list.includes(value)) return false;
    list.push(value);
    return true;
  };
  for (let round = 0; round < FIX_ROUNDS; round++) {
    const problems = subgraphs.explainPlan(bundle, partition);
    if (!problems.length) break;
    let fixed = false;
    for (const { detail: d } of problems) {
      if (d.boundary === "end_not_exported")
        fixed = add(d.other, "exports", d.type) || fixed;
      else if (d.boundary === "link_unbridged")
        fixed = add(d.user, "uses", d.use) || fixed;
      else if ("hidden" in d)
        fixed =
          (d.hidden.kind === "unexported"
            ? add(d.hidden.other, "exports", d.hidden.type)
            : add(d.hidden.subgraph, "uses", d.hidden.other)) || fixed;
    }
    if (!fixed) break;
  }
}

/**
 * `definition` cut by `partition`, after the exports and uses its crossings
 * need are added; or why it can't be.
 */
function cut(
  definition: Record<string, unknown>,
  partition: OntologyPartition,
  name: string,
): { definition: Record<string, unknown> } | { error: string } {
  addCrossings(readAgentBundle(definition), partition);
  const result = splitDefinition(definition, partition);
  if (result.status !== "revised" || !result.definition)
    return {
      error: `the ontology agent couldn't keep ${name} in its own subgraph: ${
        result.findings[0]?.message ?? "its draft crosses other subgraphs"
      }`,
    };
  return { definition: result.definition };
}

/** The partition a split definition declares, or null for one not split. */
function partitionOf(definition: Record<string, unknown>) {
  const layout = readAgentBundle(definition).layout;
  return layout.kind === "split" ? subgraphs.planOf(layout) : null;
}

/**
 * What a step of `name` wanted of other subgraphs, as a scoped turn
 * reports it (`scoped.wanted`), read from what its cut added over its
 * base: the types other subgraphs export now and didn't, and the
 * subgraphs its own uses now that neither its base nor its plan entry
 * (`uses`) gave it. The mock's agent adds them itself (addCrossings), so
 * its version already holds them. Null when it wanted nothing.
 *
 * @example
 * wantedOf(core, coreAndBilling, "billing", ["core"]);
 * // { exports: [{ subgraph: "core", type: "Customer" }] }
 */
export function wantedOf(
  base: Record<string, unknown> | undefined,
  made: Record<string, unknown>,
  name: string,
  uses: readonly string[],
): PlanWanted | null {
  const before = (base && partitionOf(base))?.subgraphs ?? {},
    after = partitionOf(made)?.subgraphs ?? {};
  const exports = Object.entries(after).flatMap(([other, sg]) =>
    other === name
      ? []
      : (sg.exports ?? [])
          .filter((t) => !(before[other]?.exports ?? []).includes(t))
          .map((type) => ({ subgraph: other, type })),
  );
  const own = (after[name]?.uses ?? []).filter(
    (u) => !uses.includes(u) && !(before[name]?.uses ?? []).includes(u),
  );
  return exports.length || own.length
    ? {
        ...(exports.length ? { exports } : {}),
        ...(own.length ? { uses: own } : {}),
      }
    : null;
}

/**
 * The partition an exports step cuts its head by: the head's, with each
 * export `wanted` names added to its subgraph's and each wanted use to
 * `name`'s, neither twice (the backend's ontologyplan.WithWanted, in its
 * words); or why it can't be.
 *
 * @example
 * exportsPartition(head, "billing", { exports: [{ subgraph: "core", type: "Customer" }] });
 * // core exports Customer
 */
export function exportsPartition(
  head: Record<string, unknown>,
  name: string,
  wanted: PlanWanted | null,
): { partition: OntologyPartition } | { error: string } {
  const partition = partitionOf(head);
  if (!partition?.subgraphs[name])
    return { error: `this version doesn't declare ${name}` };
  for (const e of wanted?.exports ?? []) {
    const sg = partition.subgraphs[e.subgraph];
    if (!sg)
      return {
        error: `${name} wanted ${e.type} exported by ${e.subgraph}, which this version doesn't declare`,
      };
    if (!(sg.exports ?? []).includes(e.type))
      sg.exports = [...(sg.exports ?? []), e.type];
  }
  const own = partition.subgraphs[name]!;
  for (const u of wanted?.uses ?? []) {
    if (!partition.subgraphs[u])
      return {
        error: `${name} wanted to use ${u}, which this version doesn't declare`,
      };
    if (u !== name && !(own.uses ?? []).includes(u))
      own.uses = [...(own.uses ?? []), u];
  }
  return { partition };
}
