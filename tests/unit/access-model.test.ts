import { describe, expect, it } from "vitest";
import type * as wfe from "@/shared/wfe";
import {
  keyParam,
  addsSources,
  audienceRead,
  listNames,
  covered,
  EVERYTHING,
  everythingNote,
  gainLines,
  grantKey,
  grantState,
  grantStateText,
  gives,
  holdsEverything,
  SLACK_GRANT_NOTE,
  grantOf,
  granteeRedirect,
  grantsOf,
  heldGrants,
  heldSubgraphGrants,
  leftOutBy,
  leftOutText,
  lossLines,
  missing,
  missingText,
  principalKey,
  holdsAny,
  readAccess,
  readsPart,
  readsText,
  readings,
  newlyRestricted,
  restrictable,
  restrictedHoldingNothing,
  setOwners,
  MAX_HELD_ITEMS,
  sourcePermissions,
  sourceState,
  sourceTree,
  subgraphChoice,
  subgraphKey,
  subgraphTargets,
  syncedFrom,
  targetOf,
  targetsOf,
  toggle,
  limitable,
  ontologyLimitOf,
  syncStatusOn,
  workflowsOffBy,
  workflowsOn,
  alsoReadableIn,
  effectiveRefs,
  joinAnd,
  sameRefs,
  sharedNeedText,
  showsSubgraphs,
  subgraphGrantsLine,
  subgraphHoldersLine,
  subgraphReadsText,
  targetWord,
  usesCallout,
  refOf,
  subgraphGrantsOf,
  type Grant,
} from "@/web/areas/workspace/access-model";
import { subgraphCount } from "@/web/analytics";
import { workspacePaths } from "@/web/areas/workspace/paths";

// Source grants as Settings › Access and restricted mode read them: grants
// to and from the WFE's targets, the editor's sources, what a load lacks,
// who reads what, losses in words, who can be restricted, and where a
// grantee may go.

const stripe: Grant = { kind: "connector", connectorId: "conn_stripe" };
const invoices: Grant = {
  kind: "table",
  connectorId: "conn_stripe",
  table: "invoices",
};
const general: Grant = { kind: "set", setId: "set_general" };
const notes: Grant = { kind: "set", setId: "set_notes" };
const enrichment: Grant = { kind: "enrichment" };
const eve: wfe.FoundryPrincipal = { kind: "KIND_USER", id: "usr_eve" };

describe("grants and targets", () => {
  it("reads each target kind and writes it back", () => {
    for (const g of [EVERYTHING, stripe, invoices, general, enrichment])
      expect(grantOf(targetOf(g))).toEqual(g);
    expect(targetOf(EVERYTHING)).toEqual({ kind: "KIND_WORKSPACE" });
    expect(grantKey(invoices)).toBe("table:conn_stripe:invoices");
    expect(grantKey(enrichment)).toBe("enrichment");
    expect(grantKey(EVERYTHING)).toBe("workspace");
    // The WFE fills the ids it doesn't name with "".
    expect(
      grantOf({
        kind: "KIND_WORKSPACE",
        connectorId: "",
        table: "",
        documentSetId: "",
      }),
    ).toEqual(EVERYTHING);
  });

  it("drops a target this build doesn't know or that misses what it names", () => {
    for (const t of [
      { kind: "KIND_UNSPECIFIED" },
      { kind: "KIND_CONNECTOR" },
      { kind: "KIND_TABLE", connectorId: "c" },
      { kind: "KIND_DOCUMENT_SET", documentSetId: "" },
      // Everything names nothing.
      { kind: "KIND_WORKSPACE", connectorId: "c" },
      { kind: "KIND_WORKSPACE", table: "t" },
      { kind: "KIND_WORKSPACE", documentSetId: "s" },
      { kind: "KIND_LATER" },
      {},
    ] as wfe.FoundryAccessTarget[])
      expect(grantOf(t)).toBeUndefined();
    // Ids the WFE fills with "" for the kinds that don't name them.
    expect(
      grantOf({
        kind: "KIND_CONNECTOR",
        connectorId: "c",
        table: "",
        documentSetId: "",
      }),
    ).toEqual({ kind: "connector", connectorId: "c" });
  });

  it("picks one principal's grants, once each, and a member's teams' too", () => {
    const grants: wfe.FoundryAccessGrant[] = [
      { principal: eve, target: targetOf(general) },
      {
        principal: { kind: "KIND_TEAM", id: "team_1" },
        target: targetOf(stripe),
      },
      { principal: eve, target: targetOf(general) },
      { principal: eve, target: { kind: "KIND_LATER" as never } },
      {
        principal: { kind: "KIND_USER", id: "usr_alan" },
        target: targetOf(notes),
      },
      { target: targetOf(notes) },
    ];
    expect(grantsOf(grants, { kind: "KIND_USER", id: "usr_eve" })).toEqual([
      general,
    ]);
    const access: wfe.ListFoundryAccessResponse = {
      grants,
      teams: [{ id: "team_1", memberUserIds: ["usr_eve"] }, { id: "team_2" }],
    };
    expect(heldGrants(access, { kind: "KIND_USER", id: "usr_eve" })).toEqual([
      general,
      stripe,
    ]);
    expect(heldGrants(access, { kind: "KIND_TEAM", id: "team_1" })).toEqual([
      stripe,
    ]);
    expect(
      heldGrants({}, { kind: "KIND_SERVICE_CREDENTIAL", id: "k" }),
    ).toEqual([]);
    expect(principalKey({})).toBe("KIND_UNSPECIFIED:");
  });

  it("saves each target once, leaving out what a connection's grant covers", () => {
    const owners = new Map([["set_notes", "conn_stripe"]]);
    expect(
      targetsOf(
        [stripe, invoices, notes, general, enrichment, general],
        owners,
      ),
    ).toEqual([targetOf(stripe), targetOf(general), targetOf(enrichment)]);
    expect(targetsOf([invoices, notes], owners)).toEqual([
      targetOf(invoices),
      targetOf(notes),
    ]);
  });

  it("saves everything in the workspace alone, with People enrichment if chosen", () => {
    const owners = new Map<string, string>();
    expect(
      targetsOf(
        [stripe, EVERYTHING, invoices, general, enrichment, enrichment],
        owners,
      ),
    ).toEqual([{ kind: "KIND_WORKSPACE" }, { kind: "KIND_ENRICHMENT" }]);
    expect(targetsOf([EVERYTHING, EVERYTHING], owners)).toEqual([
      { kind: "KIND_WORKSPACE" },
    ]);
    expect(holdsEverything([stripe, EVERYTHING])).toBe(true);
    expect(holdsEverything([stripe, enrichment])).toBe(false);
    expect(holdsEverything([])).toBe(false);
  });
});

describe("the editor's sources", () => {
  const sets: wfe.FoundryDocumentSet[] = [
    { id: "set_general", name: "General" },
    {
      id: "set_notes",
      name: "Notes",
      connector: { connectorId: "conn_granola", connectorName: "Granola" },
    },
    { id: "set_orphan", connector: { connectorId: "conn_gone" } },
  ];
  it("lists connections with their tables and sets, then the other sets", () => {
    expect(
      sourceTree(
        [
          {
            id: "conn_stripe",
            kind: "stripe",
            name: "Stripe",
            tables: [
              { name: "customers" },
              { name: "invoices" },
            ] as wfe.SyncedTable[],
          },
          { id: "conn_granola", kind: "granola" },
        ],
        sets,
      ),
    ).toEqual({
      connections: [
        {
          id: "conn_stripe",
          name: "Stripe",
          kind: "stripe",
          tables: ["customers", "invoices"],
          sets: [],
        },
        {
          id: "conn_granola",
          name: "granola",
          kind: "granola",
          tables: [],
          sets: [{ id: "set_notes", name: "Notes" }],
        },
      ],
      sets: [
        { id: "set_general", name: "General" },
        { id: "set_orphan", name: "set_orphan" },
      ],
    });
    expect(setOwners(sets)).toEqual(
      new Map([
        ["set_notes", "conn_granola"],
        ["set_orphan", "conn_gone"],
      ]),
    );
  });

  it("shows a source chosen, covered by its connection, or off, and toggles it", () => {
    expect(sourceState([stripe], invoices)).toBe("covered");
    expect(sourceState([stripe], notes, "conn_stripe")).toBe("covered");
    expect(sourceState([stripe], stripe)).toBe("chosen");
    expect(sourceState([invoices], invoices)).toBe("chosen");
    expect(sourceState([], general)).toBe("off");
    expect(sourceState([], enrichment)).toBe("off");
    expect(toggle([general], stripe)).toEqual([general, stripe]);
    expect(toggle([general, stripe], general)).toEqual([stripe]);
  });

  it("replaces everything with a source chosen, and the sources with everything", () => {
    // Everything leaves each source off, to be chosen in its place.
    expect(sourceState([EVERYTHING], EVERYTHING)).toBe("chosen");
    expect(sourceState([], EVERYTHING)).toBe("off");
    expect(sourceState([EVERYTHING], stripe)).toBe("off");
    expect(sourceState([EVERYTHING], invoices)).toBe("off");
    expect(sourceState([EVERYTHING], notes, "conn_stripe")).toBe("off");
    expect(sourceState([EVERYTHING], enrichment)).toBe("off");
    // Choosing everything drops connectors, tables and sets, not enrichment.
    expect(toggle([stripe, invoices, general, enrichment], EVERYTHING)).toEqual(
      [enrichment, EVERYTHING],
    );
    expect(toggle([], EVERYTHING)).toEqual([EVERYTHING]);
    // Choosing a connector, table or set drops everything.
    expect(toggle([EVERYTHING, enrichment], stripe)).toEqual([
      enrichment,
      stripe,
    ]);
    expect(toggle([EVERYTHING], invoices)).toEqual([invoices]);
    expect(toggle([EVERYTHING], general)).toEqual([general]);
    // People enrichment goes beside it either way.
    expect(toggle([EVERYTHING], enrichment)).toEqual([EVERYTHING, enrichment]);
    expect(toggle([EVERYTHING, enrichment], enrichment)).toEqual([EVERYTHING]);
    // Turning everything off leaves People enrichment alone.
    expect(toggle([EVERYTHING, enrichment], EVERYTHING)).toEqual([enrichment]);
  });

  it("says what everything gives, to people, to a key and to an app", () => {
    expect(everythingNote("people")).toContain("including ones added later");
    expect(everythingNote("people")).toContain(
      "the channels each person is in",
    );
    // A key, like an app, reads only what a source shares with everyone.
    for (const audience of ["key", "app"] as const) {
      expect(everythingNote(audience)).toContain(
        "what the source shares with everyone",
      );
      expect(everythingNote(audience)).not.toContain("each person");
    }
    for (const audience of ["people", "key", "app"] as const)
      expect(everythingNote(audience)).toContain("not People enrichment");
  });
});

describe("coverage", () => {
  const inputs: wfe.FoundryLoadAccessInputs = {
    tables: [
      { connectorId: "conn_stripe", table: "customers" },
      { connectorId: "conn_stripe", table: "invoices" },
    ],
    documentSets: [
      { documentSetId: "set_general", connectorId: "" },
      { documentSetId: "set_notes", connectorId: "conn_granola" },
    ],
    enrichment: true,
  };
  const none = { tables: [], sets: [], enrichment: false, uncoverable: false };

  it("lists what grants leave out, as the backend's Grants.Missing", () => {
    expect(missing([], inputs)).toEqual({
      tables: [
        { connectorId: "conn_stripe", table: "customers" },
        { connectorId: "conn_stripe", table: "invoices" },
      ],
      sets: [
        { setId: "set_general", connectorId: "" },
        { setId: "set_notes", connectorId: "conn_granola" },
      ],
      enrichment: true,
      uncoverable: false,
    });
    // A table by itself or its connector; a set by itself or its owner.
    expect(
      missing(
        [invoices, general, { kind: "connector", connectorId: "conn_granola" }],
        inputs,
      ),
    ).toEqual({
      ...none,
      tables: [{ connectorId: "conn_stripe", table: "customers" }],
      enrichment: true,
    });
    const all = missing([stripe, general, notes, enrichment], inputs);
    expect(all).toEqual(none);
    expect(covered(all)).toBe(true);
    expect(covered(missing([], {}))).toBe(true);
    // A document in no set, and a load nothing covers.
    expect(
      missing([stripe], { documentSets: [{ documentSetId: "" }] }).sets,
    ).toEqual([{ setId: "", connectorId: "" }]);
    expect(covered(missing([stripe], { uncoverable: true }))).toBe(false);
  });

  it("gives every table and set with everything, never People enrichment", () => {
    // Any connector's tables and sets, uploaded or a connection's, ones it
    // has never seen included.
    expect(missing([EVERYTHING], inputs)).toEqual({
      ...none,
      enrichment: true,
    });
    expect(covered(missing([EVERYTHING, enrichment], inputs))).toBe(true);
    expect(
      missing([EVERYTHING], {
        tables: [{ connectorId: "conn_added_later", table: "t" }],
        documentSets: [
          { documentSetId: "set_added_later", connectorId: "conn_added_later" },
        ],
      }),
    ).toEqual(none);
    // A document in no set, and a load nothing covers, stay uncovered.
    expect(
      missing([EVERYTHING], { documentSets: [{ documentSetId: "" }] }).sets,
    ).toEqual([{ setId: "", connectorId: "" }]);
    expect(covered(missing([EVERYTHING], { uncoverable: true }))).toBe(false);
    expect(holdsAny([EVERYTHING], { uncoverable: true, tables: [{}] })).toBe(
      false,
    );
    // An enrichment load is read in part.
    expect(holdsAny([EVERYTHING], inputs)).toBe(true);
    expect(holdsAny([EVERYTHING], { enrichment: true })).toBe(false);
    expect(
      readings({ ontologies: [{ ontologyId: "o", inputs }] }, [EVERYTHING]).map(
        (r) => r.reach,
      ),
    ).toEqual(["part"]);
  });

  it("says what is missing in words", () => {
    const names = {
      connection: (id: string) => ({ conn_stripe: "Stripe" })[id] || id,
      set: (id: string) => ({ set_notes: "Granola / Notes" })[id] || id,
    };
    expect(
      missingText(
        {
          tables: [{ connectorId: "conn_stripe", table: "invoices" }],
          sets: [
            { setId: "set_notes", connectorId: "conn_granola" },
            { setId: "", connectorId: "" },
          ],
          enrichment: true,
          uncoverable: false,
        },
        names,
      ),
    ).toEqual([
      "Stripe › invoices",
      "Granola / Notes",
      "A document in no set",
      "People enrichment",
    ]);
    expect(
      missingText({ ...none, uncoverable: true, enrichment: true }, names),
    ).toEqual(["Load again to share"]);
  });

  it("puts the ontologies grants cover first", () => {
    const access: wfe.ListFoundryAccessResponse = {
      ontologies: [
        {
          ontologyId: "o_sales",
          inputs: { tables: [{ connectorId: "conn_shop", table: "people" }] },
        },
        { ontologyId: "o_contracts", inputs },
        { ontologyId: "o_empty" },
      ],
    };
    expect(
      readings(access, [stripe, general, notes, enrichment]).map((r) => [
        r.ontologyId,
        covered(r.missing),
      ]),
    ).toEqual([
      ["o_contracts", true],
      ["o_empty", true],
      ["o_sales", false],
    ]);
    expect(readings({}, [])).toEqual([]);
  });
});

describe("partial access", () => {
  const principal = { kind: "KIND_USER" as const, id: "usr_eve" };
  const both: wfe.FoundryLoadAccessInputs = {
    tables: [{ connectorId: "conn_stripe", table: "customers" }],
    documentSets: [{ documentSetId: "set_1" }],
  };
  it("tells what grants hold anything of", () => {
    const set = { kind: "set" as const, setId: "set_1" };
    expect(holdsAny([set], both)).toBe(true);
    expect(
      holdsAny([{ kind: "connector", connectorId: "conn_stripe" }], both),
    ).toBe(true);
    expect(holdsAny([{ kind: "set", setId: "other" }], both)).toBe(false);
    expect(holdsAny([], both)).toBe(false);
    expect(holdsAny([{ kind: "enrichment" }], { enrichment: true })).toBe(true);
    expect(holdsAny([{ kind: "enrichment" }], {})).toBe(false);
    // What nothing covers shares nothing.
    expect(holdsAny([set], { ...both, uncoverable: true })).toBe(false);
  });
  it("says what each ontology gives: all, part or nothing", () => {
    const access: wfe.ListFoundryAccessResponse = {
      ontologies: [
        {
          ontologyId: "none",
          inputs: { documentSets: [{ documentSetId: "x" }] },
        },
        { ontologyId: "part", inputs: both },
        {
          ontologyId: "all",
          inputs: { documentSets: [{ documentSetId: "set_1" }] },
        },
        {
          ontologyId: "told",
          inputs: { ...both, uncoverable: true },
          partialReaders: [principal],
        },
      ],
    };
    const grants = [{ kind: "set" as const, setId: "set_1" }];
    expect(
      readings(access, grants, principal).map((r) => [r.ontologyId, r.reach]),
    ).toEqual([
      ["all", "all"],
      ["part", "part"],
      ["told", "part"],
      ["none", "none"],
    ]);
    // Without the WFE's word for it, what nothing covers is nothing.
    expect(
      readings(access, grants).find((r) => r.ontologyId === "told")?.reach,
    ).toBe("none");
    expect(readsText(readings(access, grants, principal), (o) => o)).toBe(
      "Reads all, part of part, part of told",
    );
    expect(readsText([], (o) => o)).toBe("Reads nothing yet");
  });
  it("reads part only through grants that hold part", () => {
    const o = { id: "o", projectId: "p" };
    expect(
      readsPart({ grantee: true, granted: ["o"], partial: ["o"] }, o),
    ).toBe(true);
    expect(readsPart({ grantee: true, granted: ["o"], partial: [] }, o)).toBe(
      false,
    );
    // Whoever queries the database reads it all, whatever grants say.
    expect(
      readsPart(
        {
          grantee: false,
          granted: ["o"],
          partial: ["o"],
          queryRead: { mode: "all" },
        },
        o,
      ),
    ).toBe(false);
    expect(
      readsPart(
        { grantee: false, granted: ["o"], partial: ["o"], queryRead: {} },
        o,
      ),
    ).toBe(true);
  });
});

describe("losses", () => {
  it("says who keeps part of what they lose", () => {
    expect(
      lossLines(
        [
          { principal: eve, ontologyId: "o_1", keepsPart: true },
          { principal: eve, ontologyId: "o_2" },
        ],
        () => "Eve Adler",
        (id) => id,
      ),
    ).toEqual(["Eve Adler: o_1 (keeps the part their sources hold), o_2"]);
  });

  it("says who stops reading what, one line per principal", () => {
    const team: wfe.FoundryPrincipal = { kind: "KIND_TEAM", id: "team_1" };
    expect(
      lossLines(
        [
          { principal: eve, ontologyId: "o_1" },
          { principal: team, ontologyId: "o_1" },
          { principal: eve, ontologyId: "o_2" },
          { principal: eve, ontologyId: "o_2" },
          {},
        ],
        (p) =>
          ({ usr_eve: "Eve Adler", team_1: "Sales" })[p.id || ""] || "Someone",
        (id) =>
          ({ o_1: "Customer contracts", o_2: "Renewals" })[id] || "An ontology",
      ),
    ).toEqual([
      "Eve Adler: Customer contracts, Renewals",
      "Sales: Customer contracts",
      "Someone: An ontology",
    ]);
  });
});

describe("restricting members", () => {
  const member = (
    role: wfe.WorkspaceRole,
    projectAccess?: wfe.ProjectAccess,
  ): wfe.WorkspaceMember => ({ workspaceId: "ws", role, projectAccess });
  it("names who saving sources would restrict", () => {
    const person = (
      id: string,
      role: wfe.WorkspaceRole,
    ): wfe.WorkspaceMember => ({
      workspaceId: "ws",
      role,
      user: { id },
    });
    const people = [
      person("eve", "WORKSPACE_ROLE_MEMBER"),
      person("alan", "WORKSPACE_ROLE_MEMBER"),
      person("ada", "WORKSPACE_ROLE_OWNER"),
    ];
    const access: wfe.ListFoundryAccessResponse = {
      restrictedUserIds: ["eve"],
      teams: [{ id: "t", memberUserIds: ["eve", "alan", "ada"] }],
    };
    const ids = (p: Parameters<typeof newlyRestricted>[2]) =>
      newlyRestricted(access, people, p).map((m) => m.user?.id);
    expect(ids({ kind: "KIND_USER", id: "alan" })).toEqual(["alan"]);
    expect(ids({ kind: "KIND_USER", id: "eve" })).toEqual([]);
    expect(ids({ kind: "KIND_USER", id: "ada" })).toEqual([]);
    expect(ids({ kind: "KIND_TEAM", id: "t" })).toEqual(["alan"]);
    expect(ids({ kind: "KIND_TEAM", id: "gone" })).toEqual([]);
    expect(ids({ kind: "KIND_SERVICE_CREDENTIAL", id: "alan" })).toEqual([]);
  });
  it("restricts only a plain member reaching no database outside Foundry", () => {
    expect(restrictable(member("WORKSPACE_ROLE_OWNER"))).toEqual({
      ok: false,
      why: "Owners and admins see everything.",
    });
    expect(restrictable(member("WORKSPACE_ROLE_ADMIN")).ok).toBe(false);
    expect(restrictable(member("WORKSPACE_ROLE_MEMBER")).ok).toBe(true);
    expect(
      restrictable(
        member("WORKSPACE_ROLE_MEMBER", {
          read: { mode: "all" },
          write: { mode: "none" },
          queryRead: { mode: "none" },
          queryWrite: {},
        }),
      ).ok,
    ).toBe(true);
    for (const reach of ["write", "queryRead", "queryWrite"] as const)
      expect(
        restrictable(
          member("WORKSPACE_ROLE_MEMBER", {
            [reach]: { mode: "selected", projectIds: ["p"] },
          }),
        ),
      ).toMatchObject({
        ok: false,
        why: expect.stringMatching(/^Writes a project/),
      });
  });
});

describe("teams synced from a directory", () => {
  const RAW: wfe.ProjectAccess = { queryRead: { mode: "all" } };
  const person = (
    id: string,
    role: wfe.WorkspaceRole,
    projectAccess?: wfe.ProjectAccess,
  ): wfe.WorkspaceMember => ({
    workspaceId: "ws",
    role,
    user: { id, displayName: id },
    projectAccess,
  });
  const people = [
    person("eve", "WORKSPACE_ROLE_MEMBER"),
    person("grace", "WORKSPACE_ROLE_MEMBER"),
    person("alan", "WORKSPACE_ROLE_MEMBER", RAW),
    person("ada", "WORKSPACE_ROLE_OWNER", RAW),
    person("kat", "WORKSPACE_ROLE_ADMIN", RAW),
  ];
  const directory = { directoryId: "d", groupId: "g", provider: "Okta" };
  const access: wfe.ListFoundryAccessResponse = {
    restrictedUserIds: ["eve"],
    teams: [
      {
        id: "synced",
        memberUserIds: ["eve", "grace", "alan", "ada", "kat"],
        directory,
      },
      { id: "manual", memberUserIds: ["grace", "alan"] },
    ],
  };
  const team = (id: string) => ({ kind: "KIND_TEAM" as const, id });
  const ids = (ms: readonly wfe.WorkspaceMember[]) => ms.map((m) => m.user?.id);

  it("names its directory, else says your directory; a team made by hand has none", () => {
    expect(syncedFrom({ directory })).toBe("Okta");
    expect(syncedFrom({ directory: { groupId: "g" } })).toBe("your directory");
    expect(syncedFrom({ name: "Finance" })).toBeUndefined();
  });

  it("leaves out its plain members with raw access instead of restricting them", () => {
    expect(ids(leftOutBy(access, people, team("synced")))).toEqual(["alan"]);
    // Owners and admins stay on it as they are; Eve is restricted already.
    expect(ids(newlyRestricted(access, people, team("synced")))).toEqual([
      "grace",
    ]);
    // A team made by hand leaves out no one: the WFE refuses its grants.
    expect(leftOutBy(access, people, team("manual"))).toEqual([]);
    expect(ids(newlyRestricted(access, people, team("manual")))).toEqual([
      "grace",
      "alan",
    ]);
    expect(
      leftOutBy(access, people, { kind: "KIND_USER", id: "alan" }),
    ).toEqual([]);
    expect(leftOutBy(access, people, team("gone"))).toEqual([]);
  });

  it("says whom it left out", () => {
    expect(leftOutText([])).toBe("");
    expect(leftOutText(["Alan Turing"])).toBe(
      "Left out: Alan Turing, who writes a project or queries its databases outside Foundry, so the team’s sources can’t confine them.",
    );
    expect(leftOutText(["Alan Turing", "Grace Hopper"])).toMatch(
      /^Left out: Alan Turing, Grace Hopper, who write a project or query its/,
    );
  });

  it("checks the grantee only for sources that are new", () => {
    expect(addsSources([], [general])).toBe(true);
    expect(addsSources([general, stripe], [general])).toBe(false);
    expect(addsSources([general], [])).toBe(false);
    // A table its saved connector covers is nothing new; another set is.
    expect(addsSources([stripe], [invoices])).toBe(false);
    expect(addsSources([invoices], [stripe])).toBe(true);
    expect(addsSources([general], [general, notes])).toBe(true);
    // Everything holds every connector, table and set, never enrichment.
    expect(addsSources([EVERYTHING], [stripe, invoices, general])).toBe(false);
    expect(addsSources([EVERYTHING], [EVERYTHING])).toBe(false);
    expect(addsSources([EVERYTHING], [enrichment])).toBe(true);
    expect(addsSources([stripe, general], [EVERYTHING])).toBe(true);
  });
});

describe("restricted members holding nothing", () => {
  const person = (
    id: string,
    role: wfe.WorkspaceRole = "WORKSPACE_ROLE_MEMBER",
  ): wfe.WorkspaceMember => ({ workspaceId: "ws", role, user: { id } });
  const people = [
    person("eve"),
    person("grace"),
    person("alan"),
    person("bea"),
    person("ada", "WORKSPACE_ROLE_ADMIN"),
  ];
  const held = (principal: wfe.FoundryPrincipal): wfe.FoundryAccessGrant => ({
    principal,
    target: { kind: "KIND_DOCUMENT_SET", documentSetId: "set_general" },
  });

  it("lists restricted plain members with no sources of their own or a team's", () => {
    const access: wfe.ListFoundryAccessResponse = {
      // Ada was restricted as a member, and is an admin now.
      restrictedUserIds: ["eve", "grace", "alan", "ada"],
      grants: [
        held({ kind: "KIND_USER", id: "eve" }),
        held({ kind: "KIND_TEAM", id: "t" }),
      ],
      teams: [
        { id: "t", memberUserIds: ["grace"] },
        { id: "empty", memberUserIds: ["alan"] },
      ],
    };
    expect(
      restrictedHoldingNothing(access, people).map((m) => m.user?.id),
    ).toEqual(["alan"]);
    expect(restrictedHoldingNothing({}, people)).toEqual([]);
  });
});

describe("restricted mode", () => {
  it("keeps a grantee on Ask, its ontologies' overviews and their shared pages", () => {
    for (const path of [
      "/",
      "/ask",
      "/ask/o?thread=q",
      "/ontology",
      "/ontology/o",
      "/ontology/o/documents/d",
      "/explore",
      "/explore/o/records",
      "/explore/o/entities/e",
      "/workspaces",
      "/nowhere",
      // Founder in Slack: the install, and unlinking their own account,
      // and its old address, which goes there.
      "/data/slack",
      "/settings/slack",
      // Its own Gmail, and Google's return from signing in to it.
      "/data/gmail",
      "/gmail/connected",
      // A partner app's consent page, which tells them only owners and
      // admins connect apps.
      "/oauth/authorize",
    ])
      expect(granteeRedirect(path), path).toBeUndefined();
    for (const path of [
      "/data",
      "/data/connections/c",
      "/data/databases",
      "/data/slack/more",
      "/data/gmail/more",
      "/settings",
      "/settings/access",
      "/settings/apps",
      "/settings/members",
      "/settings/slack/more",
      "/ontology/new",
      "/ontology/sample",
      "/agents",
      "/agents/new",
      "/agents/a/runs/r",
      "/workflows",
      "/workflows/a/runs/r",
      "/automations",
      "/automations/a/runs/r",
    ])
      expect(granteeRedirect(path), path).toBe("/ask");
    expect(granteeRedirect("/ontology/o/loads/l")).toBe("/ontology/o");
    expect(granteeRedirect("/ontology/o/versions/v")).toBe("/ontology/o");
    expect(granteeRedirect("/ontology/o/documents")).toBe("/ontology/o");
    // Review, on either tab, and the old Suggestions address.
    expect(granteeRedirect("/ontology/o/review")).toBe("/ontology/o");
    expect(granteeRedirect("/ontology/o/suggestions")).toBe("/ontology/o");
    // The graph isn't theirs: Records is their Explorer.
    expect(granteeRedirect("/explore/o")).toBe("/explore/o/records");
    expect(granteeRedirect("/explore/o/entities")).toBe("/explore/o/records");
    // Usage only with the Usage permission, and its old /workflows
    // addresses, which redirect there.
    for (const path of [
      "/ontology/o/usage",
      "/ontology/o/usage/w",
      "/ontology/o/usage/w/runs/r",
      "/ontology/o/workflows",
      "/ontology/o/workflows/w/runs/r",
    ]) {
      expect(granteeRedirect(path), path).toBe("/ontology/o");
      expect(granteeRedirect(path, true), path).toBeUndefined();
    }
    expect(granteeRedirect("/ontology/o/loads/l", true)).toBe("/ontology/o");
  });

  it("reads the Usage permission: on unless turned off, and off through a team", () => {
    const access: wfe.ListFoundryAccessResponse = {
      teams: [
        { id: "t1", name: "Support", memberUserIds: ["u1"] },
        { id: "t2", name: "Sales", memberUserIds: ["u1", "u2"] },
      ],
      workflowsOff: [
        { kind: "KIND_TEAM", id: "t1" },
        { kind: "KIND_SERVICE_CREDENTIAL", id: "k1" },
      ],
    };
    expect(
      workflowsOn(access, { kind: "KIND_SERVICE_CREDENTIAL", id: "k1" }),
    ).toBe(false);
    expect(
      workflowsOn(access, { kind: "KIND_SERVICE_CREDENTIAL", id: "k2" }),
    ).toBe(true);
    expect(workflowsOn(access, { kind: "KIND_USER", id: "u1" })).toBe(true);
    expect(workflowsOn({}, { kind: "KIND_TEAM", id: "t1" })).toBe(true);
    expect(
      workflowsOffBy(access, { kind: "KIND_USER", id: "u1" }).map(
        (t) => t.name,
      ),
    ).toEqual(["Support"]);
    expect(workflowsOffBy(access, { kind: "KIND_USER", id: "u2" })).toEqual([]);
    expect(workflowsOffBy(access, { kind: "KIND_TEAM", id: "t2" })).toEqual([]);
  });

  it("reads the Sync status permission: off unless turned on", () => {
    const key = (id: string) =>
      ({ kind: "KIND_SERVICE_CREDENTIAL", id }) as const;
    const access = { syncStatusOn: [key("k1")] };
    expect(syncStatusOn(access, key("k1"))).toBe(true);
    expect(syncStatusOn(access, key("k2"))).toBe(false);
    expect(syncStatusOn({}, key("k1"))).toBe(false);
  });

  it("reads only the ontologies a principal's own limit names", () => {
    const eve = { kind: "KIND_USER", id: "u1" } as const,
      team = { kind: "KIND_TEAM", id: "t1" } as const;
    const access: wfe.ListFoundryAccessResponse = {
      ontologies: ["a", "b"].map((ontologyId) => ({
        ontologyId,
        inputs: { tables: [{ connectorId: "c", table: "t" }] },
      })),
      ontologyLimits: [{ principal: eve, ontologyIds: ["b", "gone"] }],
    };
    const reads = (p: wfe.FoundryPrincipal) =>
      readings(access, [EVERYTHING], p as never).map((r) => r.ontologyId);
    expect(ontologyLimitOf(access, eve)).toEqual(["b", "gone"]);
    expect(ontologyLimitOf(access, team)).toBeUndefined();
    expect(reads(eve)).toEqual(["b"]);
    expect(reads(team)).toEqual(["a", "b"]);
    // Naming none is a limit still: it reads nothing.
    access.ontologyLimits = [{ principal: eve }];
    expect(ontologyLimitOf(access, eve)).toEqual([]);
    expect(reads(eve)).toEqual([]);
  });

  it("offers a limit only where it would limit someone", () => {
    const access = { restrictedUserIds: ["u1"] };
    const key = { kind: "KIND_SERVICE_CREDENTIAL", id: "k" } as const;
    expect(limitable(access, key, false)).toBe(true);
    expect(limitable(access, { kind: "KIND_USER", id: "u1" }, false)).toBe(
      true,
    );
    expect(limitable(access, { kind: "KIND_USER", id: "u2" }, false)).toBe(
      false,
    );
    // Sources restrict whoever is given them.
    expect(limitable(access, { kind: "KIND_USER", id: "u2" }, true)).toBe(true);
    expect(limitable(access, { kind: "KIND_TEAM", id: "t" }, true)).toBe(false);
  });

  it("reads through grants where the user can't query the database", () => {
    const o = { id: "o", projectId: "p" };
    // A grantee reads only what its grants cover.
    expect(readAccess({ grantee: true, granted: ["o"] }, o)).toBe("grants");
    expect(readAccess({ grantee: true, granted: [] }, o)).toBe("none");
    // Query access not known (an owner, or a WFE that doesn't say): as today.
    expect(readAccess({ grantee: false, granted: [] }, o)).toBe("database");
    for (const queryRead of [
      { mode: "all" },
      { mode: "selected", projectIds: ["q", "p"] },
    ])
      expect(readAccess({ grantee: false, granted: ["o"], queryRead }, o)).toBe(
        "database",
      );
    // A member who can't query the project reads what grants cover.
    for (const queryRead of [
      {},
      { mode: "none" },
      { mode: "selected", projectIds: ["q"] },
    ]) {
      expect(readAccess({ grantee: false, granted: ["o"], queryRead }, o)).toBe(
        "grants",
      );
      expect(readAccess({ grantee: false, granted: [], queryRead }, o)).toBe(
        "none",
      );
    }
    // An ontology whose project they can't see can't be one they query.
    expect(
      readAccess(
        {
          grantee: false,
          granted: [],
          queryRead: { mode: "selected", projectIds: ["p"] },
        },
        { id: "o" },
      ),
    ).toBe("none");
  });
});

describe("source permissions", () => {
  const names: Record<string, string> = {
    ada: "Ada Lovelace",
    grace: "Grace Hopper",
    bob: "bob@elsewhere.example",
  };
  const name = (userId: string) => names[userId] || "Unknown user";
  const relative = (at: string) => `at ${at}`;
  const slack: wfe.FoundrySourceAudience = {
    connectorId: "c",
    kind: "slack",
    readAt: "2026-11-20T10:00:00Z",
    stale: false,
    everyoneItems: 5,
    membersItems: 1,
    grantees: 2,
  };

  it("tells a read that worked from a stale one and none", () => {
    expect(audienceRead(slack)).toEqual({
      kind: "fresh",
      at: "2026-11-20T10:00:00Z",
    });
    expect(audienceRead({ ...slack, stale: true })).toEqual({
      kind: "stale",
      at: "2026-11-20T10:00:00Z",
    });
    // Stale without a read is one that never worked.
    expect(audienceRead({ stale: true })).toEqual({ kind: "never" });
    expect(audienceRead({})).toEqual({ kind: "never" });
  });

  it("says what a Slack connection follows, when it was read, and whom of the people it narrows it matches", () => {
    expect(sourcePermissions(slack, name, relative)).toEqual({
      follows: "Follows Slack channel membership",
      line: "Read at 2026-11-20T10:00:00Z · 5 public channels, 1 private · 2 of 2 restricted people matched",
      notes: [],
    });
    expect(
      sourcePermissions(
        {
          ...slack,
          everyoneItems: 1,
          membersItems: 2,
          grantees: 4,
          unmatchedUserIds: ["bob", "nobody"],
          guestUserIds: ["grace"],
        },
        name,
        relative,
      ),
    ).toEqual({
      follows: "Follows Slack channel membership",
      line: "Read at 2026-11-20T10:00:00Z · 1 public channel, 2 private · 2 of 4 restricted people matched",
      notes: [
        "Not in Slack by their email: bob@elsewhere.example, Unknown user. Restricted, they read none of its channels, and none of its users.",
        "A guest in Slack: Grace Hopper. Restricted, they read only the private channels that list them, and none of its users.",
      ],
    });
    expect(
      sourcePermissions(
        { ...slack, guestUserIds: ["grace", "ada"] },
        name,
        relative,
      ).notes,
    ).toEqual([
      "Guests in Slack: Grace Hopper, Ada Lovelace. Restricted, they read only the private channels that list them, and none of its users.",
    ]);
    expect(
      sourcePermissions({ ...slack, grantees: 1 }, name, relative).line,
    ).toContain("1 of 1 restricted person matched");
  });

  it("lists five names, then counts the rest", () => {
    expect(listNames([])).toBe("");
    expect(listNames(["Ada", "Eve"])).toBe("Ada, Eve");
    expect(listNames(["A", "B", "C", "D", "E"])).toBe("A, B, C, D, E");
    expect(listNames(["A", "B", "C", "D", "E", "F", "G"])).toBe(
      "A, B, C, D, E and 2 more",
    );
    const many = Array.from({ length: 10_000 }, (_, i) => `u${i}`);
    expect(
      sourcePermissions(
        { ...slack, grantees: many.length, unmatchedUserIds: many },
        (id) => id,
        relative,
      ).notes[0],
    ).toBe(
      "Not in Slack by their email: u0, u1, u2, u3, u4 and 9,995 more. Restricted, they read none of its channels, and none of its users.",
    );
  });

  it("says a connection with more channels than a restricted person may read the tables of", () => {
    const over = { ...slack, everyoneItems: MAX_HELD_ITEMS, membersItems: 1 };
    expect(sourcePermissions(over, name, relative).notes).toEqual([
      "Over 1,000 channels: someone restricted who is in more than 1,000 reads its documents, but none of its tables.",
    ]);
    expect(
      sourcePermissions({ ...over, membersItems: 0 }, name, relative).notes,
    ).toEqual([]);
  });

  it("reads counts the WFE leaves out as none", () => {
    expect(
      sourcePermissions(
        { kind: "slack", readAt: "2026-11-20T10:00:00Z" },
        name,
        relative,
      ).line,
    ).toBe(
      "Read at 2026-11-20T10:00:00Z · 0 public channels, 0 private · 0 of 0 restricted people matched",
    );
  });

  it("says when a read is stale or never worked, and why the last one failed", () => {
    expect(
      sourcePermissions({ ...slack, stale: true }, name, relative).line,
    ).toBe(
      "Last read at 2026-11-20T10:00:00Z, too long ago: only owners, admins and members who aren’t restricted read it until a sync reads them again · 5 public channels, 1 private · 2 of 2 restricted people matched",
    );
    const never = sourcePermissions(
      {
        connectorId: "c",
        kind: "slack",
        stale: true,
        grantees: 1,
        unmatchedUserIds: ["ada"],
        problem: {
          message: "add the users:read.email scope to the app and reinstall it",
          at: "2026-11-21T10:00:00Z",
        },
      },
      name,
      relative,
    );
    expect(never.line).toBe(
      "Not read yet: only owners, admins and members who aren’t restricted read it until a sync reads them again · 0 of 1 restricted person matched",
    );
    expect(never.notes).toEqual([
      "Not in Slack by their email: Ada Lovelace. Restricted, they read none of its channels, and none of its users.",
      "The last read of who it shares what with failed: add the users:read.email scope to the app and reinstall it.",
    ]);
    expect(SLACK_GRANT_NOTE).toBe(
      "only the channels each person is in, now and later",
    );
  });
});

describe("a link to a key's sources", () => {
  it("names a service credential, and nothing else", () => {
    const link = new URL(workspacePaths.keySources("sc 1"), "http://x");
    expect(link.pathname).toBe("/settings/access");
    expect(keyParam(link.searchParams.get("principal"))).toBe("sc 1");
    expect(keyParam("service_credential:sc_1")).toBe("sc_1");
    for (const raw of [
      null,
      "",
      "service_credential:",
      "user:usr_1",
      "team:t_1",
      "KIND_SERVICE_CREDENTIAL:sc_1",
    ])
      expect(keyParam(raw)).toBeNull();
  });
});

describe("subgraph grants", () => {
  // Customer contracts split into core (customers, General), billing
  // (invoices, using core) and usage (events, shared with billing).
  const T = (table: string): wfe.FoundryAccessTarget => ({
    kind: "KIND_TABLE",
    connectorId: "conn_stripe",
    table,
  });
  const set: wfe.FoundryAccessTarget = {
    kind: "KIND_DOCUMENT_SET",
    documentSetId: "set_general",
  };
  const contracts: wfe.FoundryOntologyAccess = {
    ontologyId: "o",
    inputs: {
      tables: ["customers", "invoices", "events"].map((table) => ({
        connectorId: "conn_stripe",
        table,
      })),
      documentSets: [{ documentSetId: "set_general" }],
    },
    subgraphs: [
      {
        name: "billing",
        uses: ["core"],
        targets: [T("invoices")],
        shared: [{ target: T("events"), subgraphs: ["billing", "usage"] }],
      },
      { name: "core", targets: [T("customers"), set] },
      {
        name: "usage",
        uses: ["billing"],
        shared: [{ target: T("events"), subgraphs: ["billing", "usage"] }],
      },
    ],
  };
  const row = (
    subgraph: string,
    principal: wfe.FoundryPrincipal = eve,
    state: wfe.FoundrySubgraphGrantState = "FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE",
  ): wfe.FoundrySubgraphGrant => ({
    principal,
    ontologyId: "o",
    subgraph,
    state,
  });

  it("keys a ref by its ontology and name", () => {
    expect(subgraphKey({ ontologyId: "o", subgraph: "billing" })).toBe(
      "o/billing",
    );
  });

  it("gives a subgraph's own sources, and a shared one only with every sharer", () => {
    expect(subgraphChoice(contracts, new Set(["billing"]), false)).toEqual({
      granted: ["billing"],
      reaches: [T("invoices")],
      needs: [{ target: T("events"), missing: ["usage"] }],
      missingUses: ["core"],
    });
    expect(
      subgraphChoice(contracts, new Set(["billing", "usage"]), false),
    ).toEqual({
      granted: ["billing", "usage"],
      reaches: [T("invoices"), T("events")],
      needs: [],
      missingUses: ["core"],
    });
  });

  it("grants what a subgraph uses, through any number of uses, when asked", () => {
    const c = subgraphChoice(contracts, new Set(["usage"]), true);
    expect(c.granted).toEqual(["billing", "core", "usage"]);
    expect(c.missingUses).toEqual([]);
    expect(c.needs).toEqual([]);
    expect(c.reaches).toEqual(
      expect.arrayContaining([T("invoices"), T("events"), T("customers"), set]),
    );
    // A name the ontology doesn't list gives nothing, used or not.
    expect(subgraphChoice(contracts, new Set(["nope"]), true)).toEqual({
      granted: [],
      reaches: [],
      needs: [],
      missingUses: [],
    });
    expect(subgraphChoice({}, new Set(["billing"]), false).reaches).toEqual([]);
  });

  it("expands refs as grants, each ontology's held together", () => {
    const access: wfe.ListFoundryAccessResponse = { ontologies: [contracts] };
    const events: Grant = { ...invoices, table: "events" };
    expect(
      subgraphTargets(access, [
        { ontologyId: "o", subgraph: "billing" },
        { ontologyId: "o", subgraph: "usage" },
      ]),
    ).toEqual([invoices, events]);
    // Apart, neither gives the source they share.
    expect(
      subgraphTargets(access, [{ ontologyId: "o", subgraph: "usage" }]),
    ).toEqual([]);
    // An ontology the list doesn't carry gives nothing.
    expect(
      subgraphTargets(access, [{ ontologyId: "gone", subgraph: "core" }]),
    ).toEqual([]);
  });

  it("reads a principal's grants with its teams' and their subgraph grants", () => {
    const team: wfe.FoundryPrincipal = { kind: "KIND_TEAM", id: "t" };
    const access: wfe.ListFoundryAccessResponse = {
      ontologies: [contracts],
      teams: [{ id: "t", memberUserIds: ["usr_eve"] }],
      grants: [
        {
          principal: eve,
          target: { kind: "KIND_DOCUMENT_SET", documentSetId: "set_notes" },
        },
      ],
      subgraphGrants: [
        row("billing", team),
        row("core", { kind: "KIND_USER", id: "usr_alan" }),
      ],
    };
    const self = { kind: "KIND_USER", id: "usr_eve" } as const;
    expect(heldGrants(access, self)).toEqual([notes, invoices]);
    expect(heldSubgraphGrants(access, self).map((g) => g.subgraph)).toEqual([
      "billing",
    ]);
    // Readings count what the subgraph grants give.
    expect(
      readings(access, [], self, [{ ontologyId: "o", subgraph: "core" }]).map(
        (r) => [r.ontologyId, r.reach],
      ),
    ).toEqual([["o", "part"]]);
  });

  it("reads each state, and words why one gives nothing", () => {
    const of = (
      state: wfe.FoundrySubgraphGrantState | undefined,
      unresolvedSources?: number,
    ) => grantState({ state, unresolvedSources });
    expect(of("FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE")).toEqual({
      kind: "active",
    });
    expect(of("FOUNDRY_SUBGRAPH_GRANT_STATE_UNRESOLVED", 2)).toEqual({
      kind: "unresolved",
      sources: 2,
    });
    // At least one source is gone in part.
    expect(of("FOUNDRY_SUBGRAPH_GRANT_STATE_UNRESOLVED")).toEqual({
      kind: "unresolved",
      sources: 1,
    });
    expect(of("FOUNDRY_SUBGRAPH_GRANT_STATE_NO_CURRENT_LOAD").kind).toBe(
      "no_current_load",
    );
    expect(of("FOUNDRY_SUBGRAPH_GRANT_STATE_NOT_IN_VERSION").kind).toBe(
      "not_in_version",
    );
    for (const unknown of [
      "FOUNDRY_SUBGRAPH_GRANT_STATE_UNREADABLE",
      "FOUNDRY_SUBGRAPH_GRANT_STATE_UNSPECIFIED",
      undefined,
    ] as const)
      expect(of(unknown).kind).toBe("unreadable");
    const text = (s: ReturnType<typeof grantState>) =>
      grantStateText(s, { subgraph: "billing" }, "Customer contracts");
    expect(
      [
        of("FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE"),
        of("FOUNDRY_SUBGRAPH_GRANT_STATE_UNRESOLVED", 2),
        of("FOUNDRY_SUBGRAPH_GRANT_STATE_UNRESOLVED", 1),
        of("FOUNDRY_SUBGRAPH_GRANT_STATE_NO_CURRENT_LOAD"),
        of("FOUNDRY_SUBGRAPH_GRANT_STATE_NOT_IN_VERSION"),
        of("FOUNDRY_SUBGRAPH_GRANT_STATE_UNREADABLE"),
      ].map((s) => [text(s), gives(s)]),
    ).toEqual([
      ["Applies", true],
      ["Applies in part: 2 sources it reads are gone", true],
      ["Applies in part: 1 source it reads is gone", true],
      ["Not applied: Customer contracts has no current load", false],
      ["Not applied: its current load has no billing", false],
      ["Not applied: this version’s subgraphs can’t be read", false],
    ]);
  });

  it("says a subgraph loss once, with why", () => {
    const loss = { principal: eve, ontologyId: "o" };
    expect(
      lossLines(
        [
          loss,
          { ...loss, subgraph: { ontologyId: "o", subgraph: "billing" } },
          { principal: eve, ontologyId: "o_2" },
        ],
        () => "Eve Adler",
        (id) => ({ o: "Customer contracts", o_2: "Renewals" })[id] || id,
      ),
    ).toEqual([
      "Eve Adler: Renewals",
      "Eve Adler stops reading billing of Customer contracts: the version it changes to has no billing, or its subgraphs can’t be read",
    ]);
  });

  it("says who reads more through a subgraph, a source by its name", () => {
    const names = {
      connection: (id: string) => ({ conn_stripe: "Stripe" })[id] || id,
      set: (id: string) => ({ set_general: "General" })[id] || id,
    };
    expect(
      gainLines(
        [
          {
            principal: eve,
            subgraph: { ontologyId: "o", subgraph: "billing" },
            added: [T("invoices_2024")],
          },
          {
            principal: { kind: "KIND_TEAM", id: "t" },
            subgraph: { ontologyId: "o", subgraph: "core" },
            added: [
              set,
              { kind: "KIND_CONNECTOR", connectorId: "conn_stripe" },
            ],
          },
          // Nothing added says nothing.
          { principal: eve, subgraph: { ontologyId: "o", subgraph: "usage" } },
        ],
        (p) => ({ usr_eve: "Eve Adler", t: "Sales" })[p.id || ""] || "Someone",
        () => "Customer contracts",
        names,
      ),
    ).toEqual([
      "Eve Adler will also read invoices_2024 through billing of Customer contracts",
      "Sales will also read General, Stripe through core of Customer contracts",
    ]);
  });

  it("counts a member holding only subgraph grants as holding sources", () => {
    const people: wfe.WorkspaceMember[] = ["eve", "alan"].map((id) => ({
      workspaceId: "ws",
      role: "WORKSPACE_ROLE_MEMBER",
      user: { id },
    }));
    const access: wfe.ListFoundryAccessResponse = {
      restrictedUserIds: ["eve", "alan"],
      // Eve's gives nothing now: it still holds her.
      subgraphGrants: [
        row(
          "billing",
          { kind: "KIND_USER", id: "eve" },
          "FOUNDRY_SUBGRAPH_GRANT_STATE_NOT_IN_VERSION",
        ),
      ],
    };
    expect(
      restrictedHoldingNothing(access, people).map((m) => m.user?.id),
    ).toEqual(["alan"]);
  });
});

describe("the grant dialog's subgraphs", () => {
  const eveUser = { kind: "KIND_USER", id: "usr_eve" } as const;
  // Contracts by area: core (Customer and Contract, from customers and
  // General) and billing (Invoice, from invoices, using core); usage (no
  // types, using billing) shares events with billing.
  const T = (table: string): wfe.FoundryAccessTarget => ({
    kind: "KIND_TABLE",
    connectorId: "conn_stripe",
    table,
  });
  const general: wfe.FoundryAccessTarget = {
    kind: "KIND_DOCUMENT_SET",
    documentSetId: "set_general",
  };
  const names = {
    connection: (id: string) =>
      id === "conn_stripe" ? "Stripe" : "A deleted connection",
    set: (id: string) => (id === "set_general" ? "General" : "A deleted set"),
  };
  const areas: wfe.FoundryOntologyAccess = {
    ontologyId: "o",
    inputs: {
      tables: [{ connectorId: "conn_stripe", table: "invoices" }],
      documentSets: [{ documentSetId: "set_general" }],
    },
    subgraphs: [
      {
        name: "billing",
        uses: ["core"],
        types: ["Invoice"],
        targets: [T("invoices")],
        shared: [{ target: T("events"), subgraphs: ["billing", "usage"] }],
      },
      {
        name: "core",
        types: ["Contract", "Customer"],
        targets: [T("customers"), general],
      },
      {
        name: "usage",
        uses: ["billing"],
        shared: [{ target: T("events"), subgraphs: ["billing", "usage"] }],
      },
    ],
  };
  const ref = (subgraph: string, ontologyId = "o") => ({
    ontologyId,
    subgraph,
  });
  const row = (
    subgraph: string,
    state: wfe.FoundrySubgraphGrantState = "FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE",
    principal: wfe.FoundryPrincipal = eve,
    ontologyId = "o",
  ): wfe.FoundrySubgraphGrant => ({ principal, ontologyId, subgraph, state });

  it("says a source in a word", () => {
    expect(targetWord(T("invoices"), names)).toBe("invoices");
    expect(targetWord(general, names)).toBe("General");
    expect(
      targetWord({ kind: "KIND_CONNECTOR", connectorId: "conn_stripe" }, names),
    ).toBe("Stripe");
    expect(targetWord({ kind: "KIND_WORKSPACE" }, names)).toBe(
      "everything in the workspace",
    );
    expect(targetWord({ kind: "KIND_ENRICHMENT" }, names)).toBe(
      "People enrichment",
    );
    expect(targetWord({ kind: "KIND_TABLE" }, names)).toBe("a table");
  });

  it("joins names without a serial comma", () => {
    expect(joinAnd([])).toBe("");
    expect(joinAnd(["core"])).toBe("core");
    expect(joinAnd(["Customer", "Contract"])).toBe("Customer and Contract");
    expect(joinAnd(["a", "b", "c"])).toBe("a, b and c");
  });

  it("shows the section for a held row, an ontology with subgraphs, or one that could have them", () => {
    expect(showsSubgraphs({}, eveUser)).toBe(false);
    expect(showsSubgraphs({ ontologies: [{ ontologyId: "x" }] }, eveUser)).toBe(
      false,
    );
    expect(showsSubgraphs({ ontologies: [areas] }, eveUser)).toBe(true);
    expect(
      showsSubgraphs(
        { ontologies: [{ ontologyId: "x", splitVersion: "v4" }] },
        eveUser,
      ),
    ).toBe(true);
    // Its own row, of an ontology that no longer lists subgraphs.
    expect(showsSubgraphs({ subgraphGrants: [row("billing")] }, eveUser)).toBe(
      true,
    );
    // Someone else's row doesn't show it for Eve.
    expect(
      showsSubgraphs(
        {
          subgraphGrants: [
            row("billing", undefined, { kind: "KIND_TEAM", id: "t" }),
          ],
        },
        eveUser,
      ),
    ).toBe(false);
  });

  it("sends the picks, and what a ticked pick uses, each once", () => {
    const access = { ontologies: [areas] };
    expect(effectiveRefs(access, [ref("billing")], new Set())).toEqual([
      ref("billing"),
    ]);
    expect(
      effectiveRefs(access, [ref("billing")], new Set(["o/billing"])),
    ).toEqual([ref("billing"), ref("core")]);
    // Through any number of uses, picked ones not repeated.
    expect(
      effectiveRefs(access, [ref("usage"), ref("core")], new Set(["o/usage"])),
    ).toEqual([ref("usage"), ref("core"), ref("billing")]);
    // A tick of a ref no longer picked, or of an ontology not listed, adds nothing.
    expect(effectiveRefs(access, [], new Set(["o/billing"]))).toEqual([]);
    expect(
      effectiveRefs(
        access,
        [ref("billing", "gone")],
        new Set(["gone/billing"]),
      ),
    ).toEqual([ref("billing", "gone")]);
  });

  it("tells whether two lists of refs grant the same", () => {
    expect(sameRefs([ref("a"), ref("b")], [ref("b"), ref("a")])).toBe(true);
    expect(sameRefs([ref("a")], [ref("a"), ref("a")])).toBe(true);
    expect(sameRefs([ref("a")], [ref("a", "p")])).toBe(false);
    expect(sameRefs([], [])).toBe(true);
  });

  it("says what a subgraph reads", () => {
    expect(subgraphReadsText(areas.subgraphs![0]!, names)).toBe(
      "Reads: invoices, events",
    );
    expect(subgraphReadsText(areas.subgraphs![1]!, names)).toBe(
      "Reads: customers, General",
    );
    expect(subgraphReadsText({ name: "x" }, names)).toBe("Reads nothing yet");
  });

  it("says what a pick lacks without the subgraphs it uses", () => {
    expect(usesCallout(areas, "billing", new Set(["billing"]))).toEqual({
      title: "Billing uses core",
      text: "Without core, they see billing’s Invoice but not the Contract and Customer it links to, and no links between them.",
    });
    // Granted too, nothing is said.
    expect(usesCallout(areas, "billing", new Set(["billing", "core"]))).toBe(
      null,
    );
    // Using nothing, or not listed, nothing either.
    expect(usesCallout(areas, "core", new Set(["core"]))).toBe(null);
    expect(usesCallout(areas, "nope", new Set())).toBe(null);
    // A pick without types, using billing and through it core.
    expect(usesCallout(areas, "usage", new Set(["usage"]))).toEqual({
      title: "Usage uses billing and core",
      text: "Without billing and core, they see usage but not the Invoice, Contract and Customer it links to, and no links between them.",
    });
    // Several types link; a used subgraph without types has no links to name.
    const more: wfe.FoundryOntologyAccess = {
      subgraphs: [
        { name: "sales", uses: ["empty"], types: ["Deal", "Quote"] },
        { name: "empty" },
      ],
    };
    expect(usesCallout(more, "sales", new Set(["sales"]))).toEqual({
      title: "Sales uses empty",
      text: "Without empty, they see sales’s Deal and Quote, and no links to empty.",
    });
    expect(
      usesCallout(
        {
          subgraphs: [...more.subgraphs!, { name: "x", types: ["A"] }].map(
            (s) => (s.name === "empty" ? { ...s, types: ["Account"] } : s),
          ),
        },
        "sales",
        new Set(["sales"]),
      )?.text,
    ).toBe(
      "Without empty, they see sales’s Deal and Quote but not the Account they link to, and no links between them.",
    );
  });

  it("says a shared source needs its other readers", () => {
    expect(
      sharedNeedText({ target: T("events"), missing: ["usage"] }, names),
    ).toBe("events is also read by usage: they read it only with usage too.");
    expect(
      sharedNeedText({ target: general, missing: ["core", "usage"] }, names),
    ).toBe(
      "General is also read by core and usage: they read it only with core and usage too.",
    );
  });

  it("lists the other ontologies a granted source is read in", () => {
    const renewals: wfe.FoundryOntologyAccess = {
      ontologyId: "r",
      inputs: { tables: [{ connectorId: "conn_stripe", table: "invoices" }] },
    };
    const notes: wfe.FoundryOntologyAccess = {
      ontologyId: "n",
      inputs: { documentSets: [{ documentSetId: "set_general" }, {}] },
    };
    const other: wfe.FoundryOntologyAccess = {
      ontologyId: "x",
      inputs: { tables: [{ connectorId: "conn_stripe", table: "refunds" }] },
    };
    const access = {
      ontologies: [areas, renewals, notes, other, { ontologyId: "e" }],
    };
    expect(alsoReadableIn(access, "o", [T("invoices")])).toEqual(["r"]);
    expect(alsoReadableIn(access, "o", [T("invoices"), general])).toEqual([
      "r",
      "n",
    ]);
    expect(alsoReadableIn(access, "o", [])).toEqual([]);
    // Its own ontology is never listed.
    expect(alsoReadableIn(access, "r", [T("invoices")])).toEqual(["o"]);
  });

  it("says a principal's rows in one line, marking those that give nothing", () => {
    const name = (id: string) =>
      id === "o" ? "Contracts by area" : "Renewals";
    expect(subgraphGrantsLine([], name)).toBe("");
    expect(
      subgraphGrantsLine(
        [
          row("billing"),
          row("core", "FOUNDRY_SUBGRAPH_GRANT_STATE_NOT_IN_VERSION"),
          row("core", "FOUNDRY_SUBGRAPH_GRANT_STATE_UNRESOLVED", eve, "r"),
        ],
        name,
      ),
    ).toBe(
      "By subgraph: billing and core (not applied) of Contracts by area; core of Renewals",
    );
  });

  it("says who holds each subgraph of an ontology", () => {
    const who = (p: wfe.FoundryPrincipal) =>
      p.kind === "KIND_TEAM" ? "Sales" : "Eve Adler";
    const team = { kind: "KIND_TEAM", id: "t" } as const;
    expect(subgraphHoldersLine([], "o", who)).toBe("");
    expect(
      subgraphHoldersLine(
        [
          row("core"),
          row("billing", undefined, team),
          row("billing"),
          row("billing", undefined, eve, "other"),
        ],
        "o",
        who,
      ),
    ).toBe("By subgraph: billing (Sales, Eve Adler), core (Eve Adler)");
  });

  it("buckets how many subgraph grants a save leaves", () => {
    expect([0, 1, 2, 5, 6, 100].map(subgraphCount)).toEqual([
      "1",
      "1",
      "2-5",
      "2-5",
      "6+",
      "6+",
    ]);
  });
});

describe("subgraph shapes with the WFE's defaults left out", () => {
  // grpc-gateway leaves out empty fields: every reader of a subgraph grant,
  // a subgraph, a loss or a gain reads what is missing as empty.
  const who = (p: wfe.FoundryPrincipal) => p.id || "nobody";
  const onto = (id: string) => id || "an ontology";
  const names = {
    connection: (id: string) => `conn:${id}`,
    set: (id: string) => `set:${id}`,
  };
  const invoicesTable: wfe.FoundryAccessTarget = {
    kind: "KIND_TABLE",
    connectorId: "conn_stripe",
    table: "invoices",
  };
  // A subgraph without a name that uses core, and core sharing a source
  // the WFE named no target or subgraphs for.
  const sparse: wfe.FoundryOntologyAccess = {
    subgraphs: [
      { uses: ["core"] },
      { name: "core", targets: [invoicesTable], shared: [{}] },
    ],
  };

  it("reads a grant without its ontology, subgraph or principal", () => {
    expect(refOf({})).toEqual({ ontologyId: "", subgraph: "" });
    expect(
      subgraphGrantsOf([{}], { kind: "KIND_USER", id: "usr_eve" }),
    ).toEqual([]);
    expect(grantStateText({ kind: "not_in_version" }, {}, "Contracts")).toBe(
      "Not applied: its current load has no such subgraph",
    );
    expect(subgraphGrantsLine([{}], onto)).toBe(
      "By subgraph:  (not applied) of an ontology",
    );
    expect(subgraphHoldersLine([{ ontologyId: "o" }], "o", who)).toBe(
      "By subgraph:  (nobody)",
    );
  });

  it("chooses among subgraphs without names or shared targets", () => {
    expect(subgraphChoice(sparse, new Set(["", "core"]), false)).toEqual({
      granted: ["", "core"],
      reaches: [invoicesTable, {}],
      needs: [],
      missingUses: [],
    });
    expect(subgraphChoice(sparse, new Set([""]), false)).toEqual({
      granted: [""],
      reaches: [],
      needs: [],
      missingUses: ["core"],
    });
    expect(
      subgraphTargets({ ontologies: [sparse] }, [
        { ontologyId: "", subgraph: "core" },
      ]),
    ).toEqual([invoices]);
    expect(subgraphReadsText({ shared: [{}] }, names)).toBe(
      "Reads nothing yet",
    );
    expect(usesCallout({}, "billing", new Set())).toBe(null);
    expect(usesCallout({ subgraphs: [{}] }, "", new Set())).toBe(null);
  });

  it("reads a workspace without ontologies", () => {
    const billing = { ontologyId: "o", subgraph: "billing" };
    expect(effectiveRefs({}, [billing], new Set(["o/billing"]))).toEqual([
      billing,
    ]);
    expect(alsoReadableIn({}, "o", [{ kind: "KIND_DOCUMENT_SET" }])).toEqual(
      [],
    );
    expect(
      alsoReadableIn(
        {
          ontologies: [
            {
              inputs: {
                tables: [{ connectorId: "conn_stripe", table: "invoices" }],
              },
            },
          ],
        },
        "o",
        [invoicesTable],
      ),
    ).toEqual([""]);
  });

  it("words losses and gains without their principal or ontology", () => {
    expect(
      lossLines(
        [
          { principal: eve, ontologyId: "o", subgraph: { subgraph: "core" } },
          { subgraph: { subgraph: "billing" } },
        ],
        who,
        onto,
      ),
    ).toEqual([
      "usr_eve stops reading core of o: the version it changes to has no core, or its subgraphs can’t be read",
      "nobody stops reading billing of an ontology: the version it changes to has no billing, or its subgraphs can’t be read",
    ]);
    expect(
      gainLines(
        [
          {
            added: [{ kind: "KIND_DOCUMENT_SET" }, { kind: "KIND_CONNECTOR" }],
          },
          { added: [] },
          {},
        ],
        who,
        onto,
        names,
      ),
    ).toEqual([
      `nobody will also read ${listNames(["set:", "conn:"])} through a subgraph of an ontology`,
    ]);
  });
});
