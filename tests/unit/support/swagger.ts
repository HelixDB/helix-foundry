import { readFileSync } from "node:fs";

// Holds a mock answer to the vendored swagger's definition: nothing the
// definition doesn't name, int64 as digit strings, enums by name, times as
// RFC 3339 or null.
type SwaggerSchema = {
  type?: string;
  format?: string;
  enum?: string[];
  $ref?: string;
  properties?: Record<string, SwaggerSchema>;
  items?: SwaggerSchema;
};
export const definitions = (
  JSON.parse(
    readFileSync(
      new URL("../../../contract/foundry.swagger.json", import.meta.url),
      "utf8",
    ),
  ) as { definitions: Record<string, SwaggerSchema> }
).definitions;

/** Where `value` differs from the definition `name`, a line each; none when it fits. */
export function swaggerProblems(value: unknown, name: string): string[] {
  const at = (schema: SwaggerSchema, v: unknown, path: string): string[] => {
    if (schema.$ref) {
      const ref = schema.$ref.replace("#/definitions/", "");
      return definitions[ref]!.type === "object" &&
        definitions[ref]!.properties &&
        v === null
        ? []
        : at(definitions[ref]!, v, path);
    }
    const bad = (what: string) => [`${path}: ${JSON.stringify(v)} is ${what}`];
    if (schema.enum)
      return schema.enum.includes(v as string) ? [] : bad("not an enum value");
    switch (schema.type) {
      case "array":
        return Array.isArray(v)
          ? v.flatMap((x, i) => at(schema.items!, x, `${path}[${i}]`))
          : bad("not an array");
      case "object": {
        if (v === null) return schema.properties ? [] : [];
        if (typeof v !== "object" || Array.isArray(v))
          return bad("not an object");
        if (!schema.properties) return [];
        const props = schema.properties;
        return Object.entries(v).flatMap(([k, x]) =>
          k in props
            ? at(props[k]!, x, `${path}.${k}`)
            : [`${path}.${k}: not in the definition`],
        );
      }
      case "string":
        if (schema.format === "date-time")
          return v === null ||
            (typeof v === "string" && !Number.isNaN(Date.parse(v)))
            ? []
            : bad("not a time or null");
        if (schema.format === "int64")
          return typeof v === "string" && /^-?\d+$/.test(v)
            ? []
            : bad("not an int64 string");
        return typeof v === "string" ? [] : bad("not a string");
      case "integer":
        return Number.isInteger(v) ? [] : bad("not an integer");
      case "number":
        return typeof v === "number" ? [] : bad("not a number");
      case "boolean":
        return typeof v === "boolean" ? [] : bad("not a boolean");
    }
    return bad(`of a type the check doesn't know (${schema.type})`);
  };
  return at(definitions[name]!, value, name);
}
