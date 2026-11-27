// The finding lifecycle, ported from backend/findings/status.go's Next and held
// to the same table (backend/findings/testdata/status.json) by
// tests/unit/findings-parity.test.ts.

export type FindingKindName =
  | "insight"
  | "change"
  | "decision"
  | "lead"
  | "emerging";
export type DismissReasonName = "not_a_fit" | "already_handled" | "wrong_match";

/** A status a finding can be left open in: what a stale finding was. */
export type OpenStatus =
  | { s: "new" }
  | { s: "acknowledged" }
  | { s: "accepted"; option: string; proofHash: string };

export type Status =
  | OpenStatus
  | {
      s: "dismissed";
      // A measured finding remembers its magnitude and the entity-keyed
      // targets it named; a lead its reason and its latest success date.
      measured?: { magnitudeAt: number; targetsAt: string[] };
      lead?: { reason: DismissReasonName; successOn: string | null };
    }
  | { s: "stale"; reason: string; was: OpenStatus };

export type Target = {
  type?: string;
  id: string;
  key: "entity_key" | "norm_name";
};

export type Event =
  | {
      e: "seen";
      strength: "opens" | "keeps";
      magnitude: number;
      targets: Target[];
      successOn: string | null;
    }
  | { e: "lost"; reason: string }
  | { e: "acknowledge" }
  | { e: "accept"; option: string; proofHash: string }
  | {
      e: "dismiss";
      reason?: DismissReasonName;
      magnitude?: number;
      targets?: Target[];
      successOn?: string | null;
    }
  | { e: "restore" };

export type Transition = { to: Status | null; opened: boolean };

/** An event the status does not take, as findings.ErrBadTransition. */
export class BadTransition extends Error {}

/** How a target is remembered in a dismissal: its type and entity key, length-prefixed. */
export const targetRef = (t: { type?: string; id: string }) =>
  [t.type ?? "", t.id].map((f) => `${f.length}:${f}`).join("");

/**
 * What an event does to a finding of `kind` in status `cur` (null: it does not
 * exist yet): the status it moves to (null: stays none) and whether
 * `finding_opened` fires. Throws BadTransition for any other pair.
 *
 * @example
 * next("insight", null, { e: "seen", strength: "opens", magnitude: 1, targets: [], successOn: null }); // { to: { s: "new" }, opened: true }
 * next("insight", { s: "new" }, { e: "acknowledge" }); // { to: { s: "acknowledged" }, opened: false }
 */
export function next(
  kind: FindingKindName,
  cur: Status | null,
  ev: Event,
): Transition {
  const bad = (): never => {
    throw new BadTransition(
      `no such transition: ${ev.e} on a ${cur?.s ?? "none"} ${kind}`,
    );
  };
  const stay = (to: Status): Transition => ({ to, opened: false });
  if (cur === null) {
    if (ev.e !== "seen") return bad();
    return ev.strength === "opens"
      ? { to: { s: "new" }, opened: true }
      : { to: null, opened: false };
  }
  switch (cur.s) {
    case "new":
    case "acknowledged":
    case "accepted":
      switch (ev.e) {
        case "seen":
          return stay(cur);
        case "lost":
          return stay({ s: "stale", reason: ev.reason, was: cur });
        case "acknowledge":
          if (cur.s === "new") return stay({ s: "acknowledged" });
          break;
        case "accept":
          if (cur.s !== "accepted" && kind === "decision" && ev.option !== "")
            return stay({
              s: "accepted",
              option: ev.option,
              proofHash: ev.proofHash,
            });
          break;
        case "dismiss":
          return dismiss(kind, ev);
      }
      return bad();
    case "stale":
      switch (ev.e) {
        case "seen":
          return stay(ev.strength === "opens" ? cur.was : cur);
        case "lost":
          return stay(cur);
        case "dismiss":
          return dismiss(kind, ev);
      }
      return bad();
    case "dismissed":
      switch (ev.e) {
        case "seen":
          return reopens(cur, ev)
            ? { to: { s: "new" }, opened: true }
            : stay(cur);
        case "lost":
          return stay(cur);
        case "restore":
          return { to: { s: "new" }, opened: true };
      }
      return bad();
  }
}

function dismiss(
  kind: FindingKindName,
  d: Extract<Event, { e: "dismiss" }>,
): Transition {
  if (kind === "lead") {
    if (!d.reason)
      throw new BadTransition(
        "no such transition: a lead is dismissed with a reason",
      );
    return {
      to: {
        s: "dismissed",
        lead: { reason: d.reason, successOn: d.successOn ?? null },
      },
      opened: false,
    };
  }
  if (d.reason)
    throw new BadTransition(
      "no such transition: only a lead is dismissed with a reason",
    );
  return {
    to: {
      s: "dismissed",
      measured: {
        magnitudeAt: d.magnitude ?? 0,
        targetsAt: (d.targets ?? [])
          .filter((t) => t.key === "entity_key")
          .map(targetRef),
      },
    },
    opened: false,
  };
}

/** Whether a dismissed finding seen again is new enough to show again. */
function reopens(
  cur: Extract<Status, { s: "dismissed" }>,
  seen: Extract<Event, { e: "seen" }>,
): boolean {
  if (cur.measured) {
    const w = cur.measured;
    if (seen.magnitude >= 2 * w.magnitudeAt && seen.magnitude > w.magnitudeAt)
      return true;
    return seen.targets.some(
      (t) => t.key === "entity_key" && !w.targetsAt.includes(targetRef(t)),
    );
  }
  const w = cur.lead!;
  if (w.reason !== "already_handled" || seen.successOn === null) return false;
  return w.successOn === null || seen.successOn > w.successOn;
}
