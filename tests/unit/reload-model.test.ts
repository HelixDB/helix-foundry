import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { readAgentBundle } from "@/web/areas/ontology/model";
import {
  changedSubgraphs,
  confinement,
  needsFullLoad,
  newestReload,
  notConfinedText,
  offersReload,
  reloadButtonText,
  reloadCostText,
  reloadJobText,
  refusedKinds,
  reloadChoices,
  reloadEnabled,
  reloadParam,
  reextractRoutes,
  rereadSetIds,
  rereadText,
  rowNote,
  scopeReloadNotes,
  selectionProblem,
  subgraphStatusText,
  tablesBehindText,
  tickedParts,
  unconfinedPhrase,
  type ReloadChoices,
  type Unconfined,
} from "@/web/areas/ontology/reload-model";
import { layoutOf } from "@/web/areas/ontology/subgraphs";
import type {
  FoundryLoad,
  FoundryLoadSubgraph,
  GraphJob,
  OntologyVersion,
} from "@/shared/wfe";

// The site's model of reloading some subgraphs of the current load: its
// port of the engine's remap judge (heal's fold::confined, contract 4.50.0)
// held to the engine's own case table (tests/unit/__fixtures__/
// confined_cases.json, vendored by pnpm contract:sync), the backend's words
// for a refused remap, and every arm of what the dialog, the rows and
// ?reload= offer.

type Case = {
  name: string;
  selection: string[];
  from_ontology_toml: string;
  from_mappings_toml: string;
  to_ontology_toml: string;
  to_mappings_toml: string;
  expected:
    | {
        confined: {
          subgraphs: string[];
          reextract_routes: string[];
          sweep_types: string[];
        };
      }
    | { needs_load: Unconfined[] };
};

const CASES: Case[] = JSON.parse(
  readFileSync("tests/unit/__fixtures__/confined_cases.json", "utf8"),
);

const bundle = (ontology_toml: string, mappings_toml: string) =>
  readAgentBundle({ ontology_toml, mappings_toml });
const sides = (c: Case) =>
  [
    bundle(c.from_ontology_toml, c.from_mappings_toml),
    bundle(c.to_ontology_toml, c.to_mappings_toml),
  ] as const;
const byName = (name: string) => {
  const c = CASES.find((x) => x.name === name);
  if (!c) throw new Error(`no case ${name}`);
  return c;
};

describe("the engine's remap case table", () => {
  it("holds cases of both verdicts", () => {
    expect(CASES.length).toBeGreaterThanOrEqual(40);
    expect(CASES.some((c) => "confined" in c.expected)).toBe(true);
    expect(CASES.some((c) => "needs_load" in c.expected)).toBe(true);
  });

  for (const c of CASES)
    it(`${c.name}: the same verdict as the engine`, () => {
      const [from, to] = sides(c);
      const got = confinement(from, to, c.selection);
      if ("confined" in c.expected) {
        expect(got).toEqual({
          kind: "confined",
          subgraphs: c.expected.confined.subgraphs,
          reextractRoutes: c.expected.confined.reextract_routes,
        });
        // The routes read again are the engine's, whatever is selected.
        expect(reextractRoutes(from, to)).toEqual(
          c.expected.confined.reextract_routes,
        );
        // The changed subgraphs are the engine's, and nothing refuses it.
        expect(changedSubgraphs(from, to)).toEqual(
          c.expected.confined.subgraphs,
        );
        expect(refusedKinds(from, to)).toEqual([]);
        return;
      }
      const why = c.expected.needs_load;
      expect(got).toEqual({ kind: "needs_load", why });
      const destroys = why.filter((w) => w.kind !== "outside_selection");
      if (destroys.length) {
        // A refused case is flagged refused whatever is selected, and
        // reads nothing again in place: it is a full load.
        expect(refusedKinds(from, to)).toEqual(destroys);
        expect(reextractRoutes(from, to)).toEqual([]);
        return;
      }
      // Only subgraphs left out: selecting what changed confines it.
      expect(refusedKinds(from, to)).toEqual([]);
      const changed = changedSubgraphs(from, to);
      expect(changed.filter((s) => !c.selection.includes(s))).toEqual(
        why.map((w) => w.subgraph),
      );
      expect(confinement(from, to, changed)).toEqual({
        kind: "confined",
        subgraphs: changed,
        reextractRoutes: reextractRoutes(from, to),
      });
    });
});

describe("confinement can't judge", () => {
  const c = byName("type_added");
  const [from, to] = sides(c);
  const whole = bundle(
    'version = "v1"\n[types.Account]\ndescription = "A customer."',
    'version = "m1"\nontology = "v1"',
  );

  it("a side that declares no subgraphs", () => {
    expect(confinement(whole, to, ["billing"])).toBeNull();
    expect(confinement(from, whole, ["billing"])).toBeNull();
    expect(changedSubgraphs(whole, to)).toEqual([]);
    expect(refusedKinds(from, whole)).toEqual([]);
  });

  it("a selected subgraph the version moved to doesn't declare", () => {
    expect(confinement(from, to, ["refunds"])).toBeNull();
  });

  it("a file that doesn't parse as written", () => {
    // The layout reads a split, but the file as written doesn't parse: the
    // walk judges written tables, so it says nothing.
    const broken = { ...to, mappingsToml: "[x" };
    expect(confinement(from, broken, ["billing"])).toBeNull();
    expect(changedSubgraphs(from, broken)).toEqual([]);
  });

  it("an integer is no float, as TOML has them", () => {
    const changed = c.to_ontology_toml.replace(
      'version = "draft"',
      'version = "draft"\nlimit = 1',
    );
    const floated = c.to_ontology_toml.replace(
      'version = "draft"',
      'version = "draft"\nlimit = 1.0',
    );
    const [a, b] = [
      bundle(changed, c.to_mappings_toml),
      bundle(floated, c.to_mappings_toml),
    ];
    expect(refusedKinds(a, b)).toEqual([
      { kind: "other", item: "limit", subgraph: null },
    ]);
    expect(refusedKinds(a, a)).toEqual([]);
  });

  it("refuses keys the formats don't know, as the engine's walk does", () => {
    const base = bundle(c.to_ontology_toml, c.to_mappings_toml);
    const refused = (ontology: string, mappings = c.to_mappings_toml) =>
      refusedKinds(base, bundle(ontology, mappings));
    expect(
      refused(
        c.to_ontology_toml.replace(
          "[types.Account]",
          '[types.Account]\ncolor = "red"',
        ),
      ),
    ).toEqual([
      { kind: "other", item: "types.Account.color", subgraph: "core" },
    ]);
    // A link's `required` and what it derives are swept for, but refused
    // beside a check that holds facts back, as `billing`'s `block`
    // constraint does; a field it doesn't know is refused.
    const link = (field: string) =>
      refused(
        c.to_ontology_toml.replace(
          "[links.invoice_for]",
          `[links.invoice_for]\n${field}`,
        ),
      );
    expect(link('color = "red"')).toEqual([
      { kind: "other", item: "links.invoice_for.color", subgraph: "billing" },
    ]);
    expect(link("transitive = true")).toEqual([
      {
        kind: "other",
        item: "links.invoice_for.transitive",
        subgraph: "billing",
      },
    ]);
    expect(
      refused(c.to_ontology_toml, `extra = "x"\n${c.to_mappings_toml}`),
    ).toEqual([{ kind: "other", item: "extra", subgraph: null }]);
    // The mappings' header changed but the same on both sides: nothing.
    const header = c.to_mappings_toml.replace(
      'ontology = "draft"',
      'ontology = "other"',
    );
    expect(header).not.toBe(c.to_mappings_toml);
    const other = bundle(c.to_ontology_toml, header);
    expect(refusedKinds(other, other)).toEqual([]);
    expect(refusedKinds(base, other)).toEqual([
      { kind: "mapping_header", item: "ontology", subgraph: null },
    ]);
    // An item that isn't a table is compared as it is.
    const odd = (v: string) =>
      bundle(
        c.to_ontology_toml.replace(
          "[rules.renewal_due]",
          `[rules]\nodd = ${v}\n\n[rules.renewal_due]`,
        ),
        c.to_mappings_toml,
      );
    expect(odd("1").layout.kind).toBe("split");
    expect(refusedKinds(odd("1"), odd("1"))).toEqual([]);
    expect(confinement(odd("1"), odd("2"), [])).toEqual({
      kind: "confined",
      subgraphs: [],
      reextractRoutes: [],
    });
  });

  it("refuses only the enrichment that changed", () => {
    const c = byName("enrichment");
    const leads = c.to_mappings_toml.replace(
      "[enrichments.people]",
      '[enrichments.leads]\ntype = "Contact"\n\n[enrichments.leads.clues]\nemail = "email"\n\n[enrichments.people]',
    );
    expect(leads).not.toBe(c.to_mappings_toml);
    const [base, next] = [
      bundle(c.to_ontology_toml, c.to_mappings_toml),
      bundle(c.to_ontology_toml, leads),
    ];
    expect(next.layout.kind).toBe("split");
    expect(refusedKinds(base, next)).toEqual([
      { kind: "enrichment", item: "enrichments.leads", subgraph: "core" },
    ]);
  });

  it("dates compare by what they say", () => {
    const at = (d: string) =>
      bundle(
        c.to_ontology_toml.replace(
          'version = "draft"',
          `version = "draft"\nsince = ${d}`,
        ),
        c.to_mappings_toml,
      );
    expect(refusedKinds(at("2026-01-01"), at("2026-01-01"))).toEqual([]);
    expect(refusedKinds(at("2026-01-01"), at("2026-01-02"))).toEqual([
      { kind: "other", item: "since", subgraph: null },
    ]);
    // A date is no string.
    expect(refusedKinds(at("2026-01-01"), at('"2026-01-01"'))).toHaveLength(1);
  });
});

describe("what a load's commits hold back", () => {
  // A load's commits hold back each fact that opens a `block` violation; a
  // remap only sweeps. So what feeds such a check refuses a remap in place.
  it("refuses a `block` constraint's change, and says so in the dialog", () => {
    const c = byName("constraint_changed");
    const [from, to] = sides(c);
    const why = refusedKinds(from, to);
    expect(why).toEqual([
      {
        kind: "other",
        item: "constraints.ended_after_started",
        subgraph: "billing",
      },
    ]);
    expect(notConfinedText(["billing"], 8, why)).toBe(
      "v8 changes the ontology in a way the load can't take in place: `ended_after_started` changed; load v8 in full",
    );
  });

  it("refuses a rule only beside a check that holds facts back", () => {
    for (const [name, refused] of [
      ["rule_added_far_from_any_held_back_fact", false],
      ["rule_added_near_a_one_valued_link", true],
      ["rule_changed", false],
      ["warn_constraint_changed", false],
      ["block_constraint_description_changed", false],
    ] as const) {
      const [from, to] = sides(byName(name));
      expect(refusedKinds(from, to).length > 0, name).toBe(refused);
    }
  });
});

describe("the backend's words for a remap that needs a full load", () => {
  // The golden the graph worker's notConfined is held to as well
  // (TestNotConfinedWordsTheEnginesCases), one sentence per refused case.
  const WORDS: Record<string, string> = JSON.parse(
    readFileSync("tests/unit/__fixtures__/not_confined_words.json", "utf8"),
  );
  const refused = CASES.flatMap((c) =>
    "needs_load" in c.expected
      ? [{ c, why: c.expected.needs_load as Unconfined[] }]
      : [],
  );

  it("has words for every refused case of the engine's table", () => {
    expect(Object.keys(WORDS).sort()).toEqual(
      refused.map(({ c }) => c.name).sort(),
    );
  });

  for (const { c, why } of refused)
    it(`${c.name}: worded as the graph worker words it`, () => {
      expect(notConfinedText(c.selection, 8, why)).toBe(WORDS[c.name]);
    });

  const sub = (kind: Unconfined["kind"], item: string, subgraph?: string) => ({
    kind,
    item,
    subgraph: subgraph ?? null,
  });

  it("words each kind as the graph worker does", () => {
    const table: [Unconfined, string][] = [
      [sub("type_removed", "types.Lead"), "`Lead` was removed"],
      [sub("link_removed", "links.owns"), "`owns` was removed"],
      [
        sub("prop_removed", "types.Lead.props.score"),
        "`Lead.score` was removed",
      ],
      [sub("key_changed", "types.Invoice.key"), "`Invoice`'s key changed"],
      [sub("key_changed", "links.owns.identity"), "`owns`'s key changed"],
      [
        sub("names_changed", "types.Invoice.names"),
        "`Invoice`'s names changed",
      ],
      [
        sub("identifiers_changed", "types.Invoice.identifiers"),
        "`Invoice`'s identifiers changed",
      ],
      [sub("link_ends_changed", "links.owns.to"), "`owns`'s ends changed"],
      [
        sub("prop_retyped", "types.Invoice.props.key"),
        "`Invoice.key` changed type",
      ],
      [sub("names_changed", "types.Lead"), "`Lead`'s names changed"],
      [
        sub("identifiers_changed", "types.Lead"),
        "`Lead`'s identifiers changed",
      ],
      [
        sub("prop_retyped", "types.Invoice.props.amount"),
        "`Invoice.amount` changed type",
      ],
      [sub("link_ends_changed", "links.owns"), "`owns`'s ends changed"],
      [
        sub("uses_changed", "subgraphs.core.uses", "core"),
        "what `core` uses changed",
      ],
      [
        sub("exports_changed", "subgraphs.core.exports", "core"),
        "what `core` exports changed",
      ],
      [
        sub("subgraph_added", "subgraphs.core", "core"),
        "subgraph `core` was added",
      ],
      [
        sub("subgraph_removed", "subgraphs.core", "core"),
        "subgraph `core` was removed",
      ],
      [sub("enrichment", "enrichments.people"), "People enrichment changed"],
      [sub("mapping_header", "ontology"), "the mappings' header changed"],
      [sub("other", "rules.overdue"), "`overdue` changed"],
      [sub("other", "goal"), "`goal` changed"],
    ];
    for (const [u, want] of table) expect(unconfinedPhrase(u)).toBe(want);
  });

  it("names the subgraphs left out, to reload together", () => {
    expect(
      notConfinedText(["core"], 4, [
        sub("outside_selection", "types.Invoice", "usage"),
        sub("outside_selection", "types.Bill", "billing"),
        sub("outside_selection", "types.Bill.props.x", "billing"),
      ]),
    ).toBe(
      "v4 also changes `billing` and `usage`; reload `billing`, `core` and `usage` together, or load v4 in full",
    );
  });

  it("names at most three changes that destroy, then how many more", () => {
    expect(
      notConfinedText([], 4, [
        sub("prop_retyped", "types.Invoice.props.amount"),
        sub("key_changed", "types.Invoice"),
        sub("link_removed", "links.billed_to"),
        sub("enrichment", "enrichments.people"),
        sub("mapping_header", "mappings"),
        // Left out ones say nothing beside a change that destroys.
        sub("outside_selection", "types.Bill", "billing"),
      ]),
    ).toBe(
      "v4 changes the ontology in a way the load can't take in place: `Invoice.amount` changed type, `Invoice`'s key changed, `billed_to` was removed and 2 more; load v4 in full",
    );
    expect(notConfinedText([], 4, [sub("type_removed", "types.Lead")])).toBe(
      "v4 changes the ontology in a way the load can't take in place: `Lead` was removed; load v4 in full",
    );
  });

  it("says what the load holds of a subgraph left out without a name", () => {
    expect(notConfinedText([], 4, [sub("outside_selection", "x")])).toBe(
      "v4 changes the ontology in a way the load can't take in place: what the load holds; load v4 in full",
    );
  });

  it("words the engine's refusals of a real case", () => {
    const [from, to] = sides(byName("prop_retyped"));
    expect(notConfinedText(["billing"], 8, refusedKinds(from, to))).toBe(
      "v8 changes the ontology in a way the load can't take in place: `Invoice.amount_usd` changed type; load v8 in full",
    );
  });
});

// ---------------------------------------------------------------- Choices

const row = (
  name: string,
  more: Partial<FoundryLoadSubgraph> = {},
): FoundryLoadSubgraph => ({
  name,
  status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_READY",
  tables: 3,
  tablesBehind: 0,
  documentsWaiting: 0,
  sharedWith: [],
  unsettled: "0",
  ...more,
});
const load = (more: Partial<FoundryLoad> = {}): FoundryLoad => ({
  id: "load_1",
  current: true,
  status: "ready",
  versionId: "ver_7",
  version: "foundry-v7",
  subgraphs: [
    row("usage"),
    row("billing", { tablesBehind: 1, sharedWith: ["core"] }),
    row("core", { sharedWith: ["billing"] }),
  ],
  ...more,
});
const version = (id: string, n: number): OntologyVersion =>
  ({ id, version: n, isCurrent: true }) as OntologyVersion;

const remapCase = byName("type_added");
const [fromBundle, toBundle] = sides(remapCase);
const layout = fromBundle.layout;

describe("reloadChoices", () => {
  it("offers nothing without a current load that carries subgraphs", () => {
    expect(reloadChoices(undefined, layout)).toEqual({
      kind: "none",
      why: "Nothing is loaded yet.",
    });
    expect(reloadChoices(load({ current: false }), layout).kind).toBe("none");
    expect(reloadChoices(load({ subgraphs: [] }), layout)).toEqual({
      kind: "none",
      why: "This load’s version declares no subgraphs.",
    });
    expect(reloadChoices(load({ subgraphs: undefined }), layout).kind).toBe(
      "none",
    );
  });

  it("offers nothing when every subgraph is blocked, saying the first why", () => {
    const why =
      "v7 enriches people, which only a full load applies; load it again in full";
    expect(
      reloadChoices(
        load({
          subgraphs: [
            row("billing", { blocked: why }),
            row("core", { blocked: why }),
          ],
        }),
        layout,
      ),
    ).toEqual({
      kind: "none",
      why: "v7 enriches people, which only a full load applies; load it again in full.",
    });
  });

  it("reloads at the load's version, the layout's order, one preselected", () => {
    const got = reloadChoices(load(), layout, version("ver_7", 7));
    expect(got.kind).toBe("same");
    if (got.kind !== "same") return;
    expect(got.rows.map((r) => r.name)).toEqual(["billing", "core", "usage"]);
    const billing = got.rows[0]!;
    expect(billing).toMatchObject({
      detail: "3 tables, 1 behind",
      shared: "Also re-reads `core`’s mapping of a shared table",
      changed: false,
      preselected: true,
    });
    expect(got.rows.filter((r) => r.preselected)).toHaveLength(1);
    expect(got.rows[2]!.shared).toBeUndefined();
  });

  it("preselects the subgraph ticked, unless it is blocked", () => {
    const ticked = reloadChoices(
      load(),
      layout,
      undefined,
      undefined,
      undefined,
      "usage",
    );
    expect(
      ticked.kind === "same" &&
        ticked.rows.filter((r) => r.preselected).map((r) => r.name),
    ).toEqual(["usage"]);
    const blocked = load({
      subgraphs: [row("usage", { blocked: "no positions" }), row("billing")],
    });
    const got = reloadChoices(
      blocked,
      layout,
      undefined,
      undefined,
      undefined,
      "usage",
    );
    if (got.kind !== "same") throw new Error(got.kind);
    expect(got.rows.find((r) => r.name === "usage")).toMatchObject({
      blocked: "No positions.",
      preselected: false,
    });
    // Nothing to do anywhere: nothing preselected.
    expect(got.rows.some((r) => r.preselected)).toBe(false);
  });

  it("orders subgraphs the layout doesn't know last, by name", () => {
    const got = reloadChoices(
      load({ subgraphs: [row("zeta"), row("alpha"), row("core")] }),
      { kind: "whole" },
    );
    if (got.kind !== "same") throw new Error(got.kind);
    expect(got.rows.map((r) => r.name)).toEqual(["alpha", "core", "zeta"]);
    const known = reloadChoices(
      load({ subgraphs: [row("zeta"), row("billing"), row("alpha")] }),
      layout,
    );
    if (known.kind !== "same") throw new Error(known.kind);
    expect(known.rows.map((r) => r.name)).toEqual(["billing", "alpha", "zeta"]);
  });

  it("reloads at the load's version when the remap target isn't the dialog's", () => {
    const l = load({ remapVersionId: "ver_9" });
    expect(reloadChoices(l, layout, version("ver_8", 8)).kind).toBe("same");
    expect(reloadChoices(l, layout).kind).toBe("same");
  });

  it("waits for both bundles before judging a remap", () => {
    const l = load({ remapVersionId: "ver_8" });
    expect(reloadChoices(l, layout, version("ver_8", 8))).toEqual({
      kind: "reading",
      toVersionId: "ver_8",
    });
    expect(reloadChoices(l, layout, version("ver_8", 8), fromBundle).kind).toBe(
      "reading",
    );
  });

  it("remaps: what changed is preselected and says so", () => {
    const l = load({ remapVersionId: "ver_8" });
    const got = reloadChoices(
      l,
      layout,
      version("ver_8", 8),
      fromBundle,
      toBundle,
    );
    expect(got).toMatchObject({
      kind: "remap",
      toVersionId: "ver_8",
      changed: ["billing"],
      // A type added that no route writes: no document is read again.
      rereads: [],
    });
    if (got.kind !== "remap") return;
    expect(got.refused).toBeUndefined();
    expect(got.rows.find((r) => r.name === "billing")).toMatchObject({
      detail: "changed in v8",
      changed: true,
      preselected: true,
    });
    expect(got.rows.find((r) => r.name === "core")).toMatchObject({
      detail: "3 tables, 0 behind",
      changed: false,
      preselected: false,
    });
  });

  it("remaps: a blocked row stays blocked, a row without tables says none", () => {
    const got = reloadChoices(
      load({
        remapVersionId: "ver_8",
        subgraphs: [
          row("billing", { blocked: "no positions" }),
          { name: "core" },
        ],
      }),
      layout,
      version("ver_8", 8),
      fromBundle,
      toBundle,
    );
    if (got.kind !== "remap") throw new Error(got.kind);
    expect(got.rows.map((r) => [r.name, r.blocked, r.detail])).toEqual([
      ["billing", "No positions.", "changed in v8"],
      ["core", undefined, "0 tables, 0 behind"],
    ]);
  });

  it("remaps: a version without a number reads as the current version", () => {
    const got = reloadChoices(
      load({ remapVersionId: "ver_8" }),
      layout,
      { id: "ver_8" } as OntologyVersion,
      fromBundle,
      toBundle,
    );
    if (got.kind !== "remap") throw new Error(got.kind);
    expect(got.rows[0]!.detail).toBe("changed in the current version");
  });

  it("remaps: a refused remap lists why up front", () => {
    const [from, to] = sides(byName("prop_retyped"));
    const got = reloadChoices(
      load({ remapVersionId: "ver_8" }),
      layout,
      version("ver_8", 8),
      from,
      to,
    );
    if (got.kind !== "remap") throw new Error(got.kind);
    expect(got.refused).toEqual([
      {
        kind: "prop_retyped",
        item: "types.Invoice.props.amount_usd",
        subgraph: "billing",
      },
    ]);
    // A full load reads everything: nothing is said to be read again.
    expect(got.rereads).toEqual([]);
  });

  it("remaps: names the routes whose documents it reads again", () => {
    const [from, to] = sides(byName("two_subgraphs_selected"));
    const got = reloadChoices(
      load({ remapVersionId: "ver_8" }),
      layout,
      version("ver_8", 8),
      from,
      to,
    );
    if (got.kind !== "remap") throw new Error(got.kind);
    expect(got.rereads).toEqual([
      "customer_documents",
      "mentions",
      "renewal_letters",
    ]);
  });

  it("remaps by membership alone: nothing changed, the row ticked preselected", () => {
    const [from, to] = sides(byName("membership_only"));
    const got = reloadChoices(
      load({ remapVersionId: "ver_8" }),
      layout,
      version("ver_8", 8),
      from,
      to,
      "core",
    );
    if (got.kind !== "remap") throw new Error(got.kind);
    expect(got.changed).toEqual([]);
    expect(got.rows.filter((r) => r.preselected).map((r) => r.name)).toEqual([
      "core",
    ]);
  });
});

describe("what a remap reads again", () => {
  // A route that writes a type changed, states a link changed, or states a
  // link whose end changed, is read again wherever it is homed; so is one
  // added, changed or removed. The case table holds each (above); these
  // name the rule's parts one at a time.
  const c = byName("type_added");
  const base = bundle(c.from_ontology_toml, c.from_mappings_toml);

  it("a type a route writes, changed", () => {
    const [from, to] = sides(byName("type_description_changed"));
    expect(reextractRoutes(from, to)).toEqual(["renewal_letters"]);
  });

  it("a link a route states, changed", () => {
    const [from, to] = sides(byName("link_description_changed"));
    expect(reextractRoutes(from, to)).toEqual(["renewal_letters"]);
  });

  it("a type at the end of a link a route states, changed", () => {
    // `plans` states on_plan (Subscription to Plan) and writes Subscription
    // alone: Plan changing reads it again, through the link's end.
    const route =
      '\n[extractions.plans]\ndocuments = ["set_plans"]\nlinks = ["on_plan"]\n\n[extractions.plans.types.Subscription]\n';
    const mappings = c.from_mappings_toml + route;
    const plan = '[types.Plan]\ndescription = "A product tier';
    expect(c.from_ontology_toml).toContain(plan);
    const [from, to] = [
      bundle(c.from_ontology_toml, mappings),
      bundle(
        c.from_ontology_toml.replace(
          plan,
          '[types.Plan]\ndescription = "A tier',
        ),
        mappings,
      ),
    ];
    expect(to.layout.kind).toBe("split");
    expect(reextractRoutes(from, to)).toEqual(["plans"]);
  });

  it("nothing a route reads, changed: none", () => {
    const [from, to] = sides(byName("mapping_changed"));
    expect(reextractRoutes(from, to)).toEqual([]);
    expect(reextractRoutes(base, base)).toEqual([]);
  });

  it("a route added, changed or removed", () => {
    for (const [name, route] of [
      ["route_added", "invoice_notes"],
      ["route_changed", "renewal_letters"],
      ["route_removed", "renewal_letters"],
    ] as const) {
      const [from, to] = sides(byName(name));
      expect(reextractRoutes(from, to)).toEqual([route]);
    }
  });

  it("can't judge two bundles a side of which declares no subgraphs", () => {
    const whole = bundle(
      'version = "v1"\n[types.Account]\ndescription = "A customer."',
      'version = "m1"\nontology = "v1"',
    );
    expect(reextractRoutes(whole, base)).toEqual([]);
  });

  it("names the sets its routes read: a route's own, or the whole scope", () => {
    const [from, to] = sides(byName("two_subgraphs_selected"));
    expect(
      rereadSetIds(["mentions", "renewal_letters"], to, from, ["set_x"]),
    ).toEqual(["set_mentions", "set_renewals"]);
    // customer_documents reads every set: the version's scope, each once.
    expect(
      rereadSetIds(["customer_documents", "mentions"], to, from, [
        "set_a",
        "set_mentions",
      ]),
    ).toEqual(["set_a", "set_mentions"]);
    // A route the remap removes is read by its old sets.
    const [was, now] = sides(byName("route_removed"));
    expect(rereadSetIds(["renewal_letters"], now, was, [])).toEqual([
      "set_renewals",
    ]);
    // A route neither side has reads nothing.
    expect(rereadSetIds(["nope"], to, from, ["set_a"])).toEqual([]);
  });

  it("names a changed route's old sets beside its new, as the graph worker owes them", () => {
    const routed = (documents: string) =>
      bundle(
        'version = "v1"\n[types.Contract]\ndescription = "A contract."',
        `version = "m1"\nontology = "v1"\n[extractions.contracts]\ndocuments = ${documents}\n[extractions.contracts.types.Contract]\ncreate = true\n`,
      );
    const was = routed('["set_a"]'),
      now = routed('["set_b"]');
    // Moved from set_a to set_b: both sets' documents are read again.
    expect(rereadSetIds(["contracts"], now, was, ["set_b"])).toEqual([
      "set_b",
      "set_a",
    ]);
    // Every set on either side: every set the load reads.
    expect(
      rereadSetIds(["contracts"], now, routed('"all"'), ["set_b", "set_c"]),
    ).toEqual(["set_b", "set_c"]);
  });

  it("says it in a line beside the cost", () => {
    expect(rereadText(8, [], ["General"], 20)).toBeNull();
    expect(rereadText(8, ["contracts"], ["General"], 20)).toBe(
      "v8 changes what `contracts` reads, so every document of General is read again (within the $20 cap).",
    );
    expect(
      rereadText(
        8,
        ["mentions", "renewal_letters"],
        ["Mentions", "Renewals"],
        20,
      ),
    ).toBe(
      "v8 changes what `mentions` and `renewal_letters` read, so every document of Mentions and Renewals is read again (within the $20 cap).",
    );
    // The sets not read yet: the line still says it, without their names.
    expect(rereadText(3, ["contracts"], [], 5)).toBe(
      "v3 changes what `contracts` reads, so every document it reads is read again (within the $5 cap).",
    );
    expect(rereadText(3, ["a", "b"], [], 5)).toBe(
      "v3 changes what `a` and `b` read, so every document they read is read again (within the $5 cap).",
    );
    // An install's cap is its settings', which the site can't read.
    expect(rereadText(3, ["contracts"], [])).toBe(
      "v3 changes what `contracts` reads, so every document it reads is read again (within a load’s spending cap).",
    );
  });
});

describe("selectionProblem", () => {
  const same = reloadChoices(load(), layout);
  const remap = reloadChoices(
    load({ remapVersionId: "ver_8" }),
    layout,
    version("ver_8", 8),
    fromBundle,
    sides(byName("two_subgraphs_selected"))[1],
  );

  it("says nothing of choices that offer none", () => {
    expect(selectionProblem({ kind: "none", why: "x" }, [], 8)).toBeNull();
    expect(
      selectionProblem({ kind: "reading", toVersionId: "v" }, [], 8),
    ).toBeNull();
  });

  it("needs 1 to 16 subgraphs, none blocked", () => {
    expect(selectionProblem(same, [], 7)).toBe("Tick a subgraph to reload.");
    expect(
      selectionProblem(
        same,
        Array.from({ length: 17 }, (_, i) => `s${i}`),
        7,
      ),
    ).toBe("Reload at most 16 subgraphs at once.");
    const blocked: ReloadChoices = {
      kind: "same",
      rows: [
        {
          name: "core",
          row: row("core"),
          detail: "",
          changed: false,
          blocked: "Blocked.",
          preselected: false,
        },
      ],
    };
    expect(selectionProblem(blocked, ["core"], 7)).toBe("Blocked.");
    expect(selectionProblem(same, ["billing"], 7)).toBeNull();
  });

  it("a remap names every subgraph it changes", () => {
    if (remap.kind !== "remap") throw new Error(remap.kind);
    expect(remap.changed).toEqual(["billing", "core"]);
    expect(selectionProblem(remap, ["billing"], 8)).toBe(
      "v8 also changes `core`; reload `billing` and `core` together, or load v8 in full.",
    );
    expect(selectionProblem(remap, ["core", "billing"], 8)).toBeNull();
  });
});

// ---------------------------------------------------------------- Rows

describe("subgraphStatusText", () => {
  const text = (
    r: Partial<FoundryLoadSubgraph>,
    loads: FoundryLoad[] = [],
    uses?: string[],
  ) => subgraphStatusText(row("billing", r), loads, uses);

  it("ready: up to date, or how many tables synced since", () => {
    expect(text({})).toEqual({
      text: "Up to date",
      status: "succeeded",
      notes: [],
    });
    expect(text({ tablesBehind: 1 })).toEqual({
      text: "1 table synced since",
      status: "stale",
      notes: [],
    });
    expect(text({ status: undefined, tablesBehind: 3 }).text).toBe(
      "3 tables synced since",
    );
  });

  it("reloading, by the job's kind", () => {
    const live = { status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_RELOADING" } as const;
    expect(text({ ...live, jobKind: "reload" })).toMatchObject({
      text: "Reloading…",
      status: "running",
    });
    expect(text({ ...live, jobKind: "apply" }).text).toBe("Updating…");
    expect(text({ ...live, jobKind: "load" }).text).toBe("Loading…");
    // Tables behind are said beside it.
    expect(text({ ...live, jobKind: "reload", tablesBehind: 2 }).notes).toEqual(
      ["2 tables synced since"],
    );
  });

  it("partly read", () => {
    const partial = { status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_PARTIAL" } as const;
    expect(text({ ...partial, documentsWaiting: 12 })).toMatchObject({
      text: "Partly read: 12 documents wait",
      status: "review",
    });
    expect(text({ ...partial, documentsWaiting: 1 }).text).toBe(
      "Partly read: 1 document waits",
    );
  });

  it("failed, and the full load Helix queued in its place", () => {
    const failed = {
      status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_FAILED",
      jobKind: "reload",
      error: "v8 changes the ontology in a way the load can't take in place.",
    } as const;
    expect(text(failed)).toEqual({
      text: "Reload failed: v8 changes the ontology in a way the load can't take in place",
      status: "failed",
      notes: [],
    });
    expect(text({ ...failed, jobKind: "load", error: undefined }).text).toBe(
      "Load failed",
    );
    const refresh = (
      status: FoundryLoad["status"],
      v = "foundry-v8",
    ): FoundryLoad => ({
      id: "load_2",
      status,
      version: v,
    });
    expect(
      text({ ...failed, refreshLoadId: "load_2" }, [refresh("writing")]),
    ).toMatchObject({
      text: "Helix is loading v8 again in full",
      status: "running",
    });
    expect(
      text({ ...failed, refreshLoadId: "load_2" }, [refresh("failed", "")]),
    ).toMatchObject({
      text: "The reload stopped part way and the full load failed; load this version in full",
      status: "failed",
    });
    // A refresh the list doesn't hold (or that ended otherwise) reads as the failure.
    expect(
      text({ ...failed, refreshLoadId: "load_9" }, [refresh("writing")]).text,
    ).toMatch(/^Reload failed/);
    expect(
      text({ ...failed, refreshLoadId: "load_2" }, [refresh("ready")]).text,
    ).toMatch(/^Reload failed/);
  });

  it("notes rows left waiting on removed entities, and why it is blocked", () => {
    expect(text({ unsettled: "2" }, [], ["core"]).notes).toEqual([
      "2 rows wait for entities `core` removed; reload `core`",
    ]);
    expect(text({ unsettled: "1" }, [], ["core", "usage"]).notes).toEqual([
      "1 row waits for entities `core` or `usage` removed; reload `core` and `usage`",
    ]);
    expect(text({ unsettled: "3" }).notes).toEqual([
      "3 rows wait for entities another subgraph removed",
    ]);
    expect(text({ unsettled: undefined }).notes).toEqual([]);
    expect(text({ blocked: "this load is failed" }).notes).toEqual([
      "This load is failed.",
    ]);
  });
});

describe("reloadEnabled", () => {
  const l = load();
  const job = (kind: GraphJob["kind"]): GraphJob => ({
    id: "j",
    kind,
    status: "running",
  });

  it("is enabled when the subgraph has something to do", () => {
    expect(
      reloadEnabled(row("b", { tablesBehind: 1 }), l, undefined, false),
    ).toEqual({ enabled: true });
    expect(
      reloadEnabled(row("b", { documentsWaiting: 1 }), l, undefined, false)
        .enabled,
    ).toBe(true);
    expect(
      reloadEnabled(
        row("b", { status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_FAILED" }),
        l,
        undefined,
        false,
      ).enabled,
    ).toBe(true);
    expect(
      reloadEnabled(
        row("b", { status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_PARTIAL" }),
        l,
        undefined,
        false,
      ).enabled,
    ).toBe(true);
    // A load that can move to the current version may be reloaded into it.
    expect(
      reloadEnabled(
        row("b"),
        load({ remapVersionId: "ver_8" }),
        undefined,
        false,
      ),
    ).toEqual({
      enabled: true,
    });
  });

  it("is disabled when up to date", () => {
    expect(reloadEnabled(row("billing"), l, undefined, false)).toEqual({
      enabled: false,
      why: "`billing` is up to date.",
    });
  });

  it("is disabled while blocked, the database is hidden, or a job is live", () => {
    const behind = row("b", { tablesBehind: 1 });
    expect(
      reloadEnabled(
        { ...behind, blocked: "no positions" },
        l,
        undefined,
        false,
      ),
    ).toEqual({
      enabled: false,
      why: "No positions.",
    });
    expect(reloadEnabled(behind, l, undefined, true)).toEqual({
      enabled: false,
      why: "You can’t read this ontology’s database, so you can’t reload it.",
    });
    // Reload opens the current version's Load dialog, which a version that
    // can't be loaded doesn't offer.
    expect(reloadEnabled(behind, l, undefined, false, false)).toEqual({
      enabled: false,
      why: "The ontology’s current version can’t be loaded, so its subgraphs can’t be reloaded from here; make a version that loads current first.",
    });
    expect(
      reloadEnabled(
        row("b"),
        load({ remapVersionId: "ver_8" }),
        undefined,
        false,
        false,
      ).enabled,
    ).toBe(false);
    expect(
      reloadEnabled(behind, l, { load: l, job: job("extract") }, false),
    ).toEqual({
      enabled: false,
      why: "A load or job of this ontology is queued or running; reload once it ends.",
    });
    const stagedLoad: FoundryLoad = {
      id: "s",
      origin: "staged",
      status: "writing",
      version: "foundry-v9",
    };
    expect(
      reloadEnabled(behind, l, { load: stagedLoad, job: job("load") }, false),
    ).toEqual({
      enabled: false,
      why: "A staged load of v9 is being written; reload once it ends.",
    });
    // A user's load being written is any live job.
    expect(
      reloadEnabled(
        behind,
        l,
        { load: { ...stagedLoad, origin: "user" }, job: job("load") },
        false,
      ).enabled,
    ).toBe(false);
  });
});

describe("rowNote", () => {
  it("says a reload stays at the load's version when it can't move", () => {
    expect(rowNote(load(), version("ver_8", 8))).toBe(
      "Reloads at v7; v8 needs a full load.",
    );
    expect(rowNote(load(), { id: "ver_8" } as OntologyVersion)).toBe(
      "Reloads at v7; the current version needs a full load.",
    );
  });

  it("says nothing otherwise", () => {
    expect(rowNote(load(), version("ver_7", 7))).toBeUndefined();
    expect(rowNote(load(), undefined)).toBeUndefined();
    expect(
      rowNote(load({ remapVersionId: "ver_8" }), version("ver_8", 8)),
    ).toBeUndefined();
    expect(
      rowNote(load({ subgraphs: [] }), version("ver_8", 8)),
    ).toBeUndefined();
  });
});

describe("reloadParam", () => {
  const ctx = {
    canManage: true,
    load: load(),
    offersLoad: true,
    live: undefined,
  };

  it("opens the dialog on a subgraph of the current load", () => {
    expect(reloadParam("billing", ctx)).toEqual({
      kind: "open",
      subgraph: "billing",
    });
  });

  it("drops it otherwise", () => {
    const l = load();
    for (const c of [
      { ...ctx, canManage: false },
      { ...ctx, offersLoad: false },
      { ...ctx, load: undefined },
      { ...ctx, load: { ...l, current: false } },
      { ...ctx, load: { ...l, subgraphs: undefined } },
      {
        ...ctx,
        live: {
          load: l,
          job: { id: "j", kind: "extract", status: "queued" } as GraphJob,
        },
      },
    ])
      expect(reloadParam("billing", c)).toEqual({ kind: "drop" });
    expect(reloadParam("refunds", ctx)).toEqual({ kind: "drop" });
  });
});

// ---------------------------------------------------------------- Screens

describe("offersReload", () => {
  it("offers it on a current load that carries subgraphs, unless staging", () => {
    expect(offersReload(load(), false)).toBe(true);
    expect(offersReload(load(), true)).toBe(false);
    expect(offersReload(undefined, false)).toBe(false);
    expect(offersReload(load({ current: false }), false)).toBe(false);
    expect(offersReload(load({ subgraphs: [] }), false)).toBe(false);
    expect(offersReload(load({ subgraphs: undefined }), false)).toBe(false);
  });
});

describe("the dialog's words", () => {
  it("counts the subgraphs on its button", () => {
    expect(reloadButtonText(1)).toBe("Reload 1 subgraph");
    expect(reloadButtonText(3)).toBe("Reload 3 subgraphs");
  });

  it("counts the tables the selection re-reads, each mapping once", () => {
    const rows = (load().subgraphs || []).map((r) => ({
      name: r.name,
      row: r,
      detail: "",
      changed: false,
      preselected: false,
    }));
    expect(reloadCostText(rows, ["billing"], 20)).toBe(
      "Re-reads 3 tables; other subgraphs stay as loaded; documents waiting are read within the $20 cap.",
    );
    expect(reloadCostText(rows, ["billing", "core"], 20)).toMatch(
      /^Re-reads 6 tables;/,
    );
    // A row without tables counts none, and nothing selected none.
    expect(
      reloadCostText([{ ...rows[0], row: { name: "usage" } }], ["usage"], 20),
    ).toMatch(/^Re-reads 0 tables;/);
    expect(reloadCostText(rows, [], 5)).toMatch(/within the \$5 cap\.$/);
    expect(reloadCostText(rows, [])).toMatch(/within a load’s spending cap\.$/);
  });

  it("says a row's tables, and how many are behind", () => {
    expect(
      tablesBehindText(row("billing", { tables: 5, tablesBehind: 3 })),
    ).toBe("3 of 5 behind");
    expect(tablesBehindText(row("billing", { tables: 5 }))).toBe("5");
    expect(tablesBehindText({ name: "billing" })).toBe("0");
    expect(tablesBehindText({ name: "billing", tablesBehind: 2 })).toBe(
      "2 of 0 behind",
    );
  });
});

describe("reloadJobText", () => {
  const job = (more: Partial<GraphJob>): GraphJob =>
    ({ id: "j", kind: "reload", status: "running", ...more }) as GraphJob;

  it("names one subgraph, or counts several", () => {
    expect(reloadJobText(job({ subgraphs: ["billing"] }))).toBe(
      "Reloading `billing`",
    );
    expect(reloadJobText(job({ subgraphs: ["billing", "core"] }))).toBe(
      "Reloading 2 subgraphs",
    );
    expect(reloadJobText(job({ subgraphs: undefined }))).toBe(
      "Reloading 0 subgraphs",
    );
  });

  it("says a remap moves the load until it has moved", () => {
    const l = load();
    expect(
      reloadJobText(job({ versionId: "ver_8", subgraphs: ["billing"] }), l, 8),
    ).toBe("Moving the load to v8");
    expect(
      reloadJobText(job({ versionId: "ver_8", subgraphs: ["billing"] }), l),
    ).toBe("Moving the load to the current version");
    // Once the load is at the job's version, it reads as a reload.
    expect(
      reloadJobText(job({ versionId: "ver_7", subgraphs: ["billing"] }), l, 7),
    ).toBe("Reloading `billing`");
  });

  it("says nothing of another kind of job", () => {
    for (const kind of [
      "load",
      "apply",
      "extract",
      "resend",
      "delete",
    ] as const)
      expect(reloadJobText(job({ kind }))).toBeUndefined();
  });
});

describe("newestReload", () => {
  const jobs = (...kinds: GraphJob["kind"][]): GraphJob[] =>
    kinds.map(
      (kind, i) => ({ id: `j${i}`, kind, status: "succeeded" }) as GraphJob,
    );

  it("finds a reload under the extracts that followed it", () => {
    expect(
      newestReload(load({ jobs: jobs("extract", "resend", "reload", "load") }))
        ?.id,
    ).toBe("j2");
  });

  it("is nothing once a load or an apply wrote the tables since", () => {
    expect(
      newestReload(load({ jobs: jobs("load", "reload") })),
    ).toBeUndefined();
    expect(
      newestReload(load({ jobs: jobs("apply", "reload") })),
    ).toBeUndefined();
    expect(newestReload(load({ jobs: jobs("extract") }))).toBeUndefined();
    expect(newestReload(load({ jobs: undefined }))).toBeUndefined();
    expect(newestReload(undefined)).toBeUndefined();
  });
});

describe("needsFullLoad", () => {
  it("is a reload whose words ask for a full load", () => {
    expect(
      needsFullLoad(
        "v8 changes the ontology in a way the load can't take in place: `Invoice.amount` changed type; load v8 in full",
      ),
    ).toBe(true);
    expect(
      needsFullLoad(
        "the load no longer holds this snapshot; load it again in full",
      ),
    ).toBe(true);
  });

  it("isn't one Helix already loads in full by itself, or none", () => {
    expect(
      needsFullLoad(
        "the reload stopped part way; Helix is loading v8 again in full",
      ),
    ).toBe(false);
    expect(needsFullLoad("")).toBe(false);
    expect(needsFullLoad(undefined)).toBe(false);
  });
});

describe("scopeReloadNotes", () => {
  const l = load({
    id: "load_1",
    subgraphs: [
      row("billing", { status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_RELOADING" }),
      row("usage", { status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_FAILED" }),
      row("core", { status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_PARTIAL" }),
      row("refunds"),
    ],
  });

  it("notes each subgraph read that is reloading, failed or partly read", () => {
    expect(
      scopeReloadNotes(["billing", "usage", "core", "refunds"], l, "load_1"),
    ).toEqual([
      "`billing` was being reloaded",
      "`usage`’s last reload failed",
      "`core` is partly read",
    ]);
    // Once each, and nothing for a name the load doesn't carry.
    expect(scopeReloadNotes(["core", "core", "gone"], l, "load_1")).toEqual([
      "`core` is partly read",
    ]);
  });

  it("notes nothing for another load's answer", () => {
    expect(scopeReloadNotes(["billing"], l, "load_2")).toEqual([]);
    expect(scopeReloadNotes(["billing"], l, undefined)).toEqual([]);
    expect(
      scopeReloadNotes(["billing"], { ...l, current: false }, "load_1"),
    ).toEqual([]);
    expect(scopeReloadNotes(["billing"], undefined, "load_1")).toEqual([]);
    expect(
      scopeReloadNotes(["billing"], { ...l, subgraphs: undefined }, "load_1"),
    ).toEqual([]);
  });
});

describe("tickedParts", () => {
  it("sets code apart from the words around it", () => {
    expect(tickedParts("reload `billing` now")).toEqual([
      { text: "reload " },
      { code: "billing" },
      { text: " now" },
    ]);
    expect(tickedParts("`a` and `b`")).toEqual([
      { code: "a" },
      { text: " and " },
      { code: "b" },
    ]);
  });

  it("keeps an unmatched or empty backtick plain", () => {
    expect(tickedParts("it's `open")).toEqual([{ text: "it's `open" }]);
    expect(tickedParts("``")).toEqual([{ text: "``" }]);
    expect(tickedParts("")).toEqual([]);
  });
});

it("the layout the tests read is the split's", () => {
  expect(
    layoutOf(remapCase.from_ontology_toml, remapCase.from_mappings_toml).kind,
  ).toBe("split");
});
