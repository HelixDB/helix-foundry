import { describe, expect, it } from "vitest";
import acme from "../../backend/onboarding/sample/acme.json";
import agentBundle from "../../mock/fixtures/agent-bundle.json";
import contractsBundle from "../../mock/fixtures/agent-bundle-contracts.json";
import foundryDefinition from "../../mock/fixtures/foundry-definition.json";
import { ACME_SPLIT } from "../../mock/fixtures/subgraphs";
import { normName } from "../../mock/graph/extract";
import {
  MAX_NAMING_KEYS,
  NO_NAMING,
  displayProp,
  groupsOf,
  isInternal,
  keyText,
  nameRank,
  namingKeys,
  namingOf,
  normalizeName,
  opaque,
  readable,
  shortId,
  type Naming,
} from "@/web/areas/explore/naming";
import { checkPlan } from "@/web/areas/ontology/subgraphs";

// The readable-name rules: by the current version's types, names first,
// then a prop naming the node, then a key that reads as more than an id,
// then a way to reach it or another name, then the stored name, then any
// key, then a short id; labels the version doesn't know keep their raw
// label and go by the same rules over their props.

const contracts = namingOf({
  id: "ver_3",
  format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
  definition: contractsBundle,
});
const shop = namingOf({
  id: "ver_2",
  format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
  definition: agentBundle,
});
const v1 = namingOf({
  id: "ver_1",
  format: "ONTOLOGY_FORMAT_FOUNDRY_V1",
  definition: foundryDefinition,
});

describe("namingOf", () => {
  it("reads an agent draft's types, keys, names and links", () => {
    expect(contracts.version).toBe("ver_3");
    expect([...contracts.types.keys()]).toEqual([
      "Contract",
      "Customer",
      "Invoice",
    ]);
    expect(contracts.types.get("Customer")).toMatchObject({
      key: ["customer_id"],
      names: ["company_name"],
    });
    expect(contracts.types.get("Customer")!.props.map((p) => p.name)).toEqual([
      "company_name",
      "currency",
      "customer_id",
      "email",
    ]);
    expect(contracts.types.get("Contract")).toMatchObject({
      key: [],
      names: [],
      props: [
        { name: "signed_on", type: "date" },
        { name: "term_months", type: "integer" },
      ],
    });
    expect([...contracts.links]).toEqual(["billed_to", "signed_with"]);
  });

  it("keys Definition v1's entities by their primary key, with no names", () => {
    expect(v1.version).toBe("ver_1");
    expect(v1.types.get("Customer")).toMatchObject({
      key: ["customer_id"],
      names: [],
    });
    expect(v1.types.get("Customer")!.props.map((p) => p.name)).toContain(
      "email",
    );
    expect(v1.links.size).toBeGreaterThan(0);
  });

  it("goes by nothing without a version, or with one that doesn't parse", () => {
    expect(namingOf(null)).toBe(NO_NAMING);
    expect(namingOf(undefined)).toBe(NO_NAMING);
    const broken = namingOf({
      id: "ver_x",
      format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
      definition: { ontology_toml: "[types.A" },
    });
    expect(broken).toMatchObject({ version: "ver_x" });
    expect(broken.types.size).toBe(0);
    // A Definition v1 without entities knows no type either, and an entity
    // without a primary key is known by its name.
    expect(namingOf({ id: "ver_y" }).types.size).toBe(0);
    expect(
      namingOf({
        id: "ver_z",
        definition: { entities: [{ name: "Note" }] },
      }).types.get("Note"),
    ).toEqual({ name: "Note", props: [], key: [], names: [] });
  });
});

describe("a version's subgraphs", () => {
  // The worked split of the sample's draft: core, billing and usage.
  const cut = checkPlan(
    { ontologyToml: acme.ontology_toml, mappingsToml: acme.mappings_toml },
    ACME_SPLIT,
  );
  if (!("ontologyToml" in cut)) throw new Error("the worked split is refused");
  const worked = (ontology_toml: string) =>
    namingOf({
      id: "ver_2",
      format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
      definition: { ...acme, ontology_toml },
    });
  const listed = (naming: Naming) =>
    groupsOf(naming)?.map((g) => ({
      title: g.title,
      nodes: [...g.nodes].sort(),
      edges: [...g.edges].sort(),
    }));

  it("are none for a whole draft, Definition v1, no version and a broken file", () => {
    for (const naming of [
      contracts,
      shop,
      v1,
      NO_NAMING,
      namingOf({
        id: "ver_x",
        format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
        definition: { ontology_toml: "[types.A" },
      }),
    ]) {
      expect(naming.layout).toEqual({ kind: "whole" });
      expect(groupsOf(naming)).toBeNull();
    }
  });

  it("are a split draft's, with where each type and link lives", () => {
    const naming = worked(cut.ontologyToml);
    if (naming.layout.kind !== "split") throw new Error("a whole layout");
    expect(naming.layout.subgraphs.map((s) => s.name)).toEqual([
      "billing",
      "core",
      "usage",
    ]);
    expect(naming.layout.homes.types.get("Invoice")).toBe("billing");
    expect(naming.layout.homes.links.get("usage_of")).toBe("usage");
    expect(naming.layout.problems).toEqual([]);
  });

  it("group its labels by subgraph in name order, then its bridges", () => {
    expect(listed(worked(cut.ontologyToml))).toEqual([
      {
        title: "billing",
        nodes: ["Invoice", "Plan", "Subscription"],
        edges: ["invoice_for", "on_plan"],
      },
      {
        title: "core",
        nodes: ["Account", "Commitment", "Contact", "Conversation", "Ticket"],
        edges: [
          "attended_by",
          "contact_at",
          "conversation_with",
          "discussed",
          "promised_to",
          "requested_by",
          "ticket_for",
        ],
      },
      { title: "usage", nodes: ["MonthlyUsage"], edges: [] },
      // Each links two subgraphs: listed once, under neither.
      { title: "Bridges", nodes: [], edges: ["subscription_of", "usage_of"] },
    ]);
  });

  it("group a projected file that would fail the checks, which nothing runs on it", () => {
    // What a grantee of part of it may be shown: core no longer exports
    // Account, which the bridges into it need.
    const projected = worked(
      cut.ontologyToml.replace('exports = ["Account"]\n', ""),
    );
    if (projected.layout.kind !== "split") throw new Error("a whole layout");
    expect(projected.layout.problems.length).toBeGreaterThan(0);
    expect(listed(projected)).toEqual(listed(worked(cut.ontologyToml)));
  });

  it("have no Bridges group when no link crosses", () => {
    // One subgraph holding everything.
    const one = checkPlan(
      { ontologyToml: acme.ontology_toml, mappingsToml: acme.mappings_toml },
      {
        subgraphs: { core: { description: "All of it." } },
        homes: {
          types: Object.fromEntries(
            Object.keys(ACME_SPLIT.homes.types).map((t) => [t, "core"]),
          ),
        },
      },
    );
    if (!("ontologyToml" in one)) throw new Error("refused");
    const groups = listed(worked(one.ontologyToml))!;
    expect(groups.map((g) => g.title)).toEqual(["core"]);
    expect(groups[0]!.nodes).toHaveLength(9);
    expect(groups[0]!.edges).toHaveLength(11);
  });
});

describe("readable", () => {
  it("names a type by its first non-empty names prop", () => {
    expect(
      readable(
        contracts,
        "Customer",
        {
          customer_id: "cus_GLOBEX01",
          company_name: "  Globex   Corporation ",
          name: "Old name",
        },
        4,
      ),
    ).toEqual({
      name: "Globex Corporation",
      type: "Customer",
      known: true,
      by: "names",
    });
    const two: Naming = {
      ...NO_NAMING,
      version: "v",
      types: new Map([
        [
          "Person",
          { name: "Person", props: [], key: ["id"], names: ["nick", "full"] },
        ],
      ]),
    };
    expect(
      readable(two, "Person", { id: "p1", nick: "", full: "Ada" }, 1),
    ).toMatchObject({ name: "Ada", by: "names" });
    expect(readable(two, "Person", { id: "p1", nick: 42 }, 1)).toMatchObject({
      name: "42",
      by: "names",
    });
  });

  it("skips a names value with no letter or digit for the next names prop, then the key", () => {
    const placeholders: Naming = {
      ...NO_NAMING,
      version: "v",
      types: new Map([
        [
          "Company",
          {
            name: "Company",
            props: [],
            key: ["code"],
            names: ["short_name", "legal_name"],
          },
        ],
        ["Tag", { name: "Tag", props: [], key: [], names: [] }],
      ]),
    };
    const read = (props: Record<string, unknown>) =>
      readable(placeholders, "Company", props, 9);
    expect(
      read({ code: "AC-1", short_name: ".", legal_name: "Acme Ltd" }),
    ).toMatchObject({
      name: "Acme Ltd",
      by: "names",
    });
    expect(
      read({ code: "AC-1", short_name: "..", legal_name: " - " }),
    ).toMatchObject({
      name: "AC-1",
      by: "key",
    });
    expect(read({ code: "…", short_name: "." })).toMatchObject({
      name: "#9",
      by: "id",
    });
    // A name made of letters or digits anywhere keeps its punctuation.
    expect(read({ short_name: "St. Louis" }).name).toBe("St. Louis");
    expect(read({ short_name: "Ω." }).name).toBe("Ω.");
    // A type known by its name skips a placeholder stored name too.
    expect(readable(placeholders, "Tag", { name: ".." }, 3).name).toBe("#3");
  });

  it("falls back to the key props, joined", () => {
    expect(
      readable(contracts, "Customer", { customer_id: "cus_GLOBEX01" }, 4),
    ).toMatchObject({ name: "cus_GLOBEX01", by: "key" });
    expect(
      readable(shop, "OrderLine", { order_number: "ORD-1001", line_no: 2 }, 9),
    ).toMatchObject({ name: "ORD-1001 · 2", by: "key" });
    // A key part that is missing is left out rather than shown blank.
    expect(readable(shop, "OrderLine", { line_no: 2 }, 9)).toMatchObject({
      name: "2",
      by: "key",
    });
    // Definition v1 declares no names, but its Customer's name prop names it.
    expect(
      readable(
        v1,
        "Customer",
        { customer_id: "cus_GLOBEX01", name: "Globex Corporation" },
        4,
      ),
    ).toMatchObject({ name: "Globex Corporation", by: "prop", known: true });
    // With nothing better, an opaque key is still better than a short id.
    expect(
      readable(v1, "Customer", { customer_id: "cus_GLOBEX01" }, 4),
    ).toMatchObject({ name: "cus_GLOBEX01", by: "key", known: true });
  });

  it("falls back to the stored name, then a short id", () => {
    expect(
      readable(
        contracts,
        "Contract",
        { norm_name: "msa", name: "Master services agreement" },
        12,
      ),
    ).toMatchObject({ name: "Master services agreement", by: "name" });
    expect(readable(contracts, "Contract", { norm_name: "msa" }, 12)).toEqual({
      name: "#12",
      type: "Contract",
      known: true,
      by: "id",
    });
    expect(
      readable(contracts, "Invoice", { amount_due: 5, name: { x: 1 } }, 3),
    ).toMatchObject({ name: "#3", by: "id" });
    expect(shortId(0)).toBe("#0");
  });

  it("names a label the version doesn't know by its props", () => {
    expect(readable(contracts, "Account", { email: "a@x" }, 3)).toEqual({
      name: "a@x",
      type: "Account",
      known: false,
      by: "prop",
    });
    expect(
      readable(contracts, "Account", { account_id: "acct_9fQ2x81Zk" }, 3),
    ).toEqual({ name: "#3", type: "Account", known: false, by: "id" });
    expect(readable(contracts, "Account", { name: "Ada Lovelace" }, 3)).toEqual(
      {
        name: "Ada Lovelace",
        type: "Account",
        known: false,
        by: "prop",
      },
    );
    // No version at all: every label is unknown, named by its props.
    expect(
      readable(NO_NAMING, "Customer", { company_name: "Globex" }, 4),
    ).toMatchObject({ name: "Globex", known: false, by: "prop" });
    // The layout's own props, numbers and opaque values never name it.
    expect(
      readable(
        NO_NAMING,
        "Thing",
        {
          name__nn: "globex",
          foundry_load: "load_1",
          title: 7,
          label: "f00dfeed12345678",
        },
        5,
      ),
    ).toMatchObject({ name: "#5", by: "id" });
    // An opaque stored name is the last thing before the short id.
    expect(
      readable(NO_NAMING, "Thing", { name: "cus_GLOBEX01" }, 5),
    ).toMatchObject({ name: "cus_GLOBEX01", by: "name" });
  });

  // A version whose types declare no names, as an agent may draft them.
  const plain: Naming = {
    ...NO_NAMING,
    version: "v",
    types: new Map([
      [
        "Person",
        {
          name: "Person",
          props: [
            { name: "person_id", type: "string" },
            { name: "first_name", type: "string" },
            { name: "last_name", type: "string" },
            { name: "email", type: "string" },
            { name: "company_name", type: "string" },
            { name: "age", type: "integer" },
          ],
          key: ["person_id"],
          names: [],
        },
      ],
      [
        "Order",
        {
          name: "Order",
          props: [
            { name: "order_number", type: "string" },
            { name: "customer_name", type: "string" },
            { name: "file_name", type: "string" },
          ],
          key: ["order_number"],
          names: [],
        },
      ],
      [
        "Customer",
        {
          name: "Customer",
          props: [
            { name: "customer_id", type: "string" },
            { name: "customer_name", type: "string" },
          ],
          key: ["customer_id"],
          names: [],
        },
      ],
      ["Company", { name: "Company", props: [], key: [], names: [] }],
    ]),
  };

  it("names a type by its own name or title before its key", () => {
    expect(
      readable(
        plain,
        "Customer",
        { customer_id: "C-1001", customer_name: "Globex" },
        1,
      ),
    ).toMatchObject({ name: "Globex", by: "prop", known: true });
    expect(
      readable(
        plain,
        "Person",
        { person_id: "p_8a7f6e5d", first_name: "Ada", last_name: "Lovelace" },
        2,
      ),
    ).toMatchObject({ name: "Ada Lovelace", by: "prop" });
    // A first name alone doesn't make a name.
    expect(
      readable(plain, "Person", { person_id: "P-7", first_name: "Ada" }, 2),
    ).toMatchObject({ name: "P-7", by: "key" });
    // Only declared props: a stray title on a known type isn't read.
    expect(
      readable(plain, "Order", { order_number: "ORD-1", title: "Stray" }, 3),
    ).toMatchObject({ name: "ORD-1", by: "key" });
  });

  it("prefers a key people read to contact details and other names", () => {
    expect(
      readable(
        plain,
        "Person",
        { person_id: "P-7", email: "ada@acme.example" },
        2,
      ),
    ).toMatchObject({ name: "P-7", by: "key" });
    // An opaque key gives way to an email, then to another name.
    expect(
      readable(
        plain,
        "Person",
        {
          person_id: "8f14e45f-ceea-467a-9575-0f1e2ab0c3d4",
          email: "ada@acme.example",
          company_name: "Acme",
        },
        2,
      ),
    ).toMatchObject({ name: "ada@acme.example", by: "prop" });
    expect(
      readable(
        plain,
        "Order",
        { order_number: "40213", customer_name: "Globex", file_name: "po.pdf" },
        3,
      ),
    ).toMatchObject({ name: "po.pdf", by: "prop" });
  });

  it("reads a name prop's value unless it's a token", () => {
    const book: Naming = {
      ...NO_NAMING,
      version: "v",
      types: new Map([
        [
          "Book",
          {
            name: "Book",
            props: [
              { name: "isbn", type: "string" },
              { name: "title", type: "string" },
            ],
            key: ["isbn"],
            names: [],
          },
        ],
      ]),
    };
    expect(
      readable(book, "Book", { isbn: "9780451524935", title: "1984" }, 1),
    ).toMatchObject({ name: "1984", by: "prop" });
    expect(
      readable(
        book,
        "Book",
        { isbn: "9780451524935", title: "8f14e45fceea467a95750f1e2ab0c3d4" },
        1,
      ),
    ).toMatchObject({ name: "9780451524935", by: "key" });
  });

  it("names a type known by its name by its stored name first", () => {
    const meetings: Naming = {
      ...NO_NAMING,
      version: "v",
      types: new Map([
        [
          "Meeting",
          {
            name: "Meeting",
            props: [{ name: "title", type: "string" }],
            key: [],
            names: [],
          },
        ],
      ]),
    };
    expect(
      readable(
        meetings,
        "Meeting",
        { name: "Weekly sync (Acme)", title: "Weekly sync" },
        1,
      ),
    ).toMatchObject({ name: "Weekly sync (Acme)", by: "name" });
    // Without one, its title still beats a short id.
    expect(
      readable(meetings, "Meeting", { title: "Weekly sync" }, 1),
    ).toMatchObject({ name: "Weekly sync", by: "prop" });
  });

  it("never names a node by another type's name", () => {
    // An order's customer_name names the customer, not the order.
    expect(
      readable(
        plain,
        "Order",
        { order_number: "40213", customer_name: "Globex" },
        3,
      ),
    ).toMatchObject({ name: "40213", by: "key" });
    // Not even with nothing else: its stored name comes first.
    expect(
      readable(plain, "Order", { customer_name: "Globex", name: "PO 7" }, 3),
    ).toMatchObject({ name: "PO 7", by: "name" });
    expect(
      readable(plain, "Person", { person_id: "1", company_name: "Acme" }, 4),
    ).toMatchObject({ name: "1", by: "key" });
  });
});

describe("isInternal", () => {
  it("hides normalized names everywhere", () => {
    for (const naming of [contracts, NO_NAMING])
      for (const target of ["node", "edge"] as const)
        expect(isInternal(naming, target, "Anything", "company_name__nn")).toBe(
          true,
        );
  });

  it("hides an entity's identity and a fact's key on the version's own", () => {
    for (const key of ["entity_key", "norm_name", "ontology_version"]) {
      expect(isInternal(contracts, "node", "Customer", key)).toBe(true);
      // The team's own nodes keep every property.
      expect(isInternal(contracts, "node", "Account", key)).toBe(false);
    }
    expect(isInternal(contracts, "node", "Customer", "name")).toBe(false);
    expect(isInternal(contracts, "node", "Customer", "company_name")).toBe(
      false,
    );
    expect(isInternal(contracts, "edge", "billed_to", "fact_key")).toBe(true);
    expect(isInternal(contracts, "edge", "billed_to", "ontology_version")).toBe(
      true,
    );
    expect(isInternal(contracts, "edge", "billed_to", "confidence")).toBe(
      false,
    );
    expect(isInternal(contracts, "edge", "PLACED", "fact_key")).toBe(false);
    expect(isInternal(contracts, "node", "billed_to", "fact_key")).toBe(false);
  });

  it("hides Foundry's stamps on everything but Foundry's own labels", () => {
    const stamps = ["foundry_tx", "foundry_part", "foundry_later"];
    for (const naming of [contracts, NO_NAMING])
      for (const key of stamps) {
        // The version's types and links, and labels it doesn't know.
        for (const label of ["Customer", "Account"])
          expect(isInternal(naming, "node", label, key), key).toBe(true);
        for (const label of ["billed_to", "PLACED"])
          expect(isInternal(naming, "edge", label, key), key).toBe(true);
        // On Foundry's own they are its data: a FoundryTx is its
        // `foundry_tx`, a FoundryVersion's names the request that wrote it.
        expect(isInternal(naming, "node", "FoundryTx", key), key).toBe(false);
        expect(isInternal(naming, "node", "FoundryVersion", key), key).toBe(
          false,
        );
        expect(isInternal(naming, "edge", "FOUNDRY_ABOUT", key), key).toBe(
          false,
        );
      }
    // The load is said apart, Foundry's own labels included.
    for (const naming of [contracts, NO_NAMING]) {
      expect(isInternal(naming, "node", "Customer", "foundry_load")).toBe(true);
      expect(isInternal(naming, "edge", "billed_to", "foundry_load")).toBe(
        true,
      );
      expect(isInternal(naming, "node", "FoundryTx", "foundry_load")).toBe(
        true,
      );
    }
    // A label is Foundry's by its side's prefix, and a prop by its own.
    expect(isInternal(contracts, "edge", "FoundryTx", "foundry_tx")).toBe(true);
    for (const key of ["foundry", "Foundry_tx", "my_foundry_tx", "tx"])
      expect(isInternal(contracts, "node", "Customer", key), key).toBe(false);
  });
});

describe("displayProp", () => {
  it("is a keyed type's own name prop, when it declares no names", () => {
    const t = (key: string[], names: string[]) => ({
      name: "Customer",
      props: [
        { name: "customer_id", type: "string" },
        { name: "title", type: "integer" },
        { name: "customerName", type: "string" },
        { name: "email", type: "string" },
      ],
      key,
      names,
    });
    expect(displayProp(t(["customer_id"], []))).toBe("customerName");
    expect(displayProp(t(["customer_id"], ["email"]))).toBeUndefined();
    expect(displayProp(t([], []))).toBeUndefined();
    expect(
      displayProp({ name: "Invoice", props: [], key: ["id"], names: [] }),
    ).toBeUndefined();
  });
});

describe("opaque", () => {
  it("tells ids from codes people read", () => {
    for (const id of [
      "42",
      "8f14e45f-ceea-467a-9575-0f1e2ab0c3d4",
      "8f14e45fceea467a95750f1e2ab0c3d4",
      "cus_GLOBEX01",
      "cus_NffrFeUfNV2Hib",
      "U024BE7LH",
      "rec3kT9aBcDeFgHiJkLmN",
    ])
      expect(opaque(id), id).toBe(true);
    for (const code of [
      "ORD-1001",
      "SKU 12",
      "INV-2024-0001",
      "ada@acme.example",
      "Globex Corporation",
      "deadbeefdeadbeef",
      "acme_corp",
      "ABCDEFGH",
      "john_doe123",
      "jane_smith1990",
      "q3-2024-board-meeting",
      "INV12345",
    ])
      expect(opaque(code), code).toBe(false);
  });
});

describe("nameRank", () => {
  it("ranks own names, then ways to reach, then other names", () => {
    expect(nameRank(NO_NAMING, "Customer", "Display-Name")).toBe(0);
    expect(nameRank(NO_NAMING, "Customer", "customerName")).toBe(0);
    expect(nameRank(NO_NAMING, "OrderLine", "order_line_title")).toBe(0);
    expect(nameRank(NO_NAMING, "Person", "email_address")).toBe(1);
    expect(nameRank(NO_NAMING, "Person", "company_name")).toBe(2);
    for (const part of ["first_name", "surname", "norm_name", "age", "id"])
      expect(nameRank(NO_NAMING, "Person", part), part).toBeNull();
  });

  it("leaves out a prop named after another of the version's types", () => {
    expect(nameRank(contracts, "Invoice", "customer_name")).toBeNull();
    expect(nameRank(contracts, "Invoice", "customer_email")).toBeNull();
    expect(nameRank(contracts, "Customer", "customer_name")).toBe(0);
    // Its own name or title comes first, whatever the other types are.
    expect(nameRank(contracts, "Invoice", "name")).toBe(0);
    // By whole words: a type named like a prop, or the start of one, isn't
    // another's name.
    const near: Naming = {
      ...NO_NAMING,
      version: "v",
      types: new Map(
        ["Email", "User", "App", "Car", "Person"].map((n) => [
          n,
          { name: n, props: [], key: [], names: [] },
        ]),
      ),
    };
    expect(nameRank(near, "Person", "email")).toBe(1);
    expect(nameRank(near, "Person", "username")).toBe(1);
    expect(nameRank(near, "Person", "applicant_name")).toBe(2);
    expect(nameRank(near, "Person", "carrier_name")).toBe(2);
    expect(nameRank(near, "Person", "userName")).toBeNull();
    expect(nameRank(near, "Person", "email_address")).toBeNull();
    // Asked again, it answers the same (from its cache).
    expect(nameRank(contracts, "Invoice", "customer_name")).toBeNull();
  });
});

describe("namingKeys", () => {
  it("lists every key, names prop and prop that may name, once, without name", () => {
    expect(namingKeys(contracts)).toEqual([
      "company_name",
      "customer_id",
      "email",
      "invoice_id",
    ]);
    expect(namingKeys(shop)).toEqual([
      "code",
      "customer_number",
      "line_no",
      "order_number",
      "return_ref",
      "shipment_ref",
      "sku",
      "title",
      "tracking_no",
    ]);
    expect(namingKeys(NO_NAMING)).toEqual([]);
  });

  it("stays bounded", () => {
    const many: Naming = {
      ...NO_NAMING,
      version: "v",
      types: new Map(
        Array.from({ length: 300 }, (_, i) => [
          `T${i}`,
          { name: `T${i}`, props: [], key: [`k${i}`], names: ["name", "$id"] },
        ]),
      ),
    };
    const keys = namingKeys(many);
    expect(keys).toHaveLength(MAX_NAMING_KEYS);
    expect(keys).not.toContain("name");
    expect(keys).not.toContain("$id");
  });
});

describe("normalizeName", () => {
  it("folds names as the ontology agent does", () => {
    const cases: [string, string][] = [
      ["  Helio Biosciences, Inc. ", "helio biosciences inc"],
      ["Ｈｅｌｉｏ", "helio"],
      ["Dana  Ruiz", "dana ruiz"],
      ["O'Brien & Co.", "o brien & co"],
      ["...", ""],
      ["Node.js", "node.js"],
      ["v2.0", "v2.0"],
      ["U.S.", "u s"],
      [".NET", ".net"],
      ["İZMİR", "izmir"],
      // Letter by letter, as the agent lowercases: no final-sigma rule.
      ["ΟΔΥΣΣΕΥΣ", "οδυσσευσ"],
      ["Κως", "κωσ"],
      // A dot after a kept symbol separates: the agent's run counts only
      // letters and digits, and a symbol doesn't start a word.
      ["C#.NET", "c# net"],
      ["A&.B", "a& b"],
      ["x..NET", "x .net"],
      ["José", "josé".normalize("NFKC")],
    ];
    for (const [given, folded] of cases)
      expect(normalizeName(given), given).toBe(folded);
    for (const [a, b] of [
      ["J.K. Rowling", "J. K. Rowling"],
      ["J.P. Morgan", "J P Morgan"],
    ])
      expect(normalizeName(a)).toBe(normalizeName(b));
    for (const [a, b] of [
      ["C++", "C#"],
      ["C", "C++"],
      [".NET", "NET"],
      ["A&E", "A+E"],
    ])
      expect(normalizeName(a)).not.toBe(normalizeName(b));
  });

  it("is idempotent, and the mock's loads fold the same way", () => {
    for (const name of [
      "Helio Biosciences, Inc.",
      "C++",
      ".NET",
      "Alder & Finch LLP",
      "Globex Corporation",
      "J.K. Rowling",
      "ΟΔΥΣΣΕΥΣ",
      "C#.NET",
    ]) {
      expect(normalizeName(normalizeName(name))).toBe(normalizeName(name));
      expect(normName(name)).toBe(normalizeName(name));
    }
  });
});

describe("keyText", () => {
  it("reads a key's tagged values in words", () => {
    expect(keyText("sAA 100|d2026-03-14")).toBe("AA 100 · 2026-03-14");
    expect(keyText("i42|t2026-03-14T08:30:00Z")).toBe(
      "42 · 2026-03-14T08:30:00Z",
    );
    expect(keyText("i-7")).toBe("-7");
    // Escapes in a string: a separator, a backslash and a control character.
    expect(keyText("sa\\|b\\\\c\\u{1f}|sx")).toBe("a|b\\c\u001f · x");
  });

  it("is nothing for what no key encodes", () => {
    for (const bad of [
      "",
      "x1",
      "s",
      "sa|",
      "|sa",
      "sa\\q",
      "i4.2",
      "i007",
      "d2026-3-14",
      "t2026-03-14",
      "ord 0002",
    ])
      expect(keyText(bad), bad).toBe(undefined);
  });
});
