import { createHash } from "node:crypto";
import { stringify } from "smol-toml";
import type {
  AgentBundleDefinition,
  AgentDraftItem,
  AgentDraftQuestion,
  AgentPlanEntry,
  AgentPlanFinding,
  AgentPlanResult,
  Connector,
  OntologyPartition,
  SyncedTable,
} from "../../src/shared/wfe";
import {
  mappingSource,
  type AgentBundle,
} from "../../src/web/areas/ontology/model";
import { subgraphName } from "../../src/web/areas/ontology/subgraphs";
import { PROFILE_DEFAULTS } from "../../src/web/areas/ontology/enrichment-fields";
import { PEOPLE } from "../fixtures/sales-graph";
import { measureClues } from "./enrichment";
import { addCrossings } from "./plan-steps";

// The mock's stand-in for the ontology agent: a first draft from the chosen
// tables, in the agent_bundle shape the foundry-ontology-worker stores. One
// type per table keyed by its primary key, one link per declared foreign key
// between chosen tables, one mapping per table. A table is a connector's
// synced table, or a table file of a document set (fileTable), whose
// mappings name it by its document id. With no table, the sets' text is
// drafted as Contracts that their documents create, through one route.
// Deterministic, so tests can rely on what it drafts.
//
// With People enrichment allowed (`enrich`: the backend adds the
// foundry_enrichment source only then), a database's people table, whose
// rows the mock knows (fixtures/sales-graph.ts), is looked up when its
// people have a full name, a work email or LinkedIn URL, at least half of
// them usable and none shared: the type is named by its name column, its
// clues become identifiers, and an [enrichments] item fills the default
// profile fields, with the agent's measure of its clues. Otherwise a
// left_out entry says why.

/** The agent's id for a synced table, as the backend's ontologyagent names it. */
export const sourceId = (connectorId: string, table: string) =>
  "src_" +
  createHash("sha256")
    .update(`${connectorId}\0${table}`)
    .digest("hex")
    .slice(0, 16);

/**
 * A table to draft from: what holds it (a connector, or a file's set, which
 * has no kind), the table, and the source id its mapping names (a synced
 * table's, by default; a table file's document id).
 */
export type DraftTable = {
  connector: Pick<Connector, "id" | "name"> & Partial<Pick<Connector, "kind">>;
  table: SyncedTable;
  source?: string;
};

const column = (values: unknown[]) =>
  values.every((v) => typeof v === "number" && Number.isInteger(v))
    ? "bigint"
    : values.every((v) => typeof v === "number")
      ? "double"
      : values.every((v) => typeof v === "boolean")
        ? "boolean"
        : "text";

/**
 * A table file read as a table to draft from: its columns in the order they
 * first appear, typed by their values, keyed by the first whose values are
 * all there and all different. Its name is the file's, without the
 * extension.
 */
export function fileTable(
  set: { id: string; name: string },
  file: { id: string; name: string; rows: Record<string, unknown>[] },
): DraftTable {
  const names = [...new Set(file.rows.flatMap((r) => Object.keys(r)))];
  const key = names.find((n) => {
    const values = file.rows.map((r) => r[n]);
    return (
      values.every((v) => v !== undefined && v !== null && v !== "") &&
      new Set(values.map(String)).size === values.length
    );
  });
  return {
    connector: set,
    source: file.id,
    table: {
      name: file.name.replace(/\.[^.]*$/, ""),
      columns: names.map((name) => ({
        name,
        type: column(file.rows.map((r) => r[name]).filter((v) => v != null)),
        nullable: file.rows.some((r) => r[name] == null || r[name] === ""),
      })),
      primaryKey: key ? [key] : [],
      rowCount: String(file.rows.length),
    },
  };
}

const words = (table: string) =>
  table
    .split(".")
    .at(-1)!
    .split(/[^A-Za-z0-9]+/)
    .filter(Boolean)
    .map((w) => w.toLowerCase());
const singular = (w: string) =>
  /ies$/.test(w)
    ? w.slice(0, -3) + "y"
    : /(ss|us)$/.test(w)
      ? w
      : /(ches|shes|xes|sses)$/.test(w)
        ? w.slice(0, -2)
        : w.endsWith("s")
          ? w.slice(0, -1)
          : w;
const camel = (ws: string[]) =>
  ws.map((w) => w.charAt(0).toUpperCase() + w.slice(1)).join("");
const singularWords = (table: string) => {
  const ws = words(table);
  return [...ws.slice(0, -1), singular(ws.at(-1) || "record")];
};
const propType = (type = "") =>
  /int|serial/i.test(type)
    ? "integer"
    : /decimal|numeric|float|double|real/i.test(type)
      ? "float"
      : /bool/i.test(type)
        ? "boolean"
        : /timestamp|datetime/i.test(type)
          ? "datetime"
          : /^date$/i.test(type)
            ? "date"
            : "string";
const unique = (taken: Set<string>, name: string) => {
  let out = name;
  for (let i = 2; taken.has(out); i++) out = `${name}_${i}`;
  taken.add(out);
  return out;
};
const toml = (value: Record<string, unknown>) => stringify(value) + "\n";

export function draftFromTables(
  picked: DraftTable[],
  goal: string,
  // The chosen sets holding text, routed to Contracts when there's no table.
  texts: { id: string; name: string }[] = [],
  enrich = false,
): AgentBundleDefinition {
  // Types first, so links and lookups can name them.
  const typeNames = new Set<string>(),
    mappingNames = new Set<string>();
  const plan = picked.map(({ connector, table, source }) => {
    const name = table.name || "table";
    // A clash takes the connector's name, then a number.
    const own = camel(singularWords(name)),
      prefixed = camel(words(connector.name || "")) + own;
    let type = typeNames.has(own) ? prefixed : own;
    for (let i = 2; typeNames.has(type); i++) type = `${prefixed}${i}`;
    typeNames.add(type);
    const columns = table.columns || [];
    const key = (table.primaryKey || []).filter((k) =>
      columns.some((c) => c.name === k),
    );
    return {
      connector,
      table,
      name,
      type,
      alias: singularWords(name).join("_"),
      mapping: unique(mappingNames, words(name).join("_")),
      key,
      source: source || sourceId(connector.id, name),
    };
  });
  const byTable = new Map(plan.map((p) => [`${p.connector.id}/${p.name}`, p]));

  const types: Record<string, Record<string, unknown>> = {},
    links: Record<string, Record<string, unknown>> = {},
    mappings: Record<string, Record<string, unknown>> = {},
    enrichments: Record<string, Record<string, unknown>> = {},
    items: Record<string, AgentDraftItem> = {},
    questions: AgentDraftQuestion[] = [],
    leftOut: { what: string; reason: string; because?: unknown }[] = [],
    linkNames = new Set<string>();

  for (const p of plan) {
    const columns = p.table.columns || [],
      foreign = new Set((p.table.foreignKeys || []).map((f) => f.column));
    const props: Record<string, string> = {};
    for (const c of columns) {
      if (!c.name || foreign.has(c.name)) continue;
      if (/json/i.test(c.type || "")) {
        leftOut.push({
          what: `${p.source} file.${c.name}`,
          reason: "Nested JSON that no question reads yet.",
        });
        continue;
      }
      if (Object.keys(props).length < 8 || p.key.includes(c.name))
        props[c.name] = propType(c.type);
    }
    const keyed = p.key.length > 0;
    // People enrichment: the people table of a database, whose rows the
    // mock knows.
    const people =
      enrich &&
      keyed &&
      ["postgres", "mysql"].includes(p.connector.kind || "") &&
      p.name === "people" &&
      !Object.keys(enrichments).length
        ? enrichmentOf(p.source, props)
        : undefined;
    if (people && "reason" in people) leftOut.push(people.reason);
    const enriched = people && "item" in people ? people : undefined;
    const type: Record<string, unknown> = {
      description: `One row of ${p.connector.name}’s ${p.name}${keyed ? `, identified by its ${p.key.join(" and ")}` : ""}.`,
      ...(keyed
        ? {
            props: { ...props, ...enriched?.props },
            key: p.key,
            ...(enriched
              ? { names: enriched.names, identifiers: enriched.identifiers }
              : {}),
          }
        : {}),
    };
    types[p.type] = type;
    if (enriched) {
      const item = { type: p.type, ...enriched.item };
      enrichments[p.mapping] = item;
      items[`enrichment.${p.mapping}`] = {
        toml: toml({ enrichments: { [p.mapping]: item } }),
        status: "proposed",
        rationale: `${p.name} holds each person’s ${Object.keys(enriched.identifiers).join(" and ")}, so People enrichment can look up their current title and location.`,
        serves: ["key"],
        clues: enriched.clues,
      };
    }
    items[`type.${p.type}`] = {
      toml: toml({ types: { [p.type]: type } }),
      status: "proposed",
      rationale: keyed
        ? `${p.name} declares ${p.key.join(" and ")} as its primary key, so each row is one ${p.type}.`
        : `${p.name} declares no primary key; until you say which field identifies a row, a ${p.type} is known by its name.`,
      serves: keyed ? ["key"] : [],
    };
    if (!keyed) {
      // A choice needs two distinct labels; else it is asked in words.
      const fields = [
        ...new Set(columns.map((c) => c.name || "").filter(Boolean)),
      ].slice(0, 3);
      questions.push({
        id: `Q${questions.length + 1}`,
        items: [`type.${p.type}`, `mapping.${p.mapping}`],
        header: `${p.name} key`.slice(0, 40),
        text: `Which field identifies a row of ${p.name}?`,
        options:
          fields.length > 1
            ? fields.map((label) => ({ label, description: null }))
            : [],
        multiple: false,
        default: null,
        blocking: false,
      });
    }

    // The row's own entity, then one per foreign key into a chosen table.
    const own = keyed
      ? {
          type: p.type,
          key: Object.fromEntries(p.key.map((k) => [k, k])),
          props: Object.fromEntries(
            Object.keys(props)
              .filter((k) => !p.key.includes(k))
              .map((k) => [k, k]),
          ),
          missing: "create",
        }
      : {
          type: p.type,
          name: columns.find((c) => propType(c.type) === "string")?.name || "",
          missing: "create",
        };
    const bind: Record<string, Record<string, unknown>> = { [p.alias]: own },
      rowLinks: Record<string, string>[] = [];
    for (const fk of p.table.foreignKeys || []) {
      const target = byTable.get(`${p.connector.id}/${fk.referencedTable}`);
      const column = fk.column || "";
      if (!target) {
        questions.push({
          id: `Q${questions.length + 1}`,
          items: [`mapping.${p.mapping}`],
          header: `${fk.referencedTable}`.slice(0, 40),
          text: `${p.name}.${column} refers to ${fk.referencedTable}, which this draft didn’t read. Should the next draft include it?`,
          options: [
            {
              label: "Yes, include it",
              description: `The next draft reads ${fk.referencedTable} too.`,
            },
            { label: "No, leave it out", description: null },
          ],
          multiple: false,
          default: "No, leave it out",
          blocking: false,
        });
        continue;
      }
      const stem = column.replace(/_id$/, "") || target.alias;
      const link = unique(linkNames, stem);
      const nullable = !!p.table.columns?.find((c) => c.name === column)
        ?.nullable;
      const def: Record<string, unknown> = {
        from: p.type,
        to: target.type,
        description: `The ${singularWords(p.name).join(" ")} refers to its ${stem.replace(/_/g, " ")}.`,
        cardinality: "one",
        ...(nullable ? {} : { required: true }),
      };
      links[link] = def;
      items[`link.${link}`] = {
        toml: toml({ links: { [link]: def } }),
        status: "proposed",
        rationale: `Declared as a foreign key: ${p.name}.${column} → ${fk.referencedTable}.${fk.referencedColumn}.`,
        serves: ["join"],
      };
      const alias = bind[target.alias]
        ? `${target.alias}_${stem}`
        : target.alias;
      bind[alias] =
        target.key.length === 1 && target.key[0] === fk.referencedColumn
          ? {
              type: target.type,
              key: { [target.key[0]]: column },
              missing: "report",
              ...(nullable ? { optional: true } : {}),
            }
          : {
              type: target.type,
              lookup: {
                mapping: target.mapping,
                on: { [fk.referencedColumn || "id"]: column },
              },
              missing: "report",
              ...(nullable ? { optional: true } : {}),
            };
      rowLinks.push({ link, from: p.alias, to: alias });
    }
    // The row key named even where the table's primary key would do: a
    // reader of some rows (contract 4.32.0) is told them by the fields a
    // mapping's row_key names, and holds none of a mapping naming none.
    const mapping = {
      source: p.source,
      row_key: keyed ? p.key : [columns[0]?.name || "id"],
      ...(rowLinks.length ? { links: rowLinks } : {}),
      bind,
    };
    mappings[p.mapping] = mapping;
    items[`mapping.${p.mapping}`] = {
      toml: toml({ mappings: { [p.mapping]: mapping } }),
      status: "proposed",
      rationale: `Loads every row of ${p.connector.name} ${p.name} as a ${p.type}${rowLinks.length ? `, linked through ${rowLinks.map((l) => l.link).join(", ")}` : ""}.`,
      serves: ["key", ...(rowLinks.length ? ["join"] : [])],
    };
  }

  // From text alone: Contracts its documents create, with when each was
  // signed and how long it runs. As the agent probes a set its route reads
  // (contract 4.20.0), sample documents of the first set state a notice
  // period too, which a route of its own reads; and it says why it left
  // out what it didn't route, one entry of each kind (contract 4.19.0).
  const extractions: Record<string, Record<string, unknown>> = {};
  if (!picked.length && texts.length) {
    const contract = {
      description: "An agreement its documents describe, known by its title.",
      props: {
        signed_on: "date",
        term_months: "integer",
        notice_days: "integer",
      },
    };
    types.Contract = contract;
    items["type.Contract"] = {
      toml: toml({ types: { Contract: contract } }),
      status: "proposed",
      rationale: "The documents read as agreements, each one Contract.",
      serves: [],
    };
    const route = {
      documents: texts.map((t) => t.id),
      types: {
        Contract: { create: true, props: ["signed_on", "term_months"] },
      },
    };
    extractions.contracts = route;
    items["extraction.contracts"] = {
      toml: toml({ extractions: { contracts: route } }),
      status: "proposed",
      rationale: `Reads a Contract from each document of ${texts.map((t) => t.name).join(" and ")}.`,
      serves: [],
    };
    const sample = texts[0]!,
      probe = `probe_${sample.id.replace(/[^A-Za-z0-9]/g, "_")}`;
    const found = {
      documents: [sample.id],
      types: { Contract: { create: false, props: ["notice_days"] } },
    };
    extractions[probe] = found;
    items[`extraction.${probe}`] = {
      toml: toml({ extractions: { [probe]: found } }),
      status: "proposed",
      rationale: `3 of 4 sample documents of ${sample.name} state a Contract’s notice period, which no route asked for.`,
      serves: ["probe"],
    };
    leftOut.push(
      {
        what: texts[texts.length - 1]!.id,
        reason: "Not assessed: the turn’s budget ran out first.",
        because: "not_assessed",
      },
      // Quoting the user's own words: only with a goal.
      ...(goal
        ? [
            {
              what: "Contract.renewal_terms",
              reason: "The goal leaves renewals out.",
              because: { user_asked: { said: goal } },
            },
          ]
        : []),
      {
        what: "Contract.term_months",
        reason: "Stated again in later amendments.",
        because: {
          documents_state: { route: "contracts", item: "Contract.term_months" },
        },
      },
    );
  }
  const ontologyToml = toml({ version: "draft", types, links }),
    mappingsToml = toml({
      version: "draft",
      ontology: "draft",
      mappings,
      ...(Object.keys(extractions).length ? { extractions } : {}),
      ...(Object.keys(enrichments).length ? { enrichments } : {}),
    });
  const connectors = [...new Set(picked.map((p) => p.connector.name))];
  const summary = [
    picked.length
      ? `A first draft from ${picked.length} ${picked.length === 1 ? "table" : "tables"} in ${connectors.join(" and ")}${goal ? `, for: “${goal}”` : ""}.`
      : `A first draft from the documents of ${texts.map((t) => t.name).join(" and ")}${goal ? `, for: “${goal}”` : ""}.`,
    `**Types and keys**\n${[...plan.map((p) => `- ${p.type}${p.key.length ? `, keyed by ${p.key.join(" and ")}` : ", with no key yet"}.`), ...(types.Contract && !plan.length ? ["- Contract, created from each document."] : [])].join("\n")}`,
    `**Links**\n- ${Object.keys(links).length} ${Object.keys(links).length === 1 ? "link" : "links"}, each from a declared foreign key.`,
  ].join("\n\n");
  const tokens = 4000 + 1500 * picked.length;
  return {
    format: "agent_bundle",
    rules: { count: 0, evaluated: 0 },
    status: questions.length ? "needs_input" : "done",
    ontology_toml: ontologyToml,
    mappings_toml: mappingsToml,
    draft: {
      ontology_toml: ontologyToml,
      mappings_toml: mappingsToml,
      draft: {
        rev: 1,
        base_version: null,
        items,
        left_out: leftOut,
        questions,
      },
    },
    questions,
    summary,
    usage: {
      input: 12,
      cache_read: tokens * 6,
      cache_write: tokens,
      output: Math.round(tokens / 4),
      usd: Math.round(tokens * 0.000012 * 1e4) / 1e4,
    },
  };
}

/**
 * What the agent proposes for a people table's type (`props`, from its
 * columns): its names, its clues as identifiers, the props the profiles fill
 * and the item; or, when its people can't be looked up well, why.
 */
function enrichmentOf(
  source: string,
  props: Record<string, string>,
):
  | {
      names: string[];
      identifiers: Record<string, string>;
      props: Record<string, string>;
      item: Record<string, unknown>;
      clues: ReturnType<typeof measureClues>;
    }
  | { reason: { what: string; reason: string } } {
  // The table, as the version page names it: "Shop database · people".
  const what = source;
  const name = ["full_name", "name"].find((c) => props[c] === "string"),
    email = ["email", "work_email"].find((c) => props[c] === "string"),
    linkedin = ["linkedin_url", "linkedin"].find((c) => props[c] === "string");
  if (!name || (!email && !linkedin))
    return {
      reason: {
        what,
        reason:
          "People enrichment needs a full name, and a work email or LinkedIn URL to look people up by.",
      },
    };
  const clues = measureClues(
    PEOPLE.map((r) => ({
      key: r.contact_id,
      name: r.full_name || "",
      email: email ? r.email : undefined,
      linkedin: linkedin ? r.linkedin_url : undefined,
    })),
  );
  if (clues.usable * 2 < clues.people || clues.shared)
    return {
      reason: {
        what,
        reason: `People enrichment needs half the people to have a usable email or LinkedIn URL, none shared: ${clues.usable} of ${clues.people} have one${clues.shared ? `, ${clues.shared} shared` : ""}.`,
      },
    };
  return {
    names: [name],
    identifiers: {
      ...(email ? { [email]: "email" } : {}),
      ...(linkedin ? { [linkedin]: "exact" } : {}),
    },
    props: Object.fromEntries(PROFILE_DEFAULTS.map((d) => [d.prop, "string"])),
    item: {
      clues: {
        ...(email ? { email } : {}),
        ...(linkedin ? { linkedin_url: linkedin } : {}),
      },
      props: Object.fromEntries(PROFILE_DEFAULTS.map((d) => [d.prop, d.field])),
    },
    clues,
  };
}

// Request words a title leaves out ("Trace orders through returns" is titled
// "Orders through returns"), and the small words it doesn't end on.
const REQUEST =
  /^(?:(?:please|help|us|me|our|my|we|i|to|want|need|would|like|trace|track|show|find|see|know|understand|which|what|how|who|why|when|where|the|a|an)\s+)+/i;
const DANGLING =
  /(?:\s+(?:and|or|of|for|from|to|with|in|on|by|the|a|an|its|their|our|who|that|which))+$/i;

/**
 * The mock's stand-in for the model that titles a generation when it is
 * created: the first clause of the goal's first sentence, without its request
 * words or closing punctuation, in sentence case and whole words within 60
 * characters; "" for no goal. Deterministic, and unlike the pages' own
 * fallback for an untitled generation, so tests can tell the two apart.
 */
export function draftTitle(goal: string): string {
  const first = goal
    .trim()
    .split(/(?<=[.!?])\s|\n/)[0]!
    .trim();
  const phrase = (first.replace(REQUEST, "") || first)
    .split(/\s*[,;:\u2013\u2014]\s+|\s+-\s+/)[0]!
    .replace(/[\s.!?:;,]+$/, "");
  // Whole words while they fit; one longer word is cut.
  const ws = phrase.split(/\s+/),
    over = ws.findIndex(
      (_, i) => [...ws.slice(0, i + 1).join(" ")].length > 60,
    );
  const kept = [...(over < 0 ? ws : ws.slice(0, Math.max(over, 1))).join(" ")]
    .slice(0, 60)
    .join("")
    .replace(DANGLING, "");
  return kept.charAt(0).toUpperCase() + kept.slice(1);
}

// ---------------------------------------------------------------- Plans

/**
 * One source of a draft proposal's inventory (plan_request's draft
 * sources): its agent id (a table's src_…, a file's document id, a set's
 * id), its kind and name, the group its name puts it in (a table's schema,
 * else its connection; a file's set; "documents" for a set), and the ids of
 * the tables its foreign keys reference.
 */
export type PlanSource = {
  id: string;
  kind: "table" | "file" | "set";
  name: string;
  group: string;
  references: string[];
};

/** A group's name as a subgraph name: lower-case, `_` for the rest, never reserved. */
function groupName(group: string, taken: Set<string>): string {
  const base =
    group
      .toLowerCase()
      .replace(/[^a-z0-9_]+/g, "_")
      .replace(/^[^a-z]+/, "")
      .replace(/_+$/, "")
      .slice(0, 48) || "part";
  let name = subgraphName(base) ? base : `${base}_part`;
  for (let n = 2; taken.has(name); n++) name = `${base}_${n}`;
  taken.add(name);
  return name;
}

/**
 * The mock's stand-in for the ontology agent's Plan call in draft mode: its
 * sources grouped by schema (or connection, set), the tables referenced
 * from two or more groups drafted first as `core`, used by every group
 * that references them; a group over `unitCap` sources split in parts
 * (over_cap_split), and past 16 subgraphs the last merged
 * (too_many_subgraphs). One group in all suggests one draft. Deterministic.
 */
export function proposePlan(
  sources: readonly PlanSource[],
  unitCap: number,
): Extract<AgentPlanResult, { draft: unknown }> {
  const findings: AgentPlanFinding[] = [];
  const groupOf = new Map(sources.map((s) => [s.id, s.group]));
  // The tables groups other than their own reference.
  const referrers = new Map<string, Set<string>>();
  for (const s of sources)
    for (const r of s.references) {
      const own = groupOf.get(r);
      if (own === undefined) continue;
      const by = referrers.get(r) ?? new Set<string>();
      by.add(s.group);
      referrers.set(r, by);
    }
  const core = new Set(
    sources
      .filter((s) => (referrers.get(s.id)?.size ?? 0) >= 2)
      .map((s) => s.id),
  );
  const groups = new Map<string, PlanSource[]>();
  for (const s of sources) {
    if (core.has(s.id)) continue;
    groups.set(s.group, [...(groups.get(s.group) ?? []), s]);
  }
  const taken = new Set<string>(),
    entries: AgentPlanEntry[] = [];
  if (core.size) {
    taken.add("core");
    entries.push({
      name: "core",
      description: "What the other subgraphs share.",
      uses: [],
      sources: sources.filter((s) => core.has(s.id)).map((s) => s.id),
    });
  }
  for (const [group, members] of groups) {
    const name = groupName(group, taken),
      uses =
        core.size && members.some((m) => m.references.some((r) => core.has(r)))
          ? ["core"]
          : [];
    const parts = Math.max(1, Math.ceil(members.length / Math.max(1, unitCap)));
    const names = [
      name,
      ...Array.from({ length: parts - 1 }, (_, i) =>
        groupName(`${name}_${i + 2}`, taken),
      ),
    ];
    if (parts > 1)
      findings.push({
        kind: "over_cap_split",
        subgraph: name,
        into: names,
        units: members.length,
      });
    names.forEach((n, i) =>
      entries.push({
        name: n,
        description: `Everything from ${group}.`.slice(0, 240),
        uses,
        sources: members.slice(i * unitCap, (i + 1) * unitCap).map((m) => m.id),
      }),
    );
  }
  while (entries.length > 16) {
    const last = entries.pop()!,
      into = entries[entries.length - 1]!;
    into.sources = [...into.sources, ...last.sources];
    into.uses = [...new Set([...into.uses, ...last.uses])].filter(
      (u) => u !== into.name,
    );
    findings.push({
      kind: "too_many_subgraphs",
      subgraph: last.name,
      into: into.name,
    });
  }
  const names = entries.map((e) => e.name);
  return {
    status: "done",
    findings,
    draft: {
      suggest: entries.length > 1 ? "plan" : "one_draft",
      reason:
        entries.length > 1
          ? `${names.slice(0, -1).join(", ")} and ${names.at(-1)} share little${core.size ? " beyond core" : ""}: each drafts on its own.`
          : "These sources hang together: one draft covers them.",
      subgraphs: entries,
      left_out: [],
    },
    usage: {
      input: 1200,
      cache_read: 0,
      cache_write: 0,
      output: 300,
      usd: 0.04,
    },
  };
}

/**
 * The mock's stand-in for the ontology agent's Plan call in split mode: a
 * version's types grouped by where they come from (`groupOf` names a
 * mapping's source's group: a table's schema, else its connection; a
 * file's set; "documents" for a set). Types one mapping creates, or one
 * route writes, stay together, since neither may span subgraphs: such a
 * bundle takes the group of the first mapping that creates one of them,
 * else "documents" when a route writes it, else `core`. A bundle linked to
 * from two or more other groups goes to `core` too, listed first. Each
 * group is a subgraph; past 16 the last are merged (too_many_subgraphs).
 * The exports and uses its links need are added, as the agent's fit adds
 * them; relations, rules and constraints are left to Foundry. A version
 * without types fails. Deterministic.
 */
export function proposeSplit(
  bundle: AgentBundle,
  groupOf: (sourceId: string) => string | undefined,
): Extract<AgentPlanResult, { partition: unknown }> | AgentPlanFailed {
  const usage = {
    input: 900,
    cache_read: 0,
    cache_write: 0,
    output: 200,
    usd: 0.03,
  };
  const types = bundle.ontology.ok ? bundle.ontology.value.types : [];
  if (!types.length)
    return {
      status: "failed",
      error: "this version has no types to group into subgraphs",
      failure: null,
      usage,
    };
  const mappings = bundle.mappings.ok ? bundle.mappings.value : [];
  const routes = bundle.routes.ok ? bundle.routes.value : [];
  // Bundles of types that must share a subgraph, by a union-find over what
  // each mapping creates and each route writes.
  const parent = new Map<string, string>();
  const root = (t: string): string => {
    const p = parent.get(t);
    return p === undefined || p === t ? t : root(p);
  };
  const join = ([first, ...rest]: string[]) => {
    for (const t of rest) {
      const a = root(first!),
        b = root(t);
      if (a !== b) parent.set(b, a);
    }
  };
  for (const m of mappings)
    join(m.bindings.filter((b) => b.missing === "create").map((b) => b.type));
  for (const r of routes) join(r.types.map((t) => t.name));
  const group = new Map<string, string>();
  for (const m of mappings) {
    const g = groupOf(mappingSource(mappings, m) || "");
    for (const b of m.bindings)
      if (b.missing === "create" && g && !group.has(root(b.type)))
        group.set(root(b.type), g);
  }
  for (const r of routes)
    for (const t of r.types)
      if (!group.has(root(t.name))) group.set(root(t.name), "documents");
  const links = bundle.ontology.ok ? bundle.ontology.value.links : [];
  const referrers = new Map<string, Set<string>>();
  for (const l of links) {
    const from = group.get(root(l.from)),
      to = group.get(root(l.to));
    if (!from || !to || from === to) continue;
    referrers.set(
      root(l.to),
      (referrers.get(root(l.to)) ?? new Set()).add(from),
    );
  }
  const CORE = "core";
  const homeGroup = (t: string) =>
    (referrers.get(root(t))?.size ?? 0) >= 2
      ? CORE
      : (group.get(root(t)) ?? CORE);
  const groups = [...new Set(types.map((t) => homeGroup(t.name)))].sort(
    (a, b) => (a === CORE ? -1 : b === CORE ? 1 : 0),
  );
  const taken = new Set<string>(),
    names = new Map(groups.map((g) => [g, groupName(g, taken)]));
  const findings: AgentPlanFinding[] = [];
  const kept = groups.slice(0, 16);
  for (const g of groups.slice(16))
    findings.push({
      kind: "too_many_subgraphs",
      subgraph: names.get(g)!,
      into: names.get(kept.at(-1)!)!,
    });
  const nameOf = (g: string) => names.get(kept.includes(g) ? g : kept.at(-1)!)!;
  const partition: OntologyPartition = {
    subgraphs: Object.fromEntries(
      kept.map((g) => [
        names.get(g)!,
        {
          description:
            g === CORE
              ? "What the other subgraphs share."
              : `Everything from ${g}.`.slice(0, 240),
          uses: [],
          exports: [],
        },
      ]),
    ),
    // As the engine writes a plan: every key, relations, rules and
    // constraints left to Foundry's placement.
    homes: {
      types: Object.fromEntries(
        types.map((t) => [t.name, nameOf(homeGroup(t.name))]),
      ),
      relations: {},
      rules: {},
      constraints: {},
    },
  };
  addCrossings(bundle, partition);
  return { status: "done", findings, partition, usage };
}

type AgentPlanFailed = Extract<AgentPlanResult, { status: "failed" }>;
