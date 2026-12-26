import { isRecord } from "../../../shared/json";
import type * as wfe from "../../../shared/wfe";
import { ApiError, sentence } from "../../api";
import { readRevisionResult } from "./edit-model";
import { agentGraph, type AgentBundle, type SourceRef } from "./model";
import { parseProposal } from "./plan-model";
import * as subgraphs from "./subgraphs";

// The split editor's state (./split-editor.tsx): a draft of a version's
// subgraphs, changed one action at a time, and what the page says of it
// before the engine is asked. A draft keys its subgraphs by ids of its own,
// so a name is only a field the person types: renaming one through another's
// name never merges them or moves a type. Names are resolved once, when the
// partition is built, and only from a draft whose names are valid and
// distinct. The instant problems are the engine's checks (./subgraphs.ts),
// each with the changes to the draft that would clear it.

// ---------------------------------------------------------------- The draft

declare const draftIdBrand: unique symbol;
/** A subgraph of a draft: made by startDraft and by reduce's `add`. */
export type DraftId = string & { readonly [draftIdBrand]: true };
const draftId = (n: number) => `s${n}` as DraftId;

/** A subgraph as the person is writing it; its name may be anything typed. */
export type DraftSubgraph = {
  id: DraftId;
  name: string;
  description: string;
  uses: ReadonlySet<DraftId>;
};

/**
 * A split being edited: 1 to 16 subgraphs, the home of every type, the types
 * ticked as exported, and the relations, rules and constraints placed by
 * hand (the rest are left to Foundry). Changed only by reduce.
 */
export type PlanDraft = {
  subgraphs: readonly DraftSubgraph[];
  home: ReadonlyMap<string, DraftId>;
  exported: ReadonlySet<string>;
  placed: Readonly<Record<subgraphs.PlacedKind, ReadonlyMap<string, DraftId>>>;
};

declare const namedBrand: unique symbol;
/** A draft whose names all pass the name rule and differ: made only by named. */
export type NamedDraft = PlanDraft & { readonly [namedBrand]: true };

/** A change to a draft that clears a problem. */
export type PlanFix =
  | { kind: "use"; subgraph: DraftId; uses: DraftId }
  | { kind: "export"; type: string }
  | { kind: "move_type"; type: string; to: DraftId }
  | { kind: "place"; item: subgraphs.PlacedKind; name: string; to: DraftId };

export type Action =
  | { kind: "rename"; subgraph: DraftId; name: string }
  | { kind: "describe"; subgraph: DraftId; description: string }
  | { kind: "use"; subgraph: DraftId; uses: DraftId; on: boolean }
  | { kind: "add" }
  | { kind: "remove"; subgraph: DraftId }
  | { kind: "move"; type: string; to: DraftId }
  | { kind: "moveMany"; types: readonly string[]; to: DraftId }
  | { kind: "export"; type: string; on: boolean }
  // `to` null leaves the item to Foundry.
  | {
      kind: "place";
      item: subgraphs.PlacedKind;
      name: string;
      to: DraftId | null;
    }
  | { kind: "fix"; fix: PlanFix };

/**
 * Where the editor starts (the L2 contract's 6.3): a split version from its
 * own split, with its relations, rules and constraints left to Foundry, which
 * keeps their homes; a whole version as one subgraph, `core`, holding every
 * type, with no description yet.
 */
export function startDraft(bundle: AgentBundle): PlanDraft {
  const types = bundle.ontology.ok
    ? bundle.ontology.value.types.map((t) => t.name)
    : [];
  const placed = {
    relations: new Map<string, DraftId>(),
    rules: new Map<string, DraftId>(),
    constraints: new Map<string, DraftId>(),
  };
  const { layout } = bundle;
  if (layout.kind === "whole")
    return {
      subgraphs: [
        { id: draftId(1), name: "core", description: "", uses: new Set() },
      ],
      home: new Map(types.map((t) => [t, draftId(1)])),
      exported: new Set(),
      placed,
    };
  const ids = new Map(layout.subgraphs.map((s, i) => [s.name, draftId(i + 1)]));
  return {
    subgraphs: layout.subgraphs.map((s) => ({
      id: ids.get(s.name)!,
      name: s.name,
      description: s.description,
      uses: new Set(
        s.uses.flatMap((u) =>
          u !== s.name && ids.has(u) ? [ids.get(u)!] : [],
        ),
      ),
    })),
    // A type a broken split left without a home starts in the first.
    home: new Map(
      types.map((t) => [
        t,
        ids.get(layout.homes.types.get(t) ?? "") ?? draftId(1),
      ]),
    ),
    exported: new Set(
      layout.subgraphs.flatMap((s) =>
        s.exports.filter((t) => layout.homes.types.get(t) === s.name),
      ),
    ),
    placed,
  };
}

/**
 * Where the editor starts from the agent's split proposal (a planning
 * generation's `partition`, read by plan-model's parseProposal), in place of
 * startDraft's: its subgraphs in the order it lists them, the first 16;
 * each type homed as it says, else in the first; its uses, exports and
 * placements wherever reduce takes them (a use of an unknown subgraph or one
 * closing a loop, an export of a type homed elsewhere, a placement of an
 * item the version lacks are dropped). Nothing else of it is trusted: the
 * editor shows its names' and the cut's problems as for any draft. A
 * partition with no subgraph starts as startDraft does.
 *
 * @example
 * draftFromPartition(bundle, { subgraphs: {}, homes: { types: {} } }); // startDraft(bundle)
 */
export function draftFromPartition(
  bundle: AgentBundle,
  partition: wfe.OntologyPartition,
): PlanDraft {
  const declared = Object.entries(partition.subgraphs).slice(
    0,
    subgraphs.MAX_SUBGRAPHS,
  );
  if (!declared.length) return startDraft(bundle);
  const ids = new Map(declared.map(([name], i) => [name, draftId(i + 1)]));
  const idOf = (name: string | undefined) =>
    name === undefined ? undefined : ids.get(name);
  const ontology = bundle.ontology.ok ? bundle.ontology.value : null;
  const start: PlanDraft = {
    subgraphs: declared.map(([name, s], i) => ({
      id: draftId(i + 1),
      name,
      description: s.description,
      uses: new Set(),
    })),
    home: new Map(
      (ontology?.types ?? []).map((t) => [
        t.name,
        idOf(
          Object.hasOwn(partition.homes.types, t.name)
            ? partition.homes.types[t.name]
            : undefined,
        ) ?? draftId(1),
      ]),
    ),
    exported: new Set(),
    placed: {
      relations: new Map(),
      rules: new Map(),
      constraints: new Map(),
    },
  };
  const actions: Action[] = [
    ...declared.flatMap(([name, s]) =>
      (s.uses ?? []).flatMap((use): Action[] => {
        const uses = idOf(use);
        return uses
          ? [{ kind: "use", subgraph: ids.get(name)!, uses, on: true }]
          : [];
      }),
    ),
    ...declared.flatMap(([name, s]) =>
      (s.exports ?? [])
        .filter((type) => start.home.get(type) === ids.get(name))
        .map((type): Action => ({ kind: "export", type, on: true })),
    ),
    ...(["relations", "rules", "constraints"] as const).flatMap((item) => {
      const known = new Set((ontology?.[item] ?? []).map((x) => x.name));
      return Object.entries(partition.homes[item] ?? {}).flatMap(
        ([name, home]): Action[] => {
          const to = idOf(home);
          return known.has(name) && to
            ? [{ kind: "place", item, name, to }]
            : [];
        },
      );
    }),
  ];
  return actions.reduce(reduce, start);
}

/** Where the agent's split proposal of a version stands. */
export type SplitProposal =
  | { kind: "live" }
  | { kind: "ready"; partition: wfe.OntologyPartition }
  | { kind: "failed"; error: string }
  | { kind: "elsewhere" };

/**
 * A planning generation read as the split proposal of `versionId` (Propose
 * with the agent): still under way, its partition once it succeeded, why
 * it didn't (its error, its failed result's words, a result this site
 * can't read, a cancel), or no split proposal of this version at all
 * (`elsewhere`), which the editor ignores.
 *
 * @example
 * splitProposal({ status: "ONTOLOGY_GENERATION_STATUS_RUNNING", propose: { kind: "split", versionId: "v" } }, "v");
 * // { kind: "live" }
 */
export function splitProposal(
  g: Pick<wfe.OntologyGeneration, "status" | "error" | "propose" | "proposal">,
  versionId: string,
): SplitProposal {
  if (g.propose?.kind !== "split" || g.propose.versionId !== versionId)
    return { kind: "elsewhere" };
  const result = parseProposal(g.proposal);
  switch (g.status) {
    case "ONTOLOGY_GENERATION_STATUS_SUCCEEDED":
      return result?.status === "done" && result.partition
        ? { kind: "ready", partition: result.partition }
        : {
            kind: "failed",
            error: "The agent’s proposal couldn’t be read. Propose again.",
          };
    case "ONTOLOGY_GENERATION_STATUS_FAILED":
      return {
        kind: "failed",
        error: sentence(
          g.error ||
            (result?.status === "failed" ? result.error : "") ||
            "the agent stopped without saying why",
        ),
      };
    case "ONTOLOGY_GENERATION_STATUS_CANCELLED":
      return { kind: "failed", error: "The proposal was cancelled." };
    default:
      return { kind: "live" };
  }
}

/**
 * Whether `uses` already gets to `subgraph` along the draft's `uses`, itself
 * included: `subgraph` using it would then close a loop.
 */
export function wouldLoop(
  draft: PlanDraft,
  subgraph: DraftId,
  uses: DraftId,
): boolean {
  const seen = new Set([uses]);
  for (const at of seen) {
    if (at === subgraph) return true;
    for (const next of draft.subgraphs.find((s) => s.id === at)?.uses || [])
      seen.add(next);
  }
  return false;
}

/**
 * The draft after an action, or the draft itself (the same object) when the
 * action is refused or changes nothing: a 17th subgraph, a subgraph or type
 * the draft doesn't have, a `uses` that names itself or closes a loop, the
 * removal of the last subgraph or of one that still holds a type or a placed
 * item.
 */
export function reduce(draft: PlanDraft, action: Action): PlanDraft {
  const has = (id: DraftId) => draft.subgraphs.some((s) => s.id === id);
  const change = (id: DraftId, to: (s: DraftSubgraph) => DraftSubgraph) => ({
    ...draft,
    subgraphs: draft.subgraphs.map((s) => (s.id === id ? to(s) : s)),
  });
  switch (action.kind) {
    case "rename": {
      const s = draft.subgraphs.find((x) => x.id === action.subgraph);
      return !s || s.name === action.name
        ? draft
        : change(s.id, (x) => ({ ...x, name: action.name }));
    }
    case "describe": {
      const s = draft.subgraphs.find((x) => x.id === action.subgraph);
      return !s || s.description === action.description
        ? draft
        : change(s.id, (x) => ({ ...x, description: action.description }));
    }
    case "use": {
      const s = draft.subgraphs.find((x) => x.id === action.subgraph);
      if (!s || !has(action.uses) || s.uses.has(action.uses) === action.on)
        return draft;
      if (action.on && wouldLoop(draft, s.id, action.uses)) return draft;
      const uses = new Set(s.uses);
      if (action.on) uses.add(action.uses);
      else uses.delete(action.uses);
      return change(s.id, (x) => ({ ...x, uses }));
    }
    case "add": {
      if (draft.subgraphs.length >= subgraphs.MAX_SUBGRAPHS) return draft;
      const next =
        Math.max(0, ...draft.subgraphs.map((s) => Number(s.id.slice(1)))) + 1;
      return {
        ...draft,
        subgraphs: [
          ...draft.subgraphs,
          { id: draftId(next), name: "", description: "", uses: new Set() },
        ],
      };
    }
    case "remove": {
      const id = action.subgraph;
      if (
        !has(id) ||
        draft.subgraphs.length === 1 ||
        [...draft.home.values()].includes(id) ||
        Object.values(draft.placed).some((m) => [...m.values()].includes(id))
      )
        return draft;
      return {
        ...draft,
        subgraphs: draft.subgraphs
          .filter((s) => s.id !== id)
          .map((s) =>
            s.uses.has(id)
              ? { ...s, uses: new Set([...s.uses].filter((u) => u !== id)) }
              : s,
          ),
      };
    }
    case "move":
      return reduce(draft, {
        kind: "moveMany",
        types: [action.type],
        to: action.to,
      });
    case "moveMany": {
      const moved = action.types.filter(
        (t) => draft.home.has(t) && draft.home.get(t) !== action.to,
      );
      if (!has(action.to) || !moved.length) return draft;
      const home = new Map(draft.home);
      for (const t of moved) home.set(t, action.to);
      return { ...draft, home };
    }
    case "export": {
      if (
        !draft.home.has(action.type) ||
        draft.exported.has(action.type) === action.on
      )
        return draft;
      const exported = new Set(draft.exported);
      if (action.on) exported.add(action.type);
      else exported.delete(action.type);
      return { ...draft, exported };
    }
    case "place": {
      const before = draft.placed[action.item].get(action.name) ?? null;
      if (before === action.to || (action.to !== null && !has(action.to)))
        return draft;
      const placed = new Map(draft.placed[action.item]);
      if (action.to === null) placed.delete(action.name);
      else placed.set(action.name, action.to);
      return { ...draft, placed: { ...draft.placed, [action.item]: placed } };
    }
    case "fix": {
      const { fix } = action;
      switch (fix.kind) {
        case "use":
          return reduce(draft, { ...fix, on: true });
        case "export":
          return reduce(draft, { ...fix, on: true });
        case "move_type":
          return reduce(draft, { kind: "move", type: fix.type, to: fix.to });
        case "place":
          return reduce(draft, fix);
        default:
          return fix satisfies never;
      }
    }
    default:
      return action satisfies never;
  }
}

/**
 * A draft as one string, the same for the same subgraphs (in their order),
 * homes, exports and placements whatever its ids are.
 */
function draftKey(draft: PlanDraft): string {
  const at = new Map(draft.subgraphs.map((s, i) => [s.id, i]));
  const homes = (m: ReadonlyMap<string, DraftId>) =>
    [...m].map(([name, id]) => [name, at.get(id)]).sort();
  return JSON.stringify([
    draft.subgraphs.map((s) => [
      s.name,
      s.description,
      [...s.uses].map((u) => at.get(u)).sort(),
    ]),
    homes(draft.home),
    [...draft.exported].sort(),
    homes(draft.placed.relations),
    homes(draft.placed.rules),
    homes(draft.placed.constraints),
  ]);
}

/** Whether a draft differs from where the editor starts on its version. */
export const isStaged = (draft: PlanDraft, bundle: AgentBundle): boolean =>
  draftKey(draft) !== draftKey(startDraft(bundle));

/**
 * Whether a split can be staged on a version: it can be split now
 * (`splitAvailable`) and the viewer is an owner or admin. A draft on a
 * version that is neither is dropped, so no tab is blocked by a split no tab
 * can discard.
 */
export const canStage = (
  version: Pick<wfe.OntologyVersion, "splitAvailable">,
  canManage: boolean,
): boolean => version.splitAvailable === true && canManage;

// ---------------------------------------------------------------- Kept in the tab

/** Where this tab keeps a version's unsaved split (sessionStorage). */
export const draftStorageKey = (workspaceId: string, versionId: string) =>
  `foundry.ontology.split.v1:${workspaceId}:${versionId}`;

/** A draft as text, for this tab's storage: parsePlanDraft reads it back. */
export const storeDraft = (draft: PlanDraft): string =>
  JSON.stringify({
    subgraphs: draft.subgraphs.map((s) => ({ ...s, uses: [...s.uses] })),
    home: [...draft.home],
    exported: [...draft.exported],
    placed: {
      relations: [...draft.placed.relations],
      rules: [...draft.placed.rules],
      constraints: [...draft.placed.constraints],
    },
  });

const DRAFT_ID = /^s[1-9]\d{0,5}$/;
/** Pairs of a name of `known`, each once, and one of the draft's ids; else null. */
function storedHomes(
  raw: unknown,
  known: ReadonlySet<string>,
  ids: ReadonlySet<string>,
): Map<string, DraftId> | null {
  if (!Array.isArray(raw)) return null;
  const homes = new Map<string, DraftId>();
  for (const pair of raw) {
    if (!Array.isArray(pair) || pair.length !== 2) return null;
    const [name, id]: unknown[] = pair;
    if (typeof name !== "string" || typeof id !== "string") return null;
    if (!known.has(name) || !ids.has(id) || homes.has(name)) return null;
    homes.set(name, id as DraftId);
  }
  return homes;
}

/**
 * A stored draft of `bundle`'s version, read without trust: a draft exactly
 * as reduce could have left it, or null. Anything else is none: text that
 * isn't one, a subgraph count outside 1 to 16, an id two subgraphs share, a
 * type, relation, rule or constraint the version lacks, a type with no home,
 * a home, use or placement naming an id no subgraph of it has, or a use of
 * itself or round a loop.
 *
 * @example
 * parsePlanDraft(null, bundle); // null
 * parsePlanDraft(storeDraft(startDraft(bundle)), bundle); // startDraft(bundle)
 */
export function parsePlanDraft(
  raw: string | null,
  bundle: AgentBundle,
): PlanDraft | null {
  if (!raw || !bundle.ontology.ok) return null;
  let stored: unknown;
  try {
    stored = JSON.parse(raw);
  } catch {
    return null;
  }
  if (!isRecord(stored) || !Array.isArray(stored.subgraphs)) return null;
  const list: unknown[] = stored.subgraphs;
  if (!list.length || list.length > subgraphs.MAX_SUBGRAPHS) return null;
  const ids = new Set<string>();
  const drafted: DraftSubgraph[] = [];
  for (const s of list) {
    if (
      !isRecord(s) ||
      typeof s.id !== "string" ||
      !DRAFT_ID.test(s.id) ||
      ids.has(s.id) ||
      typeof s.name !== "string" ||
      typeof s.description !== "string" ||
      !Array.isArray(s.uses) ||
      !s.uses.every((u): u is string => typeof u === "string")
    )
      return null;
    ids.add(s.id);
    drafted.push({
      id: s.id as DraftId,
      name: s.name,
      description: s.description,
      uses: new Set(s.uses as DraftId[]),
    });
  }
  const names = (items: readonly { name: string }[]) =>
    new Set(items.map((x) => x.name));
  const ontology = bundle.ontology.value,
    types = names(ontology.types);
  const home = storedHomes(stored.home, types, ids),
    placed = isRecord(stored.placed) && {
      relations: storedHomes(
        stored.placed.relations,
        names(ontology.relations),
        ids,
      ),
      rules: storedHomes(stored.placed.rules, names(ontology.rules), ids),
      constraints: storedHomes(
        stored.placed.constraints,
        names(ontology.constraints),
        ids,
      ),
    };
  if (
    !home ||
    home.size !== types.size ||
    !placed ||
    !placed.relations ||
    !placed.rules ||
    !placed.constraints ||
    !Array.isArray(stored.exported) ||
    !stored.exported.every(
      (t): t is string => typeof t === "string" && types.has(t),
    )
  )
    return null;
  const draft: PlanDraft = {
    subgraphs: drafted,
    home,
    exported: new Set(stored.exported),
    placed: {
      relations: placed.relations,
      rules: placed.rules,
      constraints: placed.constraints,
    },
  };
  // Every use names another subgraph of the draft, and none closes a loop:
  // what a subgraph uses must not get back to it.
  return drafted.every((s) =>
    [...s.uses].every((u) => ids.has(u) && !wouldLoop(draft, s.id, u)),
  )
    ? draft
    : null;
}

// ---------------------------------------------------------------- The partition

/**
 * The draft when every name passes the name rule and no two are equal, else
 * null: only then can a partition, which is keyed by name, be built.
 */
export function named(draft: PlanDraft): NamedDraft | null {
  const names = draft.subgraphs.map((s) => s.name);
  return names.every((n) => subgraphs.subgraphName(n)) &&
    new Set(names).size === names.length
    ? (draft as NamedDraft)
    : null;
}

const byText = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);

/**
 * The partition a draft asks for: every type in `homes.types`; relations,
 * rules and constraints only when placed by hand; each subgraph's `exports`
 * the ticked types homed in it. Ids become names here and nowhere else.
 */
export function toPartition(draft: NamedDraft): wfe.OntologyPartition {
  const name = new Map(draft.subgraphs.map((s) => [s.id, s.name]));
  const homes = (m: ReadonlyMap<string, DraftId>) =>
    Object.fromEntries(
      [...m]
        .map(([item, id]): [string, string] => [item, name.get(id)!])
        .sort(([a], [b]) => byText(a, b)),
    );
  const placed = (kind: subgraphs.PlacedKind) =>
    draft.placed[kind].size ? { [kind]: homes(draft.placed[kind]) } : {};
  return {
    subgraphs: Object.fromEntries(
      draft.subgraphs.map((s) => {
        const uses = [...s.uses].map((u) => name.get(u)!).sort(byText),
          exports = [...draft.exported]
            .filter((t) => draft.home.get(t) === s.id)
            .sort(byText);
        return [
          s.name,
          {
            description: s.description.trim(),
            ...(uses.length ? { uses } : {}),
            ...(exports.length ? { exports } : {}),
          },
        ];
      }),
    ),
    homes: {
      types: homes(draft.home),
      ...placed("relations"),
      ...placed("rules"),
      ...placed("constraints"),
    },
  };
}

// ---------------------------------------------------------------- Problems

/**
 * What only the editor can find, or wants to say before the engine does: a
 * name that breaks the name rule or that an earlier subgraph has, and a
 * description that is missing or too long.
 */
export type EditorProblem =
  | { kind: "name_invalid" | "name_taken"; subgraph: DraftId; message: string }
  | {
      kind: "description";
      subgraph: DraftId;
      boundary: "subgraph_description_empty" | "subgraph_description_too_long";
      message: string;
    };

const descriptionBytes = (s: DraftSubgraph) =>
  new TextEncoder().encode(s.description.trim()).length;

/** What the editor says of a subgraph nobody named yet. */
const UNNAMED =
  "a subgraph has no name yet: name it with a lower-case letter, then lower-case letters, digits or `_`";

/**
 * The draft's own problems, by subgraph in the draft's order, in the
 * engine's words where it has some. A subgraph with no name yet has that one
 * problem: its description is asked for once it can be named in a sentence.
 */
export function editorProblems(draft: PlanDraft): EditorProblem[] {
  return draft.subgraphs.flatMap((s, i): EditorProblem[] => {
    if (!s.name)
      return [{ kind: "name_invalid", subgraph: s.id, message: UNNAMED }];
    const bytes = descriptionBytes(s);
    return [
      ...(!subgraphs.subgraphName(s.name)
        ? [
            {
              kind: "name_invalid" as const,
              subgraph: s.id,
              message: subgraphs.MESSAGES.subgraph_name({ name: s.name }),
            },
          ]
        : draft.subgraphs.slice(0, i).some((x) => x.name === s.name)
          ? [
              {
                kind: "name_taken" as const,
                subgraph: s.id,
                message: `Another subgraph is already named \`${s.name}\`.`,
              },
            ]
          : []),
      ...(!bytes
        ? [
            {
              kind: "description" as const,
              subgraph: s.id,
              boundary: "subgraph_description_empty" as const,
              message: subgraphs.MESSAGES.subgraph_description_empty({
                subgraph: s.name,
              }),
            },
          ]
        : bytes > subgraphs.MAX_DESCRIPTION_BYTES
          ? [
              {
                kind: "description" as const,
                subgraph: s.id,
                boundary: "subgraph_description_too_long" as const,
                message: subgraphs.MESSAGES.subgraph_description_too_long({
                  subgraph: s.name,
                  n: bytes,
                }),
              },
            ]
          : []),
    ];
  });
}

/** A button that clears a problem: its words and the changes it makes. */
export type Offer = {
  label: string;
  fixes: readonly [PlanFix, ...PlanFix[]];
};
/**
 * A problem of the split as the editor lists it: the engine's sentence, with
 * the fixes the page can make. `boundary` is null for a finding the engine
 * gave no boundary.
 */
export type PlanProblem = {
  boundary: wfe.BoundaryCode | null;
  itemId: string | null;
  message: string;
  offers: readonly Offer[];
};

/**
 * The partition the instant list checks: the draft's, with every missing or
 * too long description replaced by one byte. A description is in no
 * crossing's sentence and changes no home, so the stand-in is never seen, and
 * the crossings show while descriptions are still to write.
 */
function instantPartition(draft: NamedDraft): wfe.OntologyPartition {
  const plan = toPartition(draft);
  return {
    ...plan,
    subgraphs: Object.fromEntries(
      draft.subgraphs.map((s) => {
        const bytes = descriptionBytes(s);
        return [
          s.name,
          !bytes || bytes > subgraphs.MAX_DESCRIPTION_BYTES
            ? { ...plan.subgraphs[s.name]!, description: "-" }
            : plan.subgraphs[s.name]!,
        ];
      }),
    ),
  };
}

const KIND_OF = {
  rule: "rules",
  constraint: "constraints",
} as const;

/** The fixes of one problem, in the order they are offered. */
function offersOf(
  bundle: AgentBundle,
  draft: NamedDraft,
  d: subgraphs.Detail,
): Offer[] {
  const ids = new Map(draft.subgraphs.map((s) => [s.name, s.id]));
  const letUse = (subgraph: string, uses: string): Offer[] => {
    const a = ids.get(subgraph),
      b = ids.get(uses);
    return a && b && !wouldLoop(draft, a, b)
      ? [
          {
            label: `Let ${subgraph} use ${uses}`,
            fixes: [{ kind: "use", subgraph: a, uses: b }],
          },
        ]
      : [];
  };
  const exportType = (type: string): Offer[] => [
    { label: `Export ${type}`, fixes: [{ kind: "export", type }] },
  ];
  const moveType = (type: string, to: string): Offer[] => {
    const id = ids.get(to);
    return id
      ? [
          {
            label: `Move ${type} to ${to}`,
            fixes: [{ kind: "move_type", type, to: id }],
          },
        ]
      : [];
  };
  const place = (
    item: subgraphs.PlacedKind,
    name: string,
    to: string,
    label: string,
  ): Offer[] => {
    const id = ids.get(to);
    return id
      ? [{ label, fixes: [{ kind: "place", item, name, to: id }] }]
      : [];
  };
  // What `{hidden}` asks for; `loop`: the way out when the use would loop.
  const hidden = (h: subgraphs.Hidden, loop: Offer[]): Offer[] =>
    h.kind === "unexported"
      ? exportType(h.type)
      : h.loop
        ? loop
        : letUse(h.subgraph, h.other);
  switch (d.boundary) {
    case "link_unbridged":
      return letUse(d.user, d.use);
    case "end_not_exported":
      return [...exportType(d.type), ...moveType(d.type, d.home)];
    case "chain_step_hidden":
      return hidden(d.hidden, []);
    case "rule_reads_hidden":
      return hidden(
        d.hidden,
        d.hidden.kind === "unused"
          ? place(
              KIND_OF[d.what],
              d.name,
              d.hidden.other,
              `Move it to ${d.hidden.other}`,
            )
          : [],
      );
    case "mapping_resolves_hidden":
    case "route_resolves_hidden":
      return hidden(d.hidden, moveType(d.type, d.home));
    case "implies_across":
      return place(
        "relations",
        d.relation,
        d.home,
        `Move relation ${d.relation} to ${d.home}`,
      );
    case "relation_across":
      return place(
        "relations",
        d.target,
        d.home,
        `Move relation ${d.target} to ${d.home}`,
      );
    case "rule_reads_private": {
      const mine = place(
        KIND_OF[d.what],
        d.name,
        d.other,
        `Move it to ${d.other}`,
      );
      const to = ids.get(d.home),
        definers = (bundle.ontology.ok ? bundle.ontology.value.rules : [])
          .filter((r) =>
            subgraphs.datalogNames(r.datalog).heads.includes(d.reads),
          )
          .map(
            (r): PlanFix => ({
              kind: "place",
              item: "rules",
              name: r.name,
              to: to!,
            }),
          );
      const [first, ...rest] = definers;
      const theirs: Offer[] =
        to && first
          ? [
              {
                label: `Move the rules that define ${d.reads} to ${d.home}`,
                fixes: [first, ...rest],
              },
            ]
          : [];
      // Toward the subgraph that uses the other first: what sits downstream
      // can still read upstream, never the reverse.
      const home = ids.get(d.home),
        other = ids.get(d.other);
      return home && other && wouldLoop(draft, other, home)
        ? [...theirs, ...mine]
        : [...mine, ...theirs];
    }
    case "rule_foreign_head":
    case "rule_shares_predicate":
      return place("rules", d.rule, d.other, `Move it to ${d.other}`);
    case "mapping_creates_foreign":
      return moveType(d.type, d.home);
    case "mapping_spans_subgraphs":
    case "route_spans_subgraphs":
      return d.b.type === undefined ? [] : moveType(d.b.type, d.a.subgraph);
    case "subgraph_name":
    case "too_many_subgraphs":
    case "subgraph_description_empty":
    case "subgraph_description_too_long":
    case "unknown_use":
    case "uses_itself":
    case "uses_cycle":
    case "export_not_type":
    case "export_elsewhere":
    case "unknown_subgraph":
    case "subgraph_without_subgraphs":
    case "no_subgraph":
    case "enrichment_spans_subgraphs":
    case "plan_unknown_item":
    case "plan_unplaced":
    case "more":
      return [];
    default:
      return d satisfies never;
  }
}

/**
 * What the engine's checks say of a draft now, each problem with its fixes:
 * the instant list. None while a name is invalid or taken (no partition can
 * be built; those problems stand alone, editorProblems). A missing or too
 * long description doesn't hide the crossings here, as it does in the engine
 * (instantPartition).
 */
export function planProblems(
  bundle: AgentBundle,
  draft: PlanDraft,
): PlanProblem[] {
  const valid = named(draft);
  if (!valid) return [];
  return subgraphs.explainPlan(bundle, instantPartition(valid)).map((p) => ({
    boundary: p.boundary,
    itemId: p.itemId,
    message: p.message,
    offers: offersOf(bundle, valid, p.detail),
  }));
}

/**
 * Where Foundry would put each relation, rule and constraint the draft leaves
 * to it, as the engine places them; nothing while the draft's names or
 * structure stop a partition being placed.
 */
export function landings(
  bundle: AgentBundle,
  draft: PlanDraft,
): Readonly<Record<subgraphs.PlacedKind, ReadonlyMap<string, string>>> {
  const valid = named(draft);
  const placed = valid
    ? subgraphs.resolvePlan(bundle, instantPartition(valid))
    : undefined;
  return placed?.kind === "placed"
    ? placed.resolved.homes
    : { relations: new Map(), rules: new Map(), constraints: new Map() };
}

/** The line under problems no membership fixes but another cut (the L2 contract's 3.4). */
export const CANNOT_DIVIDE =
  "Splitting cannot divide a mapping. Keep these types in one subgraph.";
/** Whether a list holds one of the cases CANNOT_DIVIDE is said under. */
export const cannotDivide = (problems: readonly PlanProblem[]): boolean =>
  problems.some(
    (p) =>
      p.boundary === "mapping_spans_subgraphs" ||
      p.boundary === "route_spans_subgraphs" ||
      p.boundary === "mapping_creates_foreign",
  );

const FIX_ROUNDS = 64;

/**
 * Every fix the page can make, one at a time: the first listed problem with
 * a fix that leads to a draft this walk has not been at, applied, then the
 * draft checked again, at most 64 times. It always ends, and two problems
 * that name each other as the fix are walked once. `applied` is how many
 * fixes it made.
 */
export function fixAll(
  bundle: AgentBundle,
  draft: PlanDraft,
): { draft: PlanDraft; applied: number } {
  const been = new Set([draftKey(draft)]);
  let at = draft,
    applied = 0;
  for (let round = 0; round < FIX_ROUNDS; round++) {
    const next = planProblems(bundle, at)
      .flatMap((p) => p.offers)
      .map((o) =>
        o.fixes.reduce((d, fix) => reduce(d, { kind: "fix", fix }), at),
      )
      .find((d) => !been.has(draftKey(d)));
    if (!next) break;
    been.add(draftKey(next));
    at = next;
    applied++;
  }
  return { draft: at, applied };
}

/**
 * The engine's findings of a checked split as the editor lists them, in the
 * engine's order: without its `Lint` findings (the parent draft's own, never
 * a problem of the split), each with the fixes of the instant problem about
 * the same boundary and item, if there is one.
 */
export function mergeFindings(
  engine: readonly wfe.OntologyReviseFinding[],
  instant: readonly PlanProblem[],
): PlanProblem[] {
  return engine
    .filter((f) => f.code !== "Lint")
    .map((f) => {
      const boundary = f.boundary ?? null;
      const same = instant.filter(
        (p) => p.boundary === boundary && p.itemId === f.item_id,
      );
      return {
        boundary,
        itemId: f.item_id,
        message: f.message,
        offers:
          boundary === null
            ? []
            : (same.find((p) => p.message === f.message) ?? same[0])?.offers ||
              [],
      };
    });
}

// ---------------------------------------------------------------- Check and create

/** A Check or Create this page started: its generation, and the partition it sent. */
export type SplitRun = { id: string; snapshot: string };

/**
 * Whether Create is enabled: the run's generation is a split's dry run that
 * succeeded and revised, made no version, and checked exactly the partition
 * the draft asks for now.
 */
export function canCreateSplit(
  g: wfe.OntologyGeneration | undefined | null,
  run: SplitRun | null,
  plan: wfe.OntologyPartition | null,
): boolean {
  return (
    !!g &&
    !!run &&
    !!plan &&
    g.id === run.id &&
    g.revision?.dryRun === true &&
    g.revision.split === true &&
    g.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" &&
    !g.resultVersionId &&
    readRevisionResult(g.revision.resultJson, { split: true })?.status ===
      "revised" &&
    run.snapshot === subgraphs.canonicalPartition(plan)
  );
}

/**
 * True when the WFE refused a partition because splitting is off in the
 * deployment (google.rpc.ErrorInfo reason FOUNDRY_SUBGRAPH_SPLIT_OFF).
 */
export const isSplitOff = (error: unknown): boolean =>
  error instanceof ApiError &&
  (error.details || []).some(
    (d) => isRecord(d) && d.reason === subgraphs.SPLIT_OFF,
  );

// ---------------------------------------------------------------- The current load

/**
 * What a set-current did with the current load: nothing to say, moved to the
 * version in place, or kept where it was, with why and whether to load the
 * version (`needs_load`) or try again shortly (`busy`).
 */
export type LoadMoveRead =
  | { kind: "none" }
  | { kind: "moved"; loadId: string }
  | { kind: "kept"; reason: "needs_load" | "busy"; message: string };

/**
 * A set-current answer's `loadMove`, read without trust: null, missing or
 * malformed is none; `kept` wins over `moved`; a reason this page doesn't
 * know reads as needs_load.
 *
 * @example
 * readLoadMove({ loadId: "L", fromVersionId: "V1", moved: {} }); // { kind: "moved", loadId: "L" }
 * readLoadMove(null); // { kind: "none" }
 */
export function readLoadMove(raw: unknown): LoadMoveRead {
  if (!isRecord(raw) || typeof raw.loadId !== "string" || !raw.loadId)
    return { kind: "none" };
  if (isRecord(raw.kept))
    return {
      kind: "kept",
      reason:
        raw.kept.reason === "FOUNDRY_LOAD_KEPT_REASON_BUSY"
          ? "busy"
          : "needs_load",
      message: typeof raw.kept.message === "string" ? raw.kept.message : "",
    };
  return isRecord(raw.moved)
    ? { kind: "moved", loadId: raw.loadId }
    : { kind: "none" };
}

/**
 * The toast after a set-current: that the version is current, as it always
 * said, then what became of the current load, when the WFE said something:
 * applied in place, or the WFE's own sentence for why not.
 *
 * @example
 * madeCurrentText(4, { kind: "none" }); // "Version 4 is now current."
 * madeCurrentText(4, { kind: "moved", loadId: "L" }); // "Version 4 is now current. Applied to the current load."
 */
export const madeCurrentText = (
  version: number | undefined,
  move: LoadMoveRead,
): string =>
  `Version ${version} is now current.` +
  (move.kind === "moved"
    ? " Applied to the current load."
    : move.kind === "kept" && move.message
      ? ` ${sentence(move.message)}`
      : "");

/**
 * What a split version's Subgraphs tab offers when the current load is read
 * at another version. Nothing unless the version is current and the load is
 * elsewhere. `apply`: the version is a split (not a dry run) of the very
 * version the load is read at, so making it current again moves the load in
 * place. `load`: anything else (an edit, a new draft, a split further off):
 * the WFE would keep the load where it is, so the version is loaded.
 */
export function applyOffer(
  version: Pick<wfe.OntologyVersion, "id" | "isCurrent">,
  generation: wfe.OntologyGeneration | null | undefined,
  currentLoad: { versionId?: string } | null | undefined,
): "none" | "apply" | "load" {
  const at = currentLoad?.versionId;
  if (!version.isCurrent || !at || at === version.id) return "none";
  const r = generation?.revision;
  return r?.split === true && !r.dryRun && r.parentVersionId === at
    ? "apply"
    : "load";
}

// ---------------------------------------------------------------- Sources

/** What creates a type: a table a mapping reads, or a document route. */
export type TypeSource =
  | { key: string; kind: "table"; ref: SourceRef }
  | { key: string; kind: "route"; route: string };

/**
 * What creates each type, for the editor's Source column and filter: the
 * tables whose mappings create it, then the document routes that may.
 */
export function typeSources(bundle: AgentBundle): Map<string, TypeSource[]> {
  const routes = bundle.routes.ok ? bundle.routes.value : [];
  return new Map(
    agentGraph(bundle).nodes.map((n) => [
      n.name,
      [
        ...n.sources.map(
          (ref): TypeSource => ({
            key:
              ref.kind === "agent"
                ? `table:${ref.sourceId}:${ref.object || ""}`
                : `table:${ref.connectorId}/${ref.table}`,
            kind: "table",
            ref,
          }),
        ),
        ...routes
          .filter((r) => r.types.some((t) => t.name === n.name && t.create))
          .map(
            (r): TypeSource => ({
              key: `route:${r.name}`,
              kind: "route",
              route: r.name,
            }),
          ),
      ],
    ]),
  );
}
