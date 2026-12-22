import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import type * as wfe from "@/shared/wfe";
import { inAppPath } from "@/web/areas/agent/model";
import * as M from "@/web/areas/workspace/audit-model";

// Settings › Security's audit log's rules (src/web/areas/workspace/audit-model.ts): the
// labels cover every action the backend records, with its area; the URL
// round-trips; the request says what the WFE reads; names, links and the
// export's CSV and JSONL.

const read = (path: string) =>
  JSON.parse(readFileSync(new URL(path, import.meta.url), "utf8"));
const contract = read("../../contract/audit-actions.json") as {
  key: string;
  area: string;
  label: string;
}[];

const names: M.AuditNames = {
  people: new Map([
    ["u_ada", { name: "Ada Lovelace", email: "ada@example.com" }],
    ["u_alan", { name: "", email: "alan@example.com" }],
  ]),
  keys: new Map([["sc_ci", "CI bot"]]),
  automations: new Map([["au_digest", "Weekly digest"]]),
};

const event = (e: Partial<wfe.FoundryAuditEvent>): wfe.FoundryAuditEvent => ({
  id: "01JEVENT000000000000000000",
  ...e,
});

describe("labels", () => {
  it("name every action the backend records, in its order and area, with the words search matches", () => {
    expect(
      M.ACTIONS.map((a) => ({
        key: M.auditKey("action", a),
        area: M.auditKey("area", M.ACTION_LABELS[a].area),
        label: M.ACTION_LABELS[a].label,
      })),
    ).toEqual(contract);
  });

  it("give every value of every set words", () => {
    for (const labels of [
      M.ACTION_LABELS,
      M.AREA_LABELS,
      M.SOURCE_LABELS,
      M.RESOURCE_LABELS,
      M.ACTOR_KIND_LABELS,
      M.WORKER_LABELS,
    ])
      for (const value of Object.values(labels))
        expect(typeof value === "string" ? value : value.label).not.toMatch(
          /^\s*$/,
        );
  });

  it("list the sets without UNSPECIFIED", () => {
    for (const set of [M.ACTIONS, M.AREAS, M.SOURCES, M.RESOURCE_TYPES])
      expect(set.some((v) => v.endsWith("_UNSPECIFIED"))).toBe(false);
    expect(M.AREAS).toHaveLength(15);
    expect(M.WORKERS).toContain("scheduler");
  });

  it("read a key, unknown for none or UNSPECIFIED", () => {
    expect(
      M.auditKey("resource", "FOUNDRY_AUDIT_RESOURCE_TYPE_EVENT_SOURCE_TOKEN"),
    ).toBe("event_source_token");
    expect(M.auditKey("area", "FOUNDRY_AUDIT_AREA_UNSPECIFIED")).toBe(
      "unknown",
    );
    expect(M.auditKey("source", undefined)).toBe("unknown");
    expect(M.auditKey("kind", "SOMETHING_ELSE")).toBe("unknown");
  });
});

describe("filters in the URL", () => {
  const full: M.AuditFilters = {
    q: "stripe",
    area: "FOUNDRY_AUDIT_AREA_CONNECTORS",
    action: "FOUNDRY_AUDIT_ACTION_CONNECTOR_CREATED",
    actor: { kind: "FOUNDRY_AUDIT_ACTOR_KIND_USER", id: "u:ada" },
    source: "FOUNDRY_AUDIT_SOURCE_MCP",
    resource: { type: "FOUNDRY_AUDIT_RESOURCE_TYPE_CONNECTOR", id: "c_1" },
    from: "2026-11-01",
    to: "2026-11-30",
  };

  it("round-trip", () => {
    const params = M.writeFilters(full);
    expect(params.toString()).toBe(
      "q=stripe&area=connectors&action=connector_created&actor=user%3Au%3Aada&source=mcp&resource=connector%3Ac_1&from=2026-11-01&to=2026-11-30",
    );
    expect(M.readFilters(params)).toEqual(full);
    expect(M.readFilters(M.writeFilters(M.NO_FILTERS))).toEqual(M.NO_FILTERS);
    const typeOnly = {
      q: "",
      resource: { type: "FOUNDRY_AUDIT_RESOURCE_TYPE_LOAD" },
    } as const;
    expect(M.readFilters(M.writeFilters(typeOnly))).toEqual(typeOnly);
  });

  it("leave out what they don't name", () => {
    expect(
      M.readFilters(
        new URLSearchParams(
          "area=nowhere&action=unspecified&actor=user&source=SLACK&resource=hasOwnProperty&from=2026-02-30&to=tomorrow",
        ),
      ),
    ).toEqual(M.NO_FILTERS);
    expect(
      M.readFilters(new URLSearchParams("actor=robot:1&resource=:x")),
    ).toEqual(M.NO_FILTERS);
    expect(M.readFilters(new URLSearchParams("actor=user:"))).toEqual(
      M.NO_FILTERS,
    );
    expect(
      M.readFilters(new URLSearchParams("q=" + "x".repeat(150))).q,
    ).toHaveLength(M.MAX_QUERY);
    // Cut by characters, never inside one.
    const fire = M.readFilters(new URLSearchParams("q=" + "🔥".repeat(150))).q;
    expect([...fire]).toHaveLength(M.MAX_QUERY);
    expect(fire).toBe("🔥".repeat(M.MAX_QUERY));
  });

  it("clip text by characters", () => {
    expect(M.clipQuery("x".repeat(150))).toBe("x".repeat(M.MAX_QUERY));
    expect(M.clipQuery("a" + "🔥".repeat(120))).toBe(
      "a" + "🔥".repeat(M.MAX_QUERY - 1),
    );
    expect(M.clipQuery("short")).toBe("short");
  });

  it("say whether any is set", () => {
    expect(M.filtering(M.NO_FILTERS)).toBe(false);
    expect(M.filtering({ q: "  " })).toBe(false);
    expect(M.filtering({ q: "a" })).toBe(true);
    expect(M.filtering({ q: "", to: "2026-01-01" })).toBe(true);
  });

  it("set one parameter from a select, a type dropping its resource", () => {
    expect(M.withParam(full, "resource", "load").resource).toEqual({
      type: "FOUNDRY_AUDIT_RESOURCE_TYPE_LOAD",
    });
    expect(M.withParam(full, "actor", "").actor).toBeUndefined();
    expect(M.withParam(M.NO_FILTERS, "source", "worker")).toEqual({
      q: "",
      source: "FOUNDRY_AUDIT_SOURCE_WORKER",
    });
  });

  it("keep an action only in its area", () => {
    expect(M.withArea(full, "FOUNDRY_AUDIT_AREA_CONNECTORS").action).toBe(
      full.action,
    );
    const other = M.withArea(full, "FOUNDRY_AUDIT_AREA_SLACK");
    expect(other.area).toBe("FOUNDRY_AUDIT_AREA_SLACK");
    expect(other.action).toBeUndefined();
    const none = M.withArea(full, undefined);
    expect("area" in none).toBe(false);
    expect(none.action).toBe(full.action);
  });
});

describe("the request", () => {
  it("sends every filter, the days as local midnights", () => {
    const q = M.listQuery(
      {
        q: "  stripe ",
        area: "FOUNDRY_AUDIT_AREA_CONNECTORS",
        action: "FOUNDRY_AUDIT_ACTION_CONNECTOR_CREATED",
        actor: { kind: "FOUNDRY_AUDIT_ACTOR_KIND_SYSTEM", id: "scheduler" },
        source: "FOUNDRY_AUDIT_SOURCE_WORKER",
        resource: { type: "FOUNDRY_AUDIT_RESOURCE_TYPE_CONNECTOR", id: "c_1" },
        from: "2026-11-01",
        to: "2026-11-30",
      },
      ["u_ada"],
    );
    expect(q).toEqual({
      actorKind: "FOUNDRY_AUDIT_ACTOR_KIND_SYSTEM",
      actorId: "scheduler",
      source: "FOUNDRY_AUDIT_SOURCE_WORKER",
      area: "FOUNDRY_AUDIT_AREA_CONNECTORS",
      action: "FOUNDRY_AUDIT_ACTION_CONNECTOR_CREATED",
      resourceType: "FOUNDRY_AUDIT_RESOURCE_TYPE_CONNECTOR",
      resourceId: "c_1",
      startTime: new Date(2026, 10, 1).toISOString(),
      endTime: new Date(2026, 11, 1).toISOString(),
      query: "stripe",
      queryActorIds: ["u_ada"],
    });
  });

  it("reads days the wrong way round the other way", () => {
    const q = M.listQuery({ q: "", from: "2026-12-10", to: "2026-12-01" }, []);
    expect(q.startTime).toBe(new Date(2026, 11, 1).toISOString());
    expect(q.endTime).toBe(new Date(2026, 11, 11).toISOString());
  });

  it("sends text from two characters, with at most 50 actors", () => {
    expect(M.listQuery({ q: "a" }, ["u_1"])).toEqual({});
    const many = Array.from({ length: 60 }, (_, i) => "u_" + i);
    expect(M.listQuery({ q: "ab" }, many).queryActorIds).toHaveLength(50);
    expect(M.listQuery({ q: "ab" }, [])).toEqual({ query: "ab" });
    // Characters as the WFE counts them: one emoji is one, not two.
    expect(M.listQuery({ q: "🔥" }, [])).toEqual({});
    expect(M.listQuery({ q: "🔥🔥" }, [])).toEqual({ query: "🔥🔥" });
    expect(
      M.listQuery(
        { q: "", resource: { type: "FOUNDRY_AUDIT_RESOURCE_TYPE_LOAD" } },
        [],
      ),
    ).toEqual({
      resourceType: "FOUNDRY_AUDIT_RESOURCE_TYPE_LOAD",
    });
  });

  it("writes its query string, lists repeated", () => {
    expect(
      M.auditSearch({
        pageSize: 50,
        pageToken: undefined,
        query: "",
        area: "FOUNDRY_AUDIT_AREA_SLACK",
        queryActorIds: ["a", "b"],
      }),
    ).toBe(
      "pageSize=50&area=FOUNDRY_AUDIT_AREA_SLACK&queryActorIds=a&queryActorIds=b",
    );
  });
});

describe("actors", () => {
  const actor = (a: wfe.FoundryAuditActor) => M.actorDisplay(a, names);

  it("name members, saying how a change reached Foundry", () => {
    expect(
      actor({
        kind: "FOUNDRY_AUDIT_ACTOR_KIND_USER",
        id: "u_ada",
        source: "FOUNDRY_AUDIT_SOURCE_APP",
      }),
    ).toEqual({ name: "Ada Lovelace" });
    expect(
      actor({
        kind: "FOUNDRY_AUDIT_ACTOR_KIND_USER",
        id: "u_alan",
        source: "FOUNDRY_AUDIT_SOURCE_SLACK",
      }),
    ).toEqual({ name: "alan@example.com", detail: "via Slack" });
    expect(
      actor({
        kind: "FOUNDRY_AUDIT_ACTOR_KIND_USER",
        id: "user_01HFORMER00000",
        source: "FOUNDRY_AUDIT_SOURCE_MCP",
      }),
    ).toEqual({ name: "Former member (user_01H…)", detail: "via MCP" });
  });

  it("name keys, automations and workers", () => {
    expect(
      actor({
        kind: "FOUNDRY_AUDIT_ACTOR_KIND_AGENT_KEY",
        id: "sc_ci",
        source: "FOUNDRY_AUDIT_SOURCE_API",
      }),
    ).toEqual({ name: "CI bot", detail: "Agent key via API" });
    expect(
      actor({ kind: "FOUNDRY_AUDIT_ACTOR_KIND_AGENT_KEY", id: "sc_gone" }),
    ).toEqual({
      name: "Deleted agent key (sc_gone)",
      detail: "Agent key",
    });
    expect(
      actor({
        kind: "FOUNDRY_AUDIT_ACTOR_KIND_AUTOMATION",
        id: "au_digest",
        onBehalfOfUserId: "u_ada",
        automationRunId: "run_1",
      }),
    ).toEqual({
      name: "Weekly digest",
      detail: "Foundry agent for Ada Lovelace",
    });
    expect(
      actor({ kind: "FOUNDRY_AUDIT_ACTOR_KIND_AUTOMATION", id: "au_x" }),
    ).toEqual({
      name: "Deleted Foundry agent (au_x)",
      detail: "Foundry agent",
    });
    expect(
      actor({ kind: "FOUNDRY_AUDIT_ACTOR_KIND_SYSTEM", id: "scheduler" }),
    ).toEqual({
      name: "System · Scheduler",
    });
    expect(
      actor({
        kind: "FOUNDRY_AUDIT_ACTOR_KIND_SYSTEM",
        id: "reaper",
        onBehalfOfUserId: "u_ada",
      }),
    ).toEqual({ name: "System · reaper", detail: "For Ada Lovelace" });
    expect(
      actor({ kind: "FOUNDRY_AUDIT_ACTOR_KIND_UNSPECIFIED", id: "x" }),
    ).toEqual({
      name: "Unknown actor (x)",
    });
    expect(M.actorDisplay(undefined, names)).toEqual({ name: "Unknown actor" });
  });

  it("match text to the actors' names and emails", () => {
    const ids = (text: string, n = names) => M.queryActorIds(text, n).ids;
    expect(M.queryActorIds("a", names)).toEqual({ ids: [], more: false });
    // One emoji is one character, as the WFE counts: still too short.
    expect(ids("🔥")).toEqual([]);
    expect(ids("ADA")).toEqual(["u_ada"]);
    expect(ids("example.com")).toEqual(["u_ada", "u_alan"]);
    expect(ids(" bot ")).toEqual(["sc_ci"]);
    expect(ids("digest")).toEqual(["au_digest"]);
    // System workers, by the words the grid shows them with.
    expect(ids("Founder helpers")).toEqual(["agent_hosts"]);
    expect(ids("system · sch")).toEqual(["scheduler"]);
    const crowd: M.AuditNames = {
      ...M.NO_NAMES,
      people: new Map(
        Array.from({ length: 70 }, (_, i) => [`u_${i}`, { name: `Sam ${i}` }]),
      ),
    };
    const sams = M.queryActorIds("sam", crowd);
    expect(sams.ids).toHaveLength(M.MAX_QUERY_ACTORS);
    expect(sams.more).toBe(true);
    // Workers come first, so a crowd of people can't push them out.
    const helpers: M.AuditNames = {
      ...M.NO_NAMES,
      people: new Map(
        Array.from({ length: 60 }, (_, i) => [
          `u_${i}`,
          { name: `Founder helpers fan ${i}` },
        ]),
      ),
    };
    const crowded = M.queryActorIds("founder helpers", helpers);
    expect(crowded.ids[0]).toBe("agent_hosts");
    expect(crowded).toMatchObject({ more: true });
    expect(M.queryActorIds("sam 1", crowd).more).toBe(false);
  });

  it("offer every actor, and the one chosen though the page doesn't know it", () => {
    const options = M.actorOptions(names);
    expect(options[0]).toEqual({ value: "", label: "Anyone" });
    expect(options.map((o) => o.value)).toEqual([
      "",
      "user:u_ada",
      "user:u_alan",
      "agent_key:sc_ci",
      "automation:au_digest",
      ...M.WORKERS.map((w) => "system:" + w),
    ]);
    expect(options[2]!.label).toBe("alan@example.com");
    const former = M.actorOptions(names, {
      kind: "FOUNDRY_AUDIT_ACTOR_KIND_USER",
      id: "u_gone",
    });
    expect(former[1]).toEqual({
      value: "user:u_gone",
      label: "Former member (u_gone)",
      hint: "Member",
    });
    expect(
      M.actorOptions(names, {
        kind: "FOUNDRY_AUDIT_ACTOR_KIND_USER",
        id: "u_ada",
      }),
    ).toEqual(options);
  });
});

describe("nameless", () => {
  it("falls back to ids", () => {
    const bare: M.AuditNames = {
      ...M.NO_NAMES,
      people: new Map([["u_x", { name: "" }]]),
    };
    expect(M.actorOptions(bare)[1]!.label).toBe("u_x");
    expect(M.toCsv([event({ id: "01JC" })], bare).split("\r\n")[1]).toBe(
      ",01JC,unknown,Unknown action,unknown,unknown,,Unknown actor,unknown,,,unknown,,,,,,,",
    );
  });
});

describe("actions", () => {
  it("offer an area's, or every one by area", () => {
    const slack = M.actionOptions("FOUNDRY_AUDIT_AREA_SLACK");
    expect(slack[0]).toEqual({ value: "", label: "Any action" });
    expect(
      slack
        .slice(1)
        .every((o) => o.value.includes("slack") || o.value.startsWith("relay")),
    ).toBe(true);
    expect(slack[1]!.hint).toBeUndefined();
    const all = M.actionOptions();
    expect(all).toHaveLength(M.ACTIONS.length + 1);
    expect(all[1]!.hint).toBe("Workspace");
    expect(all.at(-1)!.hint).toBe("Audit log");
  });
});

describe("an event", () => {
  const at = (
    type: wfe.FoundryAuditResourceType,
    more: Partial<wfe.FoundryAuditEvent> = {},
    resource: Partial<wfe.FoundryAuditResource> = {},
  ) =>
    M.resourcePath(
      event({
        action: "FOUNDRY_AUDIT_ACTION_CONNECTOR_UPDATED",
        resource: { type, id: "r_1", ...resource },
        ...more,
      }),
    );

  it("links its resource where it has a page", () => {
    expect(at("FOUNDRY_AUDIT_RESOURCE_TYPE_CONNECTOR")).toBe(
      "/data/connections/r_1",
    );
    expect(at("FOUNDRY_AUDIT_RESOURCE_TYPE_DOCUMENT")).toBe(
      "/data/documents/r_1",
    );
    expect(at("FOUNDRY_AUDIT_RESOURCE_TYPE_ONTOLOGY")).toBe("/ontology/r_1");
    expect(at("FOUNDRY_AUDIT_RESOURCE_TYPE_DASHBOARD")).toBe("/dashboards/r_1");
    expect(at("FOUNDRY_AUDIT_RESOURCE_TYPE_AUTOMATION")).toBe("/agents/r_1");
    const o = { ontologyId: "o_1" };
    expect(at("FOUNDRY_AUDIT_RESOURCE_TYPE_ONTOLOGY_VERSION", {}, o)).toBe(
      "/ontology/o_1/versions/r_1",
    );
    expect(at("FOUNDRY_AUDIT_RESOURCE_TYPE_ONTOLOGY_GENERATION", {}, o)).toBe(
      "/ontology/o_1/generations/r_1",
    );
    expect(at("FOUNDRY_AUDIT_RESOURCE_TYPE_LOAD", {}, o)).toBe(
      "/ontology/o_1/loads/r_1",
    );
    expect(at("FOUNDRY_AUDIT_RESOURCE_TYPE_WORKFLOW", {}, o)).toBe(
      "/ontology/o_1/usage/r_1",
    );
    expect(
      at(
        "FOUNDRY_AUDIT_RESOURCE_TYPE_WORKFLOW_RUN",
        { fields: { workflow_id: "w_1" } },
        o,
      ),
    ).toBe("/ontology/o_1/usage/w_1/runs/r_1");
  });

  it("links none without its page, its ontology or after a delete", () => {
    for (const type of [
      "FOUNDRY_AUDIT_RESOURCE_TYPE_ONTOLOGY_VERSION",
      "FOUNDRY_AUDIT_RESOURCE_TYPE_ONTOLOGY_GENERATION",
      "FOUNDRY_AUDIT_RESOURCE_TYPE_LOAD",
      "FOUNDRY_AUDIT_RESOURCE_TYPE_WORKFLOW",
      "FOUNDRY_AUDIT_RESOURCE_TYPE_WORKFLOW_RUN",
      "FOUNDRY_AUDIT_RESOURCE_TYPE_TEAM",
      "FOUNDRY_AUDIT_RESOURCE_TYPE_WORKSPACE",
    ] as const)
      expect(at(type)).toBeUndefined();
    expect(
      at("FOUNDRY_AUDIT_RESOURCE_TYPE_WORKFLOW_RUN", {}, { ontologyId: "o_1" }),
    ).toBeUndefined();
    expect(
      at("FOUNDRY_AUDIT_RESOURCE_TYPE_CONNECTOR", {
        action: "FOUNDRY_AUDIT_ACTION_CONNECTOR_DELETED",
      }),
    ).toBeUndefined();
    expect(M.resourcePath(event({}))).toBeUndefined();
  });

  it("links an automation's run", () => {
    expect(
      M.runPath({
        kind: "FOUNDRY_AUDIT_ACTOR_KIND_AUTOMATION",
        id: "au_1",
        automationRunId: "run_1",
      }),
    ).toBe("/agents/au_1/runs/run_1");
    expect(
      M.runPath({
        kind: "FOUNDRY_AUDIT_ACTOR_KIND_USER",
        id: "u",
        automationRunId: "run_1",
      }),
    ).toBeUndefined();
    expect(M.runPath(undefined)).toBeUndefined();
  });

  it("says its action, resource and changed fields in words", () => {
    expect(
      M.actionLabel(event({ action: "FOUNDRY_AUDIT_ACTION_TEAM_CREATED" })),
    ).toBe("Created a team");
    expect(M.actionLabel(event({}))).toBe("Unknown action");
    expect(
      M.resourceName(
        event({ resource: { name: "Stripe", id: "c_1" } }),
        "ws_1",
      ),
    ).toBe("Stripe");
    expect(M.resourceName(event({ resource: { id: "ws_1" } }), "ws_1")).toBe(
      "This workspace",
    );
    expect(
      M.resourceName(event({ resource: { id: "c_0123456789ab" } }), "ws_1"),
    ).toBe("c_012345…");
    expect(M.resourceName(event({}), "ws_1")).toBe("");
    expect(M.changedText(["name", "config", "sync_every_seconds"])).toBe(
      "Changed: name, settings, sync every seconds; values aren’t kept",
    );
    expect(M.changedText([])).toBe("");
    expect(M.changedText(undefined)).toBe("");
    expect(M.fieldLabel("document.set_id")).toBe("document set id");
    expect(M.workerLabel("graph")).toBe("Graph");
  });
});

describe("export", () => {
  const events = [
    event({
      id: "01JA",
      time: "2026-12-01T10:00:00Z",
      action: "FOUNDRY_AUDIT_ACTION_CONNECTOR_CREATED",
      area: "FOUNDRY_AUDIT_AREA_CONNECTORS",
      actor: {
        kind: "FOUNDRY_AUDIT_ACTOR_KIND_USER",
        id: "u_ada",
        source: "FOUNDRY_AUDIT_SOURCE_APP",
      },
      resource: {
        type: "FOUNDRY_AUDIT_RESOURCE_TYPE_CONNECTOR",
        id: "c_1",
        name: '=HYPERLINK("x")',
      },
      fields: { "config.kind": "postgres" },
    }),
    event({
      id: "01JB",
      action: "FOUNDRY_AUDIT_ACTION_CONNECTOR_SYNCS_SCHEDULED",
      actor: {
        kind: "FOUNDRY_AUDIT_ACTOR_KIND_SYSTEM",
        id: "scheduler",
        source: "FOUNDRY_AUDIT_SOURCE_WORKER",
      },
      changed: ["name", "config"],
      count: 2,
      ids: ["c_1", "c_2"],
    }),
  ];

  it("guards formulas and quotes CSV cells", () => {
    expect(M.csvCell("plain")).toBe("plain");
    for (const lead of ["=", "+", "-", "@", "\t", "\r"])
      expect(
        M.csvCell(lead + "1").startsWith(lead === "\r" ? "\"'" : "'"),
      ).toBe(true);
    expect(M.csvCell('say "hi", then')).toBe('"say ""hi"", then"');
    expect(M.csvCell("two\nlines")).toBe('"two\nlines"');
  });

  it("writes CSV with a header and names", () => {
    const csv = M.toCsv(events, names);
    const lines = csv.split("\r\n");
    expect(lines).toHaveLength(4);
    expect(lines[3]).toBe("");
    expect(lines[0]).toMatch(
      /^time,id,action,action_label,area,actor_kind,actor_id,actor_name,/,
    );
    expect(lines[1]).toBe(
      '2026-12-01T10:00:00Z,01JA,connector_created,Created a connection,connectors,user,u_ada,Ada Lovelace,app,,,connector,c_1,"\'=HYPERLINK(""x"")",,"{""config.kind"":""postgres""}",,,',
    );
    expect(lines[2]).toBe(
      ",01JB,connector_syncs_scheduled,Scheduled syncs,unknown,system,scheduler,System · Scheduler,worker,,,unknown,,,,,name;config,2,c_1;c_2",
    );
    expect(M.toCsv([], names)).toBe(lines[0] + "\r\n");
  });

  it("writes JSON Lines as the API gave each event", () => {
    const jsonl = M.toJsonl(events);
    expect(
      jsonl
        .split("\n")
        .filter(Boolean)
        .map((l) => JSON.parse(l)),
    ).toEqual(events);
    expect(jsonl.endsWith("\n")).toBe(true);
    expect(M.toJsonl([])).toBe("");
  });

  it("names its file by the workspace and days", () => {
    expect(M.exportFileName("acme", { q: "" }, "jsonl", "2026-12-14")).toBe(
      "audit-acme-start-2026-12-14.jsonl",
    );
    expect(
      M.exportFileName(
        "Acme Corp",
        { q: "", from: "2026-12-10", to: "2026-12-01" },
        "csv",
        "2026-12-14",
      ),
    ).toBe("audit-acme-corp-2026-12-01-2026-12-10.csv");
    expect(M.exportFileName("", { q: "" }, "csv", "2026-12-14")).toBe(
      "audit-workspace-start-2026-12-14.csv",
    );
  });
});

describe("Founder's links", () => {
  it("open the audit log", () => {
    expect(inAppPath(new URL("https://f.example/settings/security"))).toBe(
      "/settings/security",
    );
  });
});
