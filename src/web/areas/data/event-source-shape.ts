import type { EventSourceField } from "../../../shared/wfe";
import { fieldNameProblem } from "./model";

// What one record of an API source looks like, read from what its owner
// types on the source's page (event-source-setup.tsx), an example record or
// a JSON schema, and the code that sends such records, written from it. The
// WFE calls a record a piece: `{id, occurred_at?, data}`, posted to the
// source's URL with an API key (a send token) as the bearer. Pure.

/** The JSON types a field keeps; null while its first record decides. */
export const FIELD_TYPES = [
  "string",
  "number",
  "boolean",
  "object",
  "array",
  "null",
] as const;
export type FieldType = (typeof FIELD_TYPES)[number];
export type ShapeField = { name: string; type: FieldType };
/**
 * A record's top-level fields, in the order they were written, and the
 * record itself when it was read from an example. An `id` is the record's
 * unique id and `occurred_at` its time: they are here, and declaredFields
 * leaves them out.
 */
export type Shape = {
  fields: ShapeField[];
  example?: Record<string, unknown>;
};
export type ShapeResult =
  | { ok: true; shape: Shape }
  | { ok: false; problem: string };

/** The WFE's cap on a source's fields. */
export const MAX_FIELDS = 200;

type Json = Record<string, unknown>;
const isObject = (v: unknown): v is Json =>
  typeof v === "object" && v !== null && !Array.isArray(v);
const refuse = (problem: string): ShapeResult => ({ ok: false, problem });
const typeOf = (v: unknown): FieldType =>
  v === null ? "null" : Array.isArray(v) ? "array" : (typeof v as FieldType);

// A record's id as the door takes it, and its time as RFC 3339 text.
const VALID_ID = /^[!-~]{1,128}$/;
const TIME = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/;

// A number JSON.parse changed, anywhere in a value: the code would send
// another than the one written.
const rounded = (v: unknown): boolean =>
  typeof v === "number"
    ? !Number.isFinite(v) || (Number.isInteger(v) && !Number.isSafeInteger(v))
    : typeof v === "object" && v !== null && Object.values(v).some(rounded);

const parse = (text: string): { json: unknown } | undefined => {
  try {
    return { json: JSON.parse(text) };
  } catch {
    return undefined;
  }
};

// The fields checked as the door checks them, so a source is never made for
// records it would refuse.
function shapeOf(fields: ShapeField[], example?: Json): ShapeResult {
  if (!fields.length) return refuse("Add at least one field.");
  if (fields.length > MAX_FIELDS)
    return refuse(
      `A record has at most ${MAX_FIELDS} fields; this one has ${fields.length}.`,
    );
  for (const { name, type } of fields) {
    if (name === "id") {
      if (
        !["string", "number", "null"].includes(type) ||
        (example && !VALID_ID.test(String(example.id ?? "")))
      )
        return refuse(
          "id must be text or a number, of at most 128 characters with no spaces.",
        );
    } else if (name === "occurred_at") {
      if (
        type !== "null" &&
        (type !== "string" ||
          (example &&
            (!TIME.test(String(example.occurred_at)) ||
              Number.isNaN(Date.parse(String(example.occurred_at))))))
      )
        return refuse(
          "occurred_at is the record’s time: send it as text, like 2026-10-23T09:30:00Z.",
        );
    } else if (name === "received_at")
      return refuse("Foundry fills in received_at itself: leave it out.");
    else {
      const problem = fieldNameProblem(name);
      if (problem) return refuse(problem);
    }
  }
  return { ok: true, shape: { fields, ...(example ? { example } : {}) } };
}

/**
 * The shape of an example record: one JSON object, or the first of an
 * array's.
 *
 * @example
 * readExample('{"incident_id": "inc-1", "severity": 2}');
 * // { ok: true, shape: { fields: [{ name: "incident_id", type: "string" }, { name: "severity", type: "number" }], example: { incident_id: "inc-1", severity: 2 } } }
 * readExample("[1]"); // { ok: false, problem: "Use one JSON object: { … }." }
 */
export function readExample(text: string): ShapeResult {
  const read = parse(text);
  if (!read) return refuse("That isn’t valid JSON yet.");
  const record = Array.isArray(read.json) ? read.json[0] : read.json;
  if (!isObject(record)) return refuse("Use one JSON object: { … }.");
  return rounded(record)
    ? refuse(
        `Send whole numbers above ${Number.MAX_SAFE_INTEGER} as text: many programs round them.`,
      )
    : shapeOf(
        Object.entries(record).map(([name, v]) => ({ name, type: typeOf(v) })),
        record,
      );
}

// The `$ref` of the same document a schema names ("#/$defs/Line"), followed
// through others; undefined for one that isn't there, is elsewhere or loops.
function resolve(schema: unknown, root: Json, seen: string[] = []): unknown {
  if (!isObject(schema) || typeof schema.$ref !== "string") return schema;
  const ref = schema.$ref;
  if ((ref !== "#" && !ref.startsWith("#/")) || seen.includes(ref))
    return undefined;
  const target = ref
    .split("/")
    .slice(1)
    .map((part) => part.replace(/~1/g, "/").replace(/~0/g, "~"))
    .reduce<unknown>(
      (at, part) =>
        isObject(at) && Object.hasOwn(at, part)
          ? at[part]
          : Array.isArray(at)
            ? at[Number(part)]
            : undefined,
      root,
    );
  return resolve(target, root, [...seen, ref]);
}

const SCHEMA_TYPES: Record<string, FieldType> = {
  string: "string",
  number: "number",
  integer: "number",
  boolean: "boolean",
  object: "object",
  array: "array",
  null: "null",
};

// Every JSON type a schema allows, null among them; undefined when it
// doesn't say (its first record then decides).
function allowed(
  schema: unknown,
  root: Json,
  depth = 0,
): FieldType[] | undefined {
  const s = resolve(schema, root);
  if (!isObject(s) || depth > 8) return undefined;
  if (s.type !== undefined) {
    const types = [s.type].flat().map((t) => SCHEMA_TYPES[String(t)]);
    return types.every((t) => t !== undefined) ? types : undefined;
  }
  if (Array.isArray(s.enum)) return s.enum.map(typeOf);
  if ("const" in s) return [typeOf(s.const)];
  const branches = s.anyOf ?? s.oneOf;
  if (Array.isArray(branches)) {
    const types = branches.map((b) => allowed(b, root, depth + 1));
    return types.every((t) => t !== undefined) ? types.flat() : undefined;
  }
  return isObject(s.properties)
    ? ["object"]
    : s.items !== undefined
      ? ["array"]
      : undefined;
}

/**
 * The shape a JSON schema of one record gives, or of an array of them (its
 * `items`): each property with the one JSON type it allows besides null
 * (`integer` is a number), and null, "its first record decides", for one
 * that allows several or doesn't say. References within the schema are
 * followed.
 *
 * @example
 * readJsonSchema('{"properties": {"severity": {"type": ["integer", "null"]}}}');
 * // { ok: true, shape: { fields: [{ name: "severity", type: "number" }] } }
 */
export function readJsonSchema(text: string): ShapeResult {
  const read = parse(text);
  if (!read) return refuse("That isn’t valid JSON yet.");
  const root = read.json;
  if (!isObject(root)) return refuse("Use one JSON object: { … }.");
  const top = resolve(root, root),
    record =
      isObject(top) && !isObject(top.properties)
        ? resolve(top.items, root)
        : top;
  if (!isObject(record) || !isObject(record.properties))
    return refuse("The schema needs “properties”: the fields of one record.");
  return shapeOf(
    Object.entries(record.properties).map(([name, schema]) => {
      const types = new Set(
        allowed(schema, root)?.filter((t) => t !== "null") || [],
      );
      return { name, type: types.size === 1 ? [...types][0]! : "null" };
    }),
  );
}

/**
 * The fields to declare: all but `id` and `occurred_at`, which go beside a
 * record's data.
 *
 * @example
 * declaredFields({ fields: [{ name: "id", type: "string" }, { name: "title", type: "string" }] });
 * // [{ name: "title", type: "string" }]
 */
export const declaredFields = (shape: Shape): EventSourceField[] =>
  shape.fields.filter((f) => f.name !== "id" && f.name !== "occurred_at");

/**
 * The fields that can tell records apart: `id` alone when they have one,
 * else those holding text or numbers; of an example, those whose value the
 * WFE takes as an id (1 to 128 printable ASCII characters, no spaces).
 *
 * @example
 * idChoices({ fields: [{ name: "sku", type: "string" }, { name: "paid", type: "boolean" }] }); // ["sku"]
 */
export const idChoices = (shape: Shape): string[] =>
  shape.fields.some((f) => f.name === "id")
    ? ["id"]
    : shape.fields
        .filter(
          (f) =>
            (f.type === "string" || f.type === "number") &&
            f.name !== "occurred_at" &&
            (!shape.example || VALID_ID.test(String(shape.example[f.name]))),
        )
        .map((f) => f.name);

/**
 * The field most likely to be the unique id: one named as an id, else the
 * first that could be; undefined when none could.
 *
 * @example
 * guessId({ fields: [{ name: "title", type: "string" }, { name: "incident_id", type: "string" }] }); // "incident_id"
 */
export function guessId(shape: Shape): string | undefined {
  const choices = idChoices(shape);
  return (
    choices.find((n) => /(^|_)(id|uuid|guid|key)$|[a-z]I[dD]$/.test(n)) ??
    choices[0]
  );
}

/**
 * Fields as a JSON schema, to edit a source's declared ones.
 *
 * @example
 * JSON.parse(schemaText([{ name: "title", type: "string" }]));
 * // { type: "object", properties: { title: { type: "string" } } }
 */
export const schemaText = (fields: readonly EventSourceField[]) =>
  JSON.stringify(
    {
      type: "object",
      properties: Object.fromEntries(
        fields.map((f) => [
          f.name,
          f.type && f.type !== "null" ? { type: f.type } : {},
        ]),
      ),
    },
    null,
    2,
  );

export type SendLanguage = "curl" | "node" | "python";

// Names that need no quotes in JavaScript.
const IDENTIFIER = /^[A-Za-z_$][\w$]*$/;

/**
 * Code that sends records of `shape` (none when the first send decides it)
 * to `url`, `idField` being the field that tells them apart. A record
 * without it is never sent, as every such one would replace the last; nor,
 * so, is any while it isn't known, as the code then names a field to fill
 * in. Each reads the API key from HELIX_EVENT_TOKEN and none holds one: the
 * curl hands it over on stdin, out of any process's arguments. The
 * curl sends the example, else a body to fill in, whose id has a space, so
 * the door refuses it as it is and no made-up record is ever stored.
 *
 * @example
 * sendSnippet("node", { url: "https://x/v1/sources/s1/pieces", idField: "sku" })
 *   .includes("({ id: String(data.sku), occurred_at, data })"); // true
 */
export function sendSnippet(
  language: SendLanguage,
  {
    url,
    shape,
    idField = "<unique id field>",
  }: { url: string; shape?: Shape; idField?: string },
): string {
  const timed = !!shape?.fields.some((f) => f.name === "occurred_at"),
    // Only an example says that its records have no time.
    peeled = [
      ...(idField === "id" ? ["id"] : []),
      ...(timed || !shape?.example ? ["occurred_at"] : []),
    ],
    without = JSON.stringify(
      idField === "<unique id field>"
        ? "Name the field that is each record's unique id"
        : `A record has no ${idField}`,
    );
  if (language === "curl") {
    const { example } = shape || {},
      value =
        example?.[idField] === undefined || example[idField] === null
          ? undefined
          : String(example[idField]),
      data = example
        ? Object.fromEntries(
            Object.entries(example).filter(
              ([k]) => k !== "id" && k !== "occurred_at",
            ),
          )
        : shape
          ? Object.fromEntries(
              declaredFields(shape).map((f) => [
                f.name,
                f.type === "null" ? "<value>" : `<${f.type}>`,
              ]),
            )
          : { "<field>": "<value>" };
    return [
      "cat > record.json <<'JSON'",
      JSON.stringify(
        {
          pieces: [
            {
              id: value ?? "<unique id>",
              ...(timed
                ? {
                    occurred_at: example
                      ? example.occurred_at
                      : "<when it happened>",
                  }
                : {}),
              data,
            },
          ],
        },
        null,
        2,
      ),
      "JSON",
      "",
      `printf 'Authorization: Bearer %s\\n' "$HELIX_EVENT_TOKEN" |`,
      `  curl -sS "${url}" \\`,
      '    -H @- -H "Content-Type: application/json" \\',
      "    --data-binary @record.json",
    ].join("\n");
  }
  if (language === "node") {
    const of = (record: string) =>
        IDENTIFIER.test(idField)
          ? `${record}.${idField}`
          : `${record}[${JSON.stringify(idField)}]`,
      id = idField === "id" ? "String(id)" : `String(${of("data")})`;
    return `// Up to 500 records a call, from your server only.
export async function sendToFoundry(records) {
  if (records.some((r) => ${of("r")} == null)) throw new Error(${without});
  const res = await fetch("${url}", {
    method: "POST",
    headers: {
      Authorization: \`Bearer \${process.env.HELIX_EVENT_TOKEN}\`,
      "Content-Type": "application/json",
    },
    body: JSON.stringify({
      client_token: crypto.randomUUID(),
      pieces: records.map((${peeled.length ? `{ ${[...peeled, "...data"].join(", ")} }` : "data"}) =>
        ({ id: ${id}${peeled.includes("occurred_at") ? ", occurred_at" : ""}, data })),
    }),
  });
  if (!res.ok) throw new Error(await res.text());
}

// Call it wherever your app creates or updates one:
await sendToFoundry([record]);`;
  }
  return `import os, uuid, requests

# Up to 500 records a call, from your server only.
def send_to_foundry(records):
    if any(r.get(${JSON.stringify(idField)}) is None for r in records):
        raise ValueError(${without})
    res = requests.post(
        "${url}",
        headers={"Authorization": f"Bearer {os.environ['HELIX_EVENT_TOKEN']}"},
        json={
            "client_token": str(uuid.uuid4()),
            "pieces": [{
                "id": str(r[${JSON.stringify(idField)}]),${peeled.includes("occurred_at") ? '\n                "occurred_at": r.get("occurred_at"),' : ""}
                "data": ${peeled.length ? `{k: v for k, v in r.items() if k not in ${JSON.stringify(peeled)}}` : "r"},
            } for r in records],
        },
        timeout=30,
    )
    if not res.ok:
        raise RuntimeError(res.text)

# Call it wherever your app creates or updates one:
send_to_foundry([record])`;
}
