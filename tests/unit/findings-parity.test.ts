import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import {
  BadTransition,
  next,
  targetRef,
  type DismissReasonName,
  type Event,
  type FindingKindName,
  type OpenStatus,
  type Status,
} from "../../mock/findings/lifecycle";

// The mock's lifecycle is findings.Next ported: it takes every case of the
// table the Go tests hold the original to (backend/findings/testdata/status.json),
// in the table's words.

type TableStatus = {
  s: string;
  option?: string;
  proof_hash?: string;
  reason?: string;
  was?: string;
  measured?: { magnitude_at: number; targets_at: string[] };
  lead?: { reason: DismissReasonName; success_on: string | null };
};
type TableEvent = {
  e: string;
  strength?: "opens" | "keeps";
  magnitude?: number;
  targets?: { id: string; key: "entity_key" | "norm_name" }[];
  success_on?: string | null;
  reason?: string;
  option?: string;
  proof_hash?: string;
};
type Case = {
  name: string;
  kind: FindingKindName;
  from: TableStatus | null;
  event: TableEvent;
  to?: TableStatus | null;
  opened?: boolean;
  error?: boolean;
};

const table = JSON.parse(
  readFileSync(
    new URL("../../backend/findings/testdata/status.json", import.meta.url),
    "utf8",
  ),
) as { cases: Case[] };

const open = (s: TableStatus): OpenStatus =>
  s.s === "accepted"
    ? { s: "accepted", option: s.option ?? "", proofHash: s.proof_hash ?? "" }
    : { s: s.s as "new" | "acknowledged" };

/** A table status as the mock holds it: a dismissal's targets are as findings.TargetRef writes them. */
function status(s: TableStatus | null | undefined): Status | null {
  if (!s) return null;
  switch (s.s) {
    case "dismissed":
      return s.measured
        ? {
            s: "dismissed",
            measured: {
              magnitudeAt: s.measured.magnitude_at,
              targetsAt: s.measured.targets_at.map((id) => targetRef({ id })),
            },
          }
        : {
            s: "dismissed",
            lead: { reason: s.lead!.reason, successOn: s.lead!.success_on },
          };
    case "stale":
      return {
        s: "stale",
        reason: s.reason!,
        // The Go test's stale statuses hold the option and proof hash of an accepted one.
        was: open({ ...s, s: s.was!, option: "o1", proof_hash: "h1" }),
      };
    default:
      return open(s);
  }
}

function event(e: TableEvent): Event {
  switch (e.e) {
    case "seen":
      return {
        e: "seen",
        strength: e.strength!,
        magnitude: e.magnitude!,
        targets: e.targets!.map((t) => ({ id: t.id, key: t.key })),
        successOn: e.success_on ?? null,
      };
    case "lost":
      return { e: "lost", reason: e.reason! };
    case "accept":
      return {
        e: "accept",
        option: e.option ?? "",
        proofHash: e.proof_hash ?? "",
      };
    case "dismiss":
      return {
        e: "dismiss",
        ...(e.reason ? { reason: e.reason as DismissReasonName } : {}),
        magnitude: e.magnitude ?? 0,
        targets: (e.targets ?? []).map((t) => ({ id: t.id, key: t.key })),
        successOn: e.success_on ?? null,
      };
    default:
      return { e: e.e } as Event;
  }
}

describe("the finding lifecycle", () => {
  it("is the table's, case by case", () => {
    expect(table.cases.length).toBeGreaterThan(100);
    for (const c of table.cases) {
      const from = status(c.from);
      if (c.error) {
        expect(() => next(c.kind, from, event(c.event)), c.name).toThrow(
          BadTransition,
        );
        continue;
      }
      const got = next(c.kind, from, event(c.event));
      expect(got.to, c.name).toEqual(status(c.to));
      expect(got.opened, c.name).toBe(!!c.opened);
    }
  });

  it("says why a transition is refused, in the backend's words", () => {
    expect(() => next("lead", { s: "new" }, { e: "dismiss" })).toThrow(
      "a lead is dismissed with a reason",
    );
    expect(() =>
      next("insight", { s: "new" }, { e: "dismiss", reason: "not_a_fit" }),
    ).toThrow("only a lead is dismissed with a reason");
    expect(() => next("insight", null, { e: "acknowledge" })).toThrow(
      "no such transition: acknowledge on a none insight",
    );
  });
});
