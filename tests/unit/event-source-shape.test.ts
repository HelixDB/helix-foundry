import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import {
  MAX_FIELDS,
  declaredFields,
  guessId,
  idChoices,
  readExample,
  readJsonSchema,
  schemaText,
  sendSnippet,
  type Shape,
  type ShapeResult,
} from "@/web/areas/data/event-source-shape";
import * as rules from "../../mock/event-pieces";
import { noPosixSh, posixSh, posixShellEnv } from "./posix-sh";

// What an API source's setup reads from an example record or a JSON schema,
// and the code it writes to send such records: the code is run here, against
// a stand-in for curl and for fetch, and what it sends is held to the
// backend's own rules (mock/event-pieces.ts).

const shapeOf = (r: ShapeResult): Shape => {
  if (!r.ok) throw new Error(r.problem);
  return r.shape;
};
const problemOf = (r: ShapeResult) => (r.ok ? undefined : r.problem);
const types = (r: ShapeResult) =>
  Object.fromEntries(shapeOf(r).fields.map((f) => [f.name, f.type]));
const schema = (properties: object, more: object = {}) =>
  JSON.stringify({ type: "object", properties, ...more });

describe("readExample", () => {
  it("follows its @example", () => {
    expect(readExample('{"incident_id": "inc-1", "severity": 2}')).toEqual({
      ok: true,
      shape: {
        fields: [
          { name: "incident_id", type: "string" },
          { name: "severity", type: "number" },
        ],
        example: { incident_id: "inc-1", severity: 2 },
      },
    });
    expect(problemOf(readExample("[1]"))).toBe("Use one JSON object: { … }.");
  });

  it("reads each JSON type, in the order written, and the first of a list", () => {
    const record = {
      z: "a",
      n: 1.5,
      b: false,
      o: { deep: 1 },
      a: [],
      nothing: null,
    };
    for (const text of [record, [record, { other: 1 }]]) {
      const read = readExample(JSON.stringify(text));
      expect(types(read)).toEqual({
        z: "string",
        n: "number",
        b: "boolean",
        o: "object",
        a: "array",
        nothing: "null",
      });
      expect(shapeOf(read).fields.map((f) => f.name)).toEqual(
        Object.keys(record),
      );
    }
  });

  it.each([
    ["half-typed JSON", '{"a": ', "That isn’t valid JSON yet."],
    ["text", '"a"', "Use one JSON object: { … }."],
    ["null", "null", "Use one JSON object: { … }."],
    ["an empty list", "[]", "Use one JSON object: { … }."],
    ["no fields", "{}", "Add at least one field."],
    ["an id that is no text or number", '{"id": {}}', "id must be text"],
    ["an id with a space", '{"id": "a b"}', "no spaces"],
    ["an empty id", '{"id": null}', "id must be text"],
    ["an id too long", `{"id": "${"a".repeat(129)}"}`, "at most 128"],
    ["a time as a number", '{"occurred_at": 17}', "send it as text"],
    ["a day alone", '{"occurred_at": "2026-10-23"}', "2026-10-23T09:30:00Z"],
    ["no real time", '{"occurred_at": "2026-19-23T09:30:00Z"}', "send it"],
    // JSON.parse reads another number than the one written.
    ["a rounded number", '{"n": 9007199254740993}', "as text"],
    ["one deep in a value", '{"a": [{"n": 12345678901234567890}]}', "as text"],
    ["one past any number", '{"n": 1e999}', "as text"],
    ["the receipt", '{"received_at": "x"}', "leave it out"],
    ["a backtick in a name", '{"a`b": 1}', "backtick"],
    ["an empty name", '{"": 1}', "1 to 64 bytes"],
    [
      "too many fields",
      JSON.stringify(
        Object.fromEntries(
          Array.from({ length: MAX_FIELDS + 1 }, (_, i) => [`f${i}`, i]),
        ),
      ),
      "at most 200 fields; this one has 201",
    ],
  ])("refuses %s", (_, text, why) => {
    expect(problemOf(readExample(text))).toContain(why);
  });

  it("takes a record's id and time as the door does", () => {
    for (const text of [
      '{"id": 7, "a": 1}',
      '{"id": "a/b:c", "occurred_at": null}',
      '{"occurred_at": "2026-10-23T09:30:00.123+02:00", "n": 9007199254740991}',
    ])
      expect(readExample(text).ok).toBe(true);
  });
});

describe("readJsonSchema", () => {
  it("follows its @example", () => {
    expect(
      readJsonSchema(
        '{"properties": {"severity": {"type": ["integer", "null"]}}}',
      ),
    ).toEqual({
      ok: true,
      shape: { fields: [{ name: "severity", type: "number" }] },
    });
  });

  it("reads each way a schema says a type, and leaves the rest to the first send", () => {
    expect(
      types(
        readJsonSchema(
          schema(
            {
              text: { type: "string", format: "date-time" },
              whole: { type: "integer" },
              maybe: { anyOf: [{ type: "boolean" }, { type: "null" }] },
              one: { oneOf: [{ $ref: "#/$defs/Line" }] },
              status: { enum: ["open", "closed", null] },
              version: { const: 2 },
              lines: { items: { $ref: "#/$defs/Line" } },
              escaped: { $ref: "#/$defs/a~1b~0c" },
              mixed: { type: ["string", "number"] },
              either: { anyOf: [{ type: "string" }, {}] },
              anything: true,
              unknown: { type: "date" },
              missing: { $ref: "#/$defs/Gone" },
              elsewhere: { $ref: "https://example.com/line.json" },
              only: { type: "null" },
            },
            {
              $defs: {
                Line: { properties: { sku: {} } },
                "a/b~c": { type: "array" },
              },
            },
          ),
        ),
      ),
    ).toEqual({
      text: "string",
      whole: "number",
      maybe: "boolean",
      one: "object",
      status: "string",
      version: "number",
      lines: "array",
      escaped: "array",
      mixed: "null",
      either: "null",
      anything: "null",
      unknown: "null",
      missing: "null",
      elsewhere: "null",
      only: "null",
    });
  });

  it("reads one record's schema wherever it is: a reference, or a list's items", () => {
    const Order = { properties: { sku: { type: "string" } } };
    for (const text of [
      { $ref: "#/$defs/Order", $defs: { Order } },
      { type: "array", items: { $ref: "#/$defs/Order" }, $defs: { Order } },
      { type: "array", items: Order },
    ])
      expect(types(readJsonSchema(JSON.stringify(text)))).toEqual({
        sku: "string",
      });
  });

  it("ends on references that loop", () => {
    expect(
      types(
        readJsonSchema(
          schema(
            { a: { $ref: "#/$defs/A" }, self: { anyOf: [{ $ref: "#" }] } },
            { $defs: { A: { $ref: "#/$defs/B" }, B: { $ref: "#/$defs/A" } } },
          ),
        ),
      ),
    ).toEqual({ a: "null", self: "object" });
    expect(
      types(
        readJsonSchema(
          schema(
            { a: { $ref: "#/$defs/A" } },
            { $defs: { A: { anyOf: [{ $ref: "#/$defs/A" }] } } },
          ),
        ),
      ),
    ).toEqual({ a: "null" });
  });

  it.each([
    ["half-typed JSON", "{", "That isn’t valid JSON yet."],
    ["a list", "[]", "Use one JSON object: { … }."],
    ["an example record", '{"title": "a"}', "needs “properties”"],
    ["a schema of text", '{"type": "string"}', "needs “properties”"],
    ["no properties", schema({}), "Add at least one field."],
    ["a column", schema({ received_at: {} }), "leave it out"],
    [
      "a time that is no text",
      schema({ occurred_at: { type: "integer" } }),
      "as text",
    ],
  ])("refuses %s", (_, text, why) => {
    expect(problemOf(readJsonSchema(text))).toContain(why);
  });

  it("reads back what schemaText writes", () => {
    const fields = [
      { name: "title", type: "string" },
      { name: "tags", type: "array" },
      { name: "note", type: "null" },
      { name: "untyped" },
    ];
    expect(JSON.parse(schemaText([{ name: "title", type: "string" }]))).toEqual(
      {
        type: "object",
        properties: { title: { type: "string" } },
      },
    );
    expect(types(readJsonSchema(schemaText(fields)))).toEqual({
      title: "string",
      tags: "array",
      note: "null",
      untyped: "null",
    });
  });
});

describe("the unique id", () => {
  const of = (record: object) => shapeOf(readExample(JSON.stringify(record)));

  it("is a field named as one, else the first that could be", () => {
    expect(guessId(of({ title: "a", incident_id: "b" }))).toBe("incident_id");
    expect(guessId(of({ paid: true, orderId: 1 }))).toBe("orderId");
    expect(guessId(of({ name: "a", uuid: "b" }))).toBe("uuid");
    // Not every word that ends so is one.
    expect(guessId(of({ name: "a", paid: "yes" }))).toBe("name");
    expect(guessId(of({ paid: true, occurred_at: null }))).toBeUndefined();
  });

  it("is id alone when the record has one", () => {
    const shape = of({ order_id: "a", id: 7, sku: "b" });
    expect(idChoices(shape)).toEqual(["id"]);
    expect(guessId(shape)).toBe("id");
  });

  it("is text or a number, never the time", () => {
    expect(
      idChoices(
        of({ sku: "a", n: 1, paid: true, tags: [], occurred_at: null }),
      ),
    ).toEqual(["sku", "n"]);
  });

  it("is a field whose example is one the door takes", () => {
    const shape = of({ record_id: "", title: "Checkout spike", sku: "a-1" });
    expect(idChoices(shape)).toEqual(["sku"]);
    expect(guessId(of({ title: "Checkout spike" }))).toBeUndefined();
  });

  it("goes beside the data with the time, so neither is declared", () => {
    expect(
      declaredFields(of({ id: 1, occurred_at: null, title: "a" })),
    ).toEqual([{ name: "title", type: "string" }]);
  });

  it("declares only what the backend takes", () => {
    const declared = rules.declare(
      new Map(),
      declaredFields(of({ id: 1, a: "x", b: 2, c: null, d: {}, e: [] })),
    );
    expect(rules.isRefusal(declared)).toBe(false);
  });
});

const URL_ = "https://ingest.example.com/v1/sources/c1/pieces",
  KEY = "hx_ev_test";

// What the curl, run in a POSIX shell with a function in curl's place, sends:
// its arguments, its stdin, and the file it posts.
function runCurl(snippet: string) {
  const dir = mkdtempSync(join(tmpdir(), "shape-"));
  try {
    const out = execFileSync(
      posixSh,
      [
        "-c",
        `curl() { printf '%s\\n' "$@" '<stdin>'; while IFS= read -r l; do printf '%s\\n' "$l"; done; }\n${snippet}`,
      ],
      {
        cwd: dir,
        env: posixShellEnv({
          NODE_ENV: "test",
          PATH: "/usr/bin:/bin",
          HELIX_EVENT_TOKEN: KEY,
        }),
        encoding: "utf8",
      },
    );
    const [args, stdin] = out.split("<stdin>\n");
    return {
      args: args.split("\n"),
      stdin,
      body: JSON.parse(readFileSync(join(dir, "record.json"), "utf8")),
    };
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}
// The mock's reading of a body as the door reads it: its pieces, checked.
const sent = (body: {
  pieces: { id: string; occurred_at?: string; data: unknown }[];
}) =>
  rules.validate(
    body.pieces.map((p) => ({
      id: p.id,
      data: new TextEncoder().encode(JSON.stringify(p.data)),
    })),
  );

describe("sendSnippet", () => {
  const record = {
      incident_id: "inc-1",
      title: 'It\'s $HOME `now` \\ "quoted"',
      severity: 2,
      occurred_at: "2026-10-23T09:30:00Z",
    },
    shape = shapeOf(readExample(JSON.stringify(record)));

  it("follows its @example", () => {
    expect(
      sendSnippet("node", {
        url: "https://x/v1/sources/s1/pieces",
        idField: "sku",
      }),
    ).toContain("({ id: String(data.sku), occurred_at, data })");
  });

  it("never holds a key, and reads it from HELIX_EVENT_TOKEN", () => {
    for (const language of ["curl", "node", "python"] as const) {
      const code = sendSnippet(language, { url: URL_, shape });
      expect(code).toContain("HELIX_EVENT_TOKEN");
      expect(code).not.toContain("hx_ev_");
      expect(code).toContain(URL_);
    }
  });

  it.skipIf(noPosixSh)(
    "is a curl that sends the example as written, its key on stdin only",
    () => {
      const { args, stdin, body } = runCurl(
        sendSnippet("curl", { url: URL_, shape, idField: "incident_id" }),
      );
      expect(args).toContain(URL_);
      expect(args.join(" ")).not.toContain(KEY);
      expect(stdin).toBe(`Authorization: Bearer ${KEY}\n`);
      const { occurred_at, ...data } = record;
      expect(body).toEqual({ pieces: [{ id: "inc-1", occurred_at, data }] });
      expect(rules.isRefusal(sent(body))).toBe(false);
    },
  );

  it.skipIf(noPosixSh)("sends a numeric id as text, out of the data", () => {
    const { body } = runCurl(
      sendSnippet("curl", {
        url: URL_,
        shape: shapeOf(readExample('{"id": 7, "a": 1}')),
        idField: "id",
      }),
    );
    expect(body).toEqual({ pieces: [{ id: "7", data: { a: 1 } }] });
  });

  it.skipIf(noPosixSh).each([
    ["a schema", shapeOf(readJsonSchema(schema({ sku: { type: "string" } })))],
    ["nothing known", undefined],
  ])(
    "is a body to fill in from %s, which the door refuses as it is",
    (_, unfilled) => {
      const { body } = runCurl(
        sendSnippet("curl", {
          url: URL_,
          ...(unfilled ? { shape: unfilled, idField: "sku" } : {}),
        }),
      );
      expect(sent(body)).toMatchObject({ refused: "invalid" });
    },
  );

  // The Node snippet run as a module body, with fetch standing in.
  const runNode = async (code: string, given: object, reply = { ok: true }) => {
    const calls: { url: string; init: { headers: object; body: string } }[] =
      [];
    await new Function(
      "record",
      "fetch",
      "process",
      "crypto",
      `return (async () => { ${code.replace("export async", "async")} })();`,
    )(
      given,
      async (url: string, init: { headers: object; body: string }) => {
        calls.push({ url, init });
        return { text: async () => "full", ...reply };
      },
      { env: { HELIX_EVENT_TOKEN: KEY } },
      { randomUUID: () => "uuid-0000-0000-0000" },
    );
    return { ...calls[0]!, body: JSON.parse(calls[0]!.init.body) };
  };

  it("is a Node function that sends each record under its id", async () => {
    const { url, init, body } = await runNode(
      sendSnippet("node", { url: URL_, shape, idField: "incident_id" }),
      record,
    );
    const { occurred_at, ...data } = record;
    expect(url).toBe(URL_);
    expect(init.headers).toMatchObject({ Authorization: `Bearer ${KEY}` });
    expect(body).toEqual({
      client_token: "uuid-0000-0000-0000",
      pieces: [{ id: "inc-1", occurred_at, data }],
    });
  });

  it("keeps a record's own id out of its data, and quotes an odd field", async () => {
    expect(
      (
        await runNode(sendSnippet("node", { url: URL_, idField: "id" }), {
          id: 7,
          a: 1,
        })
      ).body.pieces,
    ).toEqual([{ id: "7", data: { a: 1 } }]);
    const odd = 'order "no"';
    expect(
      (
        await runNode(sendSnippet("node", { url: URL_, idField: odd }), {
          [odd]: "x",
        })
      ).body.pieces,
    ).toEqual([{ id: "x", data: { [odd]: "x" } }]);
  });

  it("throws the door's words when it refuses", async () => {
    await expect(
      runNode(
        sendSnippet("node", { url: URL_, idField: "id" }),
        { id: 1 },
        { ok: false },
      ),
    ).rejects.toThrow("full");
  });

  // Every record without its id would replace the last one stored.
  it.each([
    ["without its id", "sku", { a: 1 }, "A record has no sku"],
    ["whose id is null", "id", { id: null }, "A record has no id"],
    ["while its id isn't known", undefined, { id: 1 }, "Name the field"],
  ])("sends no record %s, from Node", async (_, idField, given, why) => {
    await expect(
      runNode(sendSnippet("node", { url: URL_, idField }), given),
    ).rejects.toThrow(why);
  });

  it("sends a time its fields don't tell of beside the data", async () => {
    const { body } = await runNode(
      sendSnippet("node", {
        url: URL_,
        shape: { fields: [{ name: "sku", type: "string" }] },
        idField: "sku",
      }),
      { sku: "a", occurred_at: "2026-10-23T09:30:00Z" },
    );
    expect(body.pieces).toEqual([
      { id: "a", occurred_at: "2026-10-23T09:30:00Z", data: { sku: "a" } },
    ]);
  });

  const python = (() => {
    try {
      execFileSync("python3", ["-c", ""]);
      return true;
    } catch {
      return false;
    }
  })();
  const runPython = (code: string, record: object) =>
    execFileSync(
      "python3",
      [
        "-c",
        `import sys, types, json
class R: ok = True
def post(url, headers, json, timeout):
    import json as j
    print(j.dumps({"url": url, "headers": headers, "body": json}))
    return R()
sys.modules["requests"] = types.SimpleNamespace(post=post)
record = json.loads(sys.argv[1])
exec(sys.argv[2])`,
        JSON.stringify(record),
        code,
      ],
      {
        env: { ...process.env, HELIX_EVENT_TOKEN: KEY },
        encoding: "utf8",
        stdio: "pipe",
      },
    );
  it.skipIf(!python).each([
    ["a field that is its id", shape, "incident_id", record, "inc-1"],
    ["its own id", undefined, "id", { id: 7, a: 1 }, "7"],
    ["an odd field", undefined, 'order "no"', { 'order "no"': "x" }, "x"],
  ])("is a Python function that sends %s", (_, given, idField, value, id) => {
    const { url, headers, body } = JSON.parse(
      runPython(
        sendSnippet("python", {
          url: URL_,
          idField,
          ...(given ? { shape: given } : {}),
        }),
        value,
      ),
    );
    const {
      id: _id,
      occurred_at = null,
      ...data
    } = value as Record<string, unknown>;
    expect(url).toBe(URL_);
    expect(headers).toEqual({ Authorization: `Bearer ${KEY}` });
    // A null time is none.
    expect(body.pieces).toEqual([{ id, occurred_at, data }]);
  });

  it.skipIf(!python).each([
    ["without its id", "sku", { a: 1 }, "A record has no sku"],
    ["while its id isn't known", undefined, { id: 1 }, "Name the field"],
  ])("sends no record %s, from Python", (_, idField, given, why) => {
    expect(() =>
      runPython(sendSnippet("python", { url: URL_, idField }), given),
    ).toThrow(why);
  });
});
