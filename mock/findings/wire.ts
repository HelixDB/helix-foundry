import { readFileSync } from "node:fs";
import { ok, type MockReply } from "../http";

// The WFE's gateway writes every unpopulated field (protojson): "" , 0, false,
// [], null for an unset message or timestamp, the first enum for none, and
// leaves out only a proto3 `optional` field and the unset arms of a oneof. The
// findings and goals shapes are written here with what they hold and filled
// out by the swagger's definition, so the mock sends what the backend sends.

type Schema = {
  type?: string;
  format?: string;
  enum?: string[];
  $ref?: string;
  properties?: Record<string, Schema>;
  items?: Schema;
};
const definitions = (
  JSON.parse(
    readFileSync(
      new URL("../../contract/foundry.swagger.json", import.meta.url),
      "utf8",
    ),
  ) as { definitions: Record<string, Schema> }
).definitions;

// proto3 `optional` fields (types.proto, foundry.proto), by definition.
const OPTIONAL = new Set([
  "v1FoundryFindingOption.servesGoalId",
  "v1FoundryFindingLead.success",
  "v1FoundryFinding.accepted",
  "v1FoundryFinding.dismissReason",
  "v1FoundryFinding.stale",
  "v1FoundryFinding.goalId",
  "v1FoundryFinding.proof",
  "v1FoundryFindingRun.countsJson",
  "v1FoundryFindingRun.coverageJson",
  "v1FoundryFindingRun.helixRequests",
  "v1FoundryFindingRun.usdMicros",
  "v1FoundryHuntLast.reached",
  "v1FoundryHuntLast.of",
  "v1FoundryHuntLast.successCoverage",
  "v1FoundryGoalMetric.target",
  "v1FoundryGoalTarget.by",
  "v1FoundryGoalHunt.criteriaJson",
  "v1FoundryGoalHunt.last",
  "v1FoundryGoal.watching",
  "v1ListFoundryFindingsResponse.latestRun",
]);
// A oneof's arms: only the one set is written.
const ONEOF: Record<string, string[]> = {
  v1FoundryFinding: ["insight", "change", "decision", "lead", "emerging"],
  v1FoundryGoal: ["metric", "hunt"],
  v1FoundryFindingSegment: ["text", "value"],
  v1FoundryFindingFlip: ["threshold", "verified"],
  v1DraftFoundryHuntResponse: ["draft", "cannot"],
};

function fill(schema: Schema, v: unknown, name: string): unknown {
  if (schema.$ref) {
    const ref = schema.$ref.replace("#/definitions/", "");
    return fill(definitions[ref]!, v, ref);
  }
  if (schema.enum) return v ?? schema.enum[0];
  switch (schema.type) {
    case "array":
      return ((v as unknown[] | undefined) ?? []).map((x) =>
        fill(schema.items!, x, name),
      );
    case "object": {
      if (!schema.properties) return v ?? null;
      if (v === undefined || v === null) return null;
      const obj = v as Record<string, unknown>;
      const out: Record<string, unknown> = {};
      for (const [k, s] of Object.entries(schema.properties)) {
        const set = obj[k] !== undefined && obj[k] !== null;
        if (!set && (OPTIONAL.has(`${name}.${k}`) || ONEOF[name]?.includes(k)))
          continue;
        out[k] = fill(s, obj[k], name);
      }
      return out;
    }
    case "string":
      if (v !== undefined && v !== null) return v;
      return schema.format === "date-time"
        ? null
        : schema.format === "int64"
          ? "0"
          : "";
    case "integer":
    case "number":
      return v ?? 0;
    case "boolean":
      return v ?? false;
  }
  return v ?? null;
}

/** A definition's value as the gateway writes it: the fields a body leaves unset filled in. */
export const wire = <T>(definition: string, body: unknown): T =>
  fill(definitions[definition]!, body, definition) as T;

/** An OK reply with the body written as the gateway would. */
export const wired = (definition: string, body: unknown): MockReply =>
  ok(wire(definition, body));
