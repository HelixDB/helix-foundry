import * as toml from "smol-toml";
import type * as wfe from "../../src/shared/wfe";
import {
  batchEnrichmentRefusal,
  editBoundaryProblem,
  editItem,
  editTables,
  leftBehind,
  validateEdit,
  type EditKind,
} from "../../src/web/areas/ontology/edit-model";
import {
  readAgentBundle,
  readRuleCounts,
} from "../../src/web/areas/ontology/model";
import * as removal from "../../src/web/areas/ontology/removal";
import * as subgraphs from "../../src/web/areas/ontology/subgraphs";

/**
 * What the mock's Revise measures edited rules on: no comparable load; a
 * comparable one, of which it reads no entity (the engine's `unmeasured:
 * "entities"`); or one measuring would take past its budget.
 */
export type MockLoad = "none" | "comparable" | "over_budget";

/**
 * Why an edit is outside Revise's allowlist, as the engine says it of a
 * `subgraph.*` item (contract 2.3).
 */
const SUBGRAPH_NOT_ALLOWED =
  "Edit only extraction routes, rules, constraints and the People enrichment item; an existing type's identifiers, and new props that the enrichment item, a route or a mapping of the revision fills; an existing mapping's new props, bound from its table's columns; or a new link the enrichment item's work history states or a route reads. Remove those, or an existing mapping, type, link or relation; a competency question or a link's or relation's declaration only with what it refers to; subgraphs change with a partition, but for dropping exports of types the batch removes.";

/**
 * Whether a put of a subgraph's table only drops exports of types the batch
 * removes, which is all of a subgraph an edit may change.
 */
function onlyUnexports(
  bundle: ReturnType<typeof readAgentBundle>,
  edit: wfe.OntologyEdit,
  edits: wfe.OntologyEdit[],
): boolean {
  const name = editItem(edit).slice("subgraph.".length),
    was =
      bundle.layout.kind === "split" &&
      bundle.layout.subgraphs.find((s) => s.name === name);
  if (!was || !edit.put) return false;
  const kept = was.exports.filter(
    (t) => !edits.some((e) => !e.put && editItem(e) === `type.${t}`),
  );
  return (
    kept.length < was.exports.length &&
    edit.put.toml.trim() ===
      subgraphs.renderSubgraph({ ...was, exports: kept }).trim()
  );
}

/** A boundary problem as the engine's finding. */
const finding = (p: subgraphs.BoundaryProblem): wfe.OntologyReviseFinding => ({
  code: p.code,
  boundary: p.boundary,
  item_id: p.itemId,
  message: p.message,
});

/**
 * The open lint finding every `revised` result carries under the mock's
 * `reviseLint` knob, as the engine's does for a draft with open lint: on the
 * draft's first type, and no problem of the revision.
 */
const lintFinding = (
  bundle: ReturnType<typeof readAgentBundle>,
): wfe.OntologyReviseFinding[] => {
  const type = bundle.ontology.ok ? bundle.ontology.value.types[0] : undefined;
  return type
    ? [
        {
          code: "Lint",
          item_id: `type.${type.name}`,
          message: `Sentences: the description of \`${type.name}\` should be one or two sentences.`,
        },
      ]
    : [];
};

/**
 * The mock's Revise for a partition (contract 3.3): the version split into
 * the plan's subgraphs, or the plan refused with every boundary finding.
 * `checkPlan` alone decides, so the mock, the split editor's instant list
 * and the engine say the same words. Nothing is measured: a revised result
 * has no cards, the parent's rule counts as they are (also when some rule
 * is unevaluated), and no finding but the draft's own lint (`lint`). Its
 * definition differs from the parent's in membership only: ontology.toml
 * with the cut written in, the draft's `subgraph.<name>` items (those of
 * dropped subgraphs removed), each homed item's snippet with its `subgraph`
 * line and nothing else of it changed, and `rev` one up.
 */
export function splitDefinition(
  definition: Record<string, unknown>,
  partition: wfe.OntologyPartition,
  lint = false,
): wfe.OntologyReviseResult & { definition?: Record<string, unknown> } {
  const bundle = readAgentBundle(definition);
  // The API refuses a partition of no subgraph before the engine sees it.
  if (!Object.keys(partition.subgraphs).length)
    return {
      status: "refused",
      findings: [
        {
          code: "InvalidEdit",
          item_id: null,
          message: "a partition declares 1 to 16 subgraphs",
        },
      ],
      cards: [],
    };
  const checked = subgraphs.checkPlan(bundle, partition);
  if ("problems" in checked)
    return {
      status: "refused",
      findings: checked.problems.map(finding),
      cards: [],
    };
  const { ontologyToml: ontology_toml, layout } = checked;
  if (layout.kind !== "split")
    throw new Error("a partition left the version whole");
  // Asserted before answering, as the engine does: the split changed
  // nothing but membership, from the parent as the engine renders it.
  if (
    subgraphs.withoutMembership(ontology_toml) !==
    subgraphs.withoutMembership(
      subgraphs.canonicalOntology(bundle.ontologyToml),
    )
  )
    throw new Error("the split changed more than subgraphs");
  const draft = structuredClone(
    (definition as wfe.AgentBundleDefinition).draft || {},
  );
  draft.draft ||= {};
  const items = (draft.draft.items ||= {});
  for (const id of Object.keys(items))
    if (id.startsWith("subgraph.")) delete items[id];
  for (const s of layout.subgraphs)
    items[`subgraph.${s.name}`] = {
      toml: subgraphs.renderSubgraph(s) + "\n",
      status: "user_edited",
      rationale: "User-authored revision.",
      serves: [],
      evidence_ids: [],
      basis: "process",
      pending: null,
    };
  const homes = {
    type: layout.homes.types,
    relation: layout.homes.relations,
    rule: layout.homes.rules,
    constraint: layout.homes.constraints,
  };
  for (const [id, item] of Object.entries(items)) {
    const [kind, name, part] = id.split(".");
    if (kind! in homes && name && part === undefined)
      item.toml = subgraphs.renderItem(
        item.toml,
        homes[kind as keyof typeof homes].get(name),
      );
  }
  draft.draft.rev = (draft.draft.rev || 0) + 1;
  const rules = readRuleCounts(definition.rules) || { count: 0, evaluated: 0 };
  return {
    status: "revised",
    findings: lint ? lintFinding(bundle) : [],
    cards: [],
    rules,
    definition: {
      ...structuredClone(definition),
      ontology_toml,
      draft: { ...draft, ontology_toml },
    },
  };
}

/** Deterministic mock of the engine's edit boundary, not a Datalog evaluator.
 * Constraints receive the engine's warn cap (no comparable load, or entities it
 * didn't read) and count as evaluated. Derived rules require measurements
 * and are refused. Past the budget, a revision with rules to measure is
 * refused with one `budget` finding and no cards, as the engine refuses it. No
 * counts claim measured data.
 *
 * A removal takes any item but a subgraph or a gap (contract 4.51.0): what
 * the batch leaves that refers to one is a Validation finding naming it, and
 * a question or a declaration that refers to nothing removed is
 * EditNotAllowed.
 *
 * Subgraphs change with a partition only: an edit of a `subgraph.*` item is
 * EditNotAllowed, but for dropping its exports of removed types. A rule or
 * constraint put carries its `subgraph` on a split
 * version, and may change it; one without it, naming an undeclared one, or
 * naming any on a whole version is a Validation finding with its `boundary`
 * (editBoundaryProblem). The files the edits leave are checked as any definition's
 * (the structure of their subgraphs, then the crossings), each problem a
 * finding with its `boundary`, so an edit on a split version that breaks a
 * boundary is refused with the sentence that carries the fix. `lint` adds
 * the draft's one open lint finding to a revised result (the `reviseLint`
 * knob).
 */
export function reviseDefinition(
  definition: Record<string, unknown>,
  edits: wfe.OntologyEdit[],
  load: MockLoad,
  lint = false,
): wfe.OntologyReviseResult & { definition?: Record<string, unknown> } {
  const bundle = readAgentBundle(definition);
  const findings: wfe.OntologyReviseFinding[] = [];
  const cards: wfe.OntologyReviseCard[] = [];
  let ontology = toml.parse(bundle.ontologyToml) as Record<string, any>;
  let mappings = toml.parse(bundle.mappingsToml) as Record<string, any>;
  let questions: removal.Files["questions"] = new Map(
    bundle.competency.map((q) => [q.id, q.path]),
  );
  const draft = structuredClone(
    (definition as wfe.AgentBundleDefinition).draft || {},
  );
  draft.draft ||= {};
  draft.draft.items ||= {};
  const items = draft.draft.items;
  for (const edit of edits) {
    const itemId = editItem(edit);
    if (itemId.startsWith("subgraph.") && onlyUnexports(bundle, edit, edits)) {
      const put = toml.parse(edit.put!.toml).subgraphs as Record<string, any>;
      ontology.subgraphs = { ...ontology.subgraphs, ...put };
      items[itemId] = {
        ...items[itemId],
        toml: edit.put!.toml,
        status: "user_edited",
      };
      continue;
    }
    if (itemId.startsWith("subgraph.")) {
      findings.push({
        code: "EditNotAllowed",
        message: SUBGRAPH_NOT_ALLOWED,
        item_id: itemId,
      });
      continue;
    }
    // What a rule or constraint put gets wrong about its subgraph is the
    // engine's validation, with its boundary: never an invalid edit.
    const boundary = editBoundaryProblem(bundle, edit);
    if (boundary) {
      findings.push(finding(boundary));
      continue;
    }
    const error = validateEdit(bundle, edit, edits);
    if (error) {
      findings.push({
        code: error.startsWith("EditNotAllowed:")
          ? "EditNotAllowed"
          : // validate_enrichments' errors
            error.startsWith("Enrichment")
            ? "Validation"
            : "InvalidEdit",
        message: error,
        item_id: itemId,
      });
      continue;
    }
    if (!edit.put) {
      // A question or a declaration goes only with what it refers to.
      if (
        (itemId.startsWith("cq.") || itemId.split(".").length > 2) &&
        !leftBehind(
          bundle,
          edits.filter((e) => e !== edit),
        ).some((t) => t.itemId === itemId)
      ) {
        findings.push({
          code: "EditNotAllowed",
          item_id: itemId,
          message: `\`${itemId}\` refers to nothing the batch removes, so it stays: a revision removes a competency question, or a declaration of a link or relation, only with what it refers to.`,
        });
        continue;
      }
      ({ ontology, mappings, questions } = removal.without(
        { ontology, mappings, questions },
        itemId,
      ) as {
        ontology: Record<string, any>;
        mappings: Record<string, any>;
        questions: removal.Files["questions"];
      });
      for (const id of Object.keys(items))
        if (id === itemId || id.startsWith(`${itemId}.`)) delete items[id];
      for (const doc of [ontology, mappings])
        for (const [table, value] of Object.entries(doc))
          if (value && typeof value === "object" && !Object.keys(value).length)
            delete doc[table];
    } else {
      const [kind, name] = itemId.split(".") as [EditKind, string];
      const table = editTables[kind],
        doc =
          kind === "extraction" || kind === "enrichment" ? mappings : ontology;
      const value = (toml.parse(edit.put.toml)[table] as Record<string, any>)[
        name
      ];
      doc[table] = { ...doc[table], [name]: value };
      const { clues: _, ...before } = items[itemId] || { toml: "" };
      items[itemId] = {
        ...before,
        toml: edit.put.toml,
        status: "user_edited",
        // A new link serves what its type serves.
        ...(kind === "link" && !items[itemId]
          ? { serves: items[`type.${value.from}`]?.serves || [] }
          : {}),
      };
    }
  }
  // Confidence measured an item's type as it was: an edit to it drops it
  // (a put of the item itself already did).
  for (const [name, e] of Object.entries(mappings.enrichments || {}) as [
    string,
    any,
  ][])
    if (edits.some((x) => editItem(x) === `type.${e.type}`))
      delete items[`enrichment.${name}`]?.clues;
  // What the batch leaves that refers to an item it takes, each named.
  if (!findings.length)
    for (const t of leftBehind(bundle, edits))
      findings.push({
        code: "Validation",
        item_id: t.itemId,
        message: t.itemId.startsWith("subgraph.")
          ? `\`${t.itemId}\` exports \`${t.needs.slice("type.".length)}\`, which would no longer be there; put \`${t.itemId}\` without that in the same batch`
          : `${t.why.replace(/\.$/, "")}, which the batch removes; remove \`${t.itemId}\` in the same batch`,
      });
  // Revise then validates the whole revised draft: an edit to a type or a
  // route that breaks the People enrichment item is refused against it.
  const left = findings.length
    ? undefined
    : batchEnrichmentRefusal(bundle, edits);
  if (left)
    findings.push({
      code: "Validation",
      message: left.message,
      item_id: left.itemId,
    });
  if (findings.length) return { status: "refused", findings, cards };
  // Then the subgraphs of the files the edits leave: every boundary error,
  // together.
  const crossed = subgraphs.checkFile(
    toml.stringify(ontology),
    toml.stringify(mappings),
  );
  if (crossed.length)
    return { status: "refused", findings: crossed.map(finding), cards };
  // Propagate today through named predicates, so an indirect time-dependent
  // constraint is also refused. This mock handles named rule dependencies;
  // The engine owns parsing, type inference and complete semantic validation.
  const rules = Object.entries(ontology.rules || {}) as [string, any][];
  const time = new Set(
    rules
      .filter(([, r]) => /\btoday\b/.test(r.datalog))
      .map(([, r]) => String(r.datalog).match(/^\s*(\w+)\s*\(/)?.[1])
      .filter((s): s is string => !!s),
  );
  for (let n = 0; n < rules.length; n++)
    for (const [, rule] of rules) {
      if (
        [...time].some((p) => new RegExp(`\\b${p}\\s*\\(`).test(rule.datalog))
      ) {
        const head = String(rule.datalog).match(/^\s*(\w+)\s*\(/)?.[1];
        if (head) time.add(head);
      }
    }
  for (const [name, constraint] of Object.entries(
    ontology.constraints || {},
  ) as [string, any][]) {
    if (
      /\btoday\b/.test(constraint.datalog) ||
      [...time].some((p) =>
        new RegExp(`\\b${p}\\s*\\(`).test(constraint.datalog),
      )
    )
      findings.push({
        code: "Validation",
        item_id: `constraint.${name}`,
        message:
          "TimeInConstraint: today is allowed in rules, but cannot be reached by a constraint.",
      });
  }
  const measured = edits.filter((e) =>
    /^(rule|constraint)\./.test(editItem(e)),
  );
  if (load === "over_budget" && !findings.length && measured.some((e) => e.put))
    return {
      status: "refused",
      findings: [
        {
          code: "budget",
          item_id: null,
          message:
            "Measuring the revision on the load needs more than its budget (rule instances); no revision was accepted.",
        },
      ],
      cards: [],
    };
  for (const edit of measured) {
    const itemId = editItem(edit);
    if (load === "none")
      findings.push({
        code: "no_comparable_load",
        item_id: itemId,
        message:
          "Load a version with the same types, links and properties before evaluating these changes.",
      });
    if (edit.put) {
      const derived = itemId.startsWith("rule.");
      if (derived)
        findings.push({
          code: "Evaluation",
          item_id: itemId,
          message:
            "Mock has no load evaluator; derived rules require measurements.",
        });
      const card: wfe.AgentEvidenceCard = {
        rev: draft.draft.rev || 0,
        sample:
          load === "none"
            ? "Mock preview only; no source data measured."
            : "Mock preview only; no entity of the load read.",
        instances: 0,
        confirmed: 0,
        added: 0,
        contradicted: 0,
        unmeasurable: true,
        precision: null,
        failure_rate_bound: null,
        violations: [],
        subjects: 0,
        violation_rate: null,
        review_facts: 0,
        unrepresentable: 0,
        counterexamples: [],
        unmeasured: load === "none" ? "load" : "entities",
        reason:
          "Mock preview only. Rule evaluation requires the Revise worker.",
      };
      const verdict = derived ? "refused" : "warn";
      cards.push({ item: itemId, verdict, card });
      items[itemId] = {
        ...items[itemId]!,
        verdict,
        card,
        pending: null,
      };
      if (!derived) {
        const name = itemId.slice("constraint.".length);
        if (ontology.constraints[name].severity === "block")
          ontology.constraints[name].severity = "warn";
        items[itemId]!.toml = toml.stringify({
          constraints: { [name]: ontology.constraints[name] },
        });
      }
    }
  }
  if (
    findings.some((f) => f.code !== "no_comparable_load" && f.code !== "Lint")
  )
    return { status: "refused", findings, cards };
  const ontology_toml = toml.stringify(ontology),
    mappings_toml = toml.stringify(mappings);
  // The engine counts inference declarations too, but not cardinality/required dry-run gates.
  const gates = [
    ...Object.keys(ontology.rules || {}).map((name) => `rule.${name}`),
    ...Object.keys(ontology.constraints || {}).map(
      (name) => `constraint.${name}`,
    ),
    ...Object.keys(items).filter((id) =>
      /^(link|relation)\.[^.]+\.(implies\.|inverse_of$|symmetric$|transitive$|chain\.)/.test(
        id,
      ),
    ),
  ];
  const count = gates.length;
  const evaluated = gates.filter(
    (id) =>
      items[id]?.card &&
      !items[id]?.pending &&
      ["rule", "warn"].includes(items[id]?.verdict || ""),
  ).length;
  if (evaluated !== count)
    return {
      status: "refused",
      findings: [
        ...findings,
        {
          code: "Evaluation",
          item_id: null,
          message: "Mock cannot evaluate every rule in this draft.",
        },
      ],
      cards,
    };
  return {
    status: "revised",
    findings: [...findings, ...(lint ? lintFinding(bundle) : [])],
    cards,
    rules: { count, evaluated },
    definition: {
      ...structuredClone(definition),
      ontology_toml,
      mappings_toml,
      draft: { ...draft, ontology_toml, mappings_toml },
      rules: { count, evaluated },
    },
  };
}

/**
 * Comparable (the engine's `comparable`): the draft `a` has
 * the loaded version `b`'s types, keys, props and links, and may add props
 * and link definitions; identifiers and rules may differ.
 */
export function comparableSchema(
  a: Record<string, unknown>,
  b: Record<string, unknown>,
): boolean {
  if (a.format !== "agent_bundle" || b.format !== "agent_bundle") return false;
  const read = (d: Record<string, unknown>) =>
    toml.parse(readAgentBundle(d).ontologyToml) as Record<string, any>;
  const stable = (v: any): any =>
    Array.isArray(v)
      ? v.map(stable)
      : v && typeof v === "object"
        ? Object.fromEntries(
            Object.entries(v)
              .sort(([a], [b]) => a.localeCompare(b))
              .map(([k, v]) => [k, stable(v)]),
          )
        : v;
  const same = (x: unknown, y: unknown) =>
    JSON.stringify(stable(x)) === JSON.stringify(stable(y));
  const draft = read(a),
    loaded = read(b);
  const types = (o: Record<string, any>): Record<string, any> => o.types || {},
    links = (o: Record<string, any>): Record<string, any> => o.links || {},
    shape = (l: any) => ({
      from: l.from,
      to: l.to,
      props: l.props || {},
      identity: l.identity,
    });
  return (
    same(Object.keys(types(draft)).sort(), Object.keys(types(loaded)).sort()) &&
    Object.entries(types(loaded)).every(([name, t]) => {
      const d = types(draft)[name];
      return (
        same(d.key, t.key) &&
        Object.entries(t.props || {}).every(
          ([prop, type]) => (d.props || {})[prop] === type,
        )
      );
    }) &&
    Object.entries(links(loaded)).every(
      ([name, l]) =>
        !!links(draft)[name] && same(shape(links(draft)[name]), shape(l)),
    )
  );
}
