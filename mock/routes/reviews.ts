import type {
  FoundryPropValue,
  FoundryReviewChoice,
  FoundryReviewDecision,
  FoundryReviewLabel,
  ListReviewLabelsResponse,
  ReviewDecision,
  ReviewDecisionResponse,
  ReviewDrawn,
  ReviewLabelResponse,
  ListReviewDecisionsResponse,
  BatchSettleReviewsRequest,
  BatchSettleReviewsResponse,
  FoundryReviewSettleItem,
  FoundryReview,
  FoundryReviewSettleResult,
  ListFoundryReviewsResponse,
  ReviewSettleRefusalReason,
} from "../../src/shared/wfe";
import {
  FOUNDRY_EDGES as E,
  FOUNDRY_LOAD,
  FOUNDRY_NODES as N,
  isFoundryLabel,
} from "../../src/shared/foundry-labels";
import { createHash } from "node:crypto";
import { fail, id, now, ok, type GrpcCode, type MockRoute } from "../http";
import { decidesCard, type Card } from "../review-cards";
import {
  decisionFits,
  decisionTypes,
  decisionValue,
  decisions,
  holdsOne,
  isInt64,
  labelClaim,
  labels,
  saveLabel,
} from "../review-decisions";
import { config, onReset } from "../state";
import { tenantGraph } from "./databases";
import {
  advanceLoads,
  appliedOf,
  currentWithdraws,
  currentLoadId,
  currentLoadVersionId,
  forgetRelease,
  forgetResolve,
  forgetValue,
  owePendingRelease,
  owePendingResolve,
  owePendingValue,
  servableLoad,
} from "./loads";
import { isScope, ontologyOf, type StoredOntology } from "./ontologies";
import { ontologyVersion } from "./ontology";
import { isRecord } from "../../src/shared/json";

// Review decisions, as the backend serves them
// (api/review_decisions.go): settling reads the
// review's identity from the current load's FoundryReview, checks it and
// the choice against the loaded version's ontology.toml, and saves one
// decision per identity with its value as the engine keeps it (trimmed
// strings, UTC datetimes); the list pages 100 at a time by id; a removed
// name is gone for later loads only. Making a version current drops
// the decisions it doesn't take (pruneDecisions). An approval of a held
// claim applies to the current load at once (./loads.ts owePendingRelease),
// and so does a chosen value, which a removal takes back at once
// (owePendingValue, forgetValue): each decision says what became of it
// there (`applied`). The mock sets no limit on how many values are decided.
// A rejection of a held claim is only saved: no load is told. A claim has an
// approval or a rejection, never both: settling one removes the other, and
// a claim the current load already wrote on an approval is not rejected.

const BASE = "/v1/workspaces/{workspaceId}/foundry/ontologies/{ontologyId}";

const PAGE = 100;
/** A score inside each band the review queue reads (src/web/areas/reviews/queue.ts BANDS). */
const BAND_SCORE = {
  "0.9": 0.93,
  "0.8": 0.85,
  "0.7": 0.75,
  "0.6": 0.65,
  low: 0.4,
};
const READS_DIFFERENTLY =
  "this claim reads differently now; reload the review and decide on what it says";

// Test knobs, through POST /__mock/config:
// - `seedReviewLabels` ({band, right, wrong}): every ontology with a current
//   load also lists that many random labels of earlier held claims scored in
//   that band, each at a place of its own and the caller's own (so none is
//   drawn for their re-check), as a team's spot checks would have measured
//   it: enough, right, to let the walkthrough batch the band's claims.
// - `settleRefusals` n: the next n settles (items of a batch each) are
//   refused as a claim that reads differently now is (FAILED_PRECONDITION,
//   STALE), saving nothing.
// - `valueDecisionsFull`: a value of a property not decided yet is refused
//   as the backend refuses one past its cap (FULL).
type Knobs = {
  seedReviewLabels?: {
    band: keyof typeof BAND_SCORE;
    right: number;
    wrong: number;
  };
  settleRefusals?: number;
  valueDecisionsFull?: boolean;
};
const knobs = config as typeof config & Knobs;
onReset(() => {
  delete knobs.seedReviewLabels;
  delete knobs.settleRefusals;
  delete knobs.valueDecisionsFull;
});

/**
 * The ontology's labels as `user` reads them: those saved, after the
 * `seedReviewLabels` knob's (the caller's own, while it has a current
 * load).
 */
export function ontologyLabels(
  ontology: string,
  user: string,
): FoundryReviewLabel[] {
  const load = currentLoadId(ontology),
    seed = knobs.seedReviewLabels;
  const seeded: FoundryReviewLabel[] =
    load && seed
      ? Array.from({ length: seed.right + seed.wrong }, (_, i) => ({
          id: `label_seed${String(i).padStart(4, "0")}`,
          drawn: "random",
          docId: "doc_seed_labels",
          claimSection: 0,
          claimStart: i * 16,
          claimEnd: i * 16 + 8,
          link: "signed_with",
          confidence: BAND_SCORE[seed.band],
          verdict: i < seed.right ? "right" : "wrong",
          loadId: load,
          decidedByUserId: user,
          decidedAt: "2026-10-01T09:00:00.000Z",
        }))
      : [];
  return [...seeded, ...(labels.get(ontology) || [])];
}

/**
 * A FoundryPropValue in the JSON form the WFE writes one: exactly one arm,
 * of its JSON kind, an int64 as its digits in a string. (Protobuf's JSON
 * also reads "NULL_VALUE" and an int64 as a number; the mock doesn't.)
 */
function propValue(v: unknown): v is FoundryPropValue {
  if (!isRecord(v) || Object.keys(v).length !== 1) return false;
  const [[arm, x]] = Object.entries(v) as [[string, unknown]];
  switch (arm) {
    case "null":
      return x === null;
    case "text":
      return typeof x === "string";
    case "integer":
      return typeof x === "string" && isInt64(x);
    case "number":
      return typeof x === "number";
    case "boolean":
      return typeof x === "boolean";
    default:
      return false;
  }
}

/** The mock enforces protobuf's oneofs, including an explicit false refusal. */
function valid(b: unknown): b is FoundryReviewChoice {
  if (!isRecord(b)) return false;
  for (const [arm, other] of [
    ["release", "reject"],
    ["reject", "release"],
  ] as const)
    if (arm in b)
      return (
        typeof (b[arm] as { statementHash?: unknown } | undefined)
          ?.statementHash === "string" &&
        !(other in b) &&
        !("resolve" in b) &&
        !("prop" in b)
      );
  if ("prop" in b) return !("resolve" in b) && propValue(b.prop);
  if (!isRecord(b.resolve)) return false;
  const r = b.resolve;
  return (
    (r.notInData === true && !("entityKey" in r)) ||
    (typeof r.entityKey === "string" && !!r.entityKey && !("notInData" in r))
  );
}

const text = (v: unknown) => (typeof v === "string" ? v : "");
/** The decision for the same identity, which settling again replaces. */
const sameIdentity = (a: ReviewDecision, b: ReviewDecision) =>
  a.kind === "release" || a.kind === "reject" || a.kind === "withdraw"
    ? b.kind === a.kind &&
      a.docId === b.docId &&
      a.claimKey === b.claimKey &&
      a.claimSection === b.claimSection &&
      a.claimStart === b.claimStart &&
      a.claimEnd === b.claimEnd
    : a.kind === "resolve"
      ? b.kind === "resolve" &&
        a.type === b.type &&
        a.docId === b.docId &&
        a.normName === b.normName
      : b.kind === "prop" &&
        a.type === b.type &&
        a.entityKey === b.entityKey &&
        a.prop === b.prop;

/**
 * Saves `decision`, replacing the one of its identity, as settling again
 * does. A value is the exception, as in the backend's SettleFoundryValue:
 * the engine keeps a decision once, by its id, so another value for a
 * property is a new decision under a new id, and the same value chosen
 * again is the decision that stands, with its id, its time and who made it.
 * So is an approval of the statement it approved, as the backend keeps the
 * time a person first approved what they read: of a link's approvals the
 * last decided is its decision (contract 4.14.0).
 */
function save(
  ontology: string,
  decision: ReviewDecision,
  user: string,
  drawn?: ReviewDrawn,
): ReviewDecisionResponse {
  const own = decisions.get(ontology) || [];
  const previous = own.find((d) => sameIdentity(d, decision));
  const value = previous?.kind === "prop" && decision.kind === "prop";
  if (
    (value &&
      JSON.stringify(previous.value) === JSON.stringify(decision.value)) ||
    (previous?.kind === "release" &&
      decision.kind === "release" &&
      previous.statementHash === decision.statementHash)
  )
    return { decision: previous! };
  const saved = {
    ...decision,
    id: (!value && previous?.id) || id("decision"),
    decidedByUserId: user,
    decidedAt: now(),
    ...(drawn ? { drawn } : {}),
  };
  decisions.set(ontology, [
    ...own.filter((d) => d !== previous && d.id !== saved.id),
    saved,
  ]);
  return { decision: saved };
}

/** Why one item of a settle was refused, as the backend names it. */
type SettleRefusal = {
  reason: ReviewSettleRefusalReason;
  code: GrpcCode;
  message: string;
  decided?: FoundryReviewDecision;
};
type Settled = { decision: FoundryReviewDecision } | { refused: SettleRefusal };

const refuse = (
  reason: ReviewSettleRefusalReason,
  code: GrpcCode,
  message: string,
): Settled => ({ refused: { reason, code, message } });

/** The current load's review `reviewId`, its props; undefined when it holds none, or more than one. */
function reviewOf(tenantId: string, load: string, reviewId: string) {
  const found = [...tenantGraph(tenantId).nodes.values()].filter(
    (n) =>
      n.label === N.Review &&
      n.props.review_key === reviewId &&
      n.props[FOUNDRY_LOAD] === load,
  );
  return found.length === 1 ? found[0]!.props : undefined;
}

/**
 * Another person's decision of the card `decision` decides (decidesCard,
 * as the open cards read it), refused as DECIDED with it, as a settle that
 * expects its card open is; undefined when none is, or it is `user`'s own.
 */
function decidedElsewhere(
  ontology: string,
  user: string,
  decision: ReviewDecision,
): Settled | undefined {
  const card = {
    kind: (decision.kind === "reject" || decision.kind === "withdraw"
      ? "release"
      : decision.kind) as Card["kind"],
    docId: "docId" in decision ? (decision.docId ?? "") : "",
    type: decision.type,
    normName: "normName" in decision ? decision.normName : undefined,
    entityKey: "entityKey" in decision ? decision.entityKey : undefined,
    prop: "prop" in decision ? decision.prop : undefined,
    claimKey: "claimKey" in decision ? decision.claimKey : undefined,
    claimSection:
      "claimSection" in decision ? decision.claimSection : undefined,
    claimStart: "claimStart" in decision ? decision.claimStart : undefined,
    claimEnd: "claimEnd" in decision ? decision.claimEnd : undefined,
    statementHash:
      "statementHash" in decision ? decision.statementHash : undefined,
  };
  const decided = (decisions.get(ontology) || [])
    .filter((d) => decidesCard(d, card) && d.decidedByUserId !== user)
    .sort((a, b) => (a.decidedAt ?? "").localeCompare(b.decidedAt ?? ""))[0];
  return decided
    ? {
        refused: {
          reason: "DECIDED",
          code: "FAILED_PRECONDITION",
          message: "another person decided this review; read it again",
          decided: { ...decided, applied: appliedOf(ontology, decided) },
        },
      }
    : undefined;
}

/**
 * What a review decides, so two items of a batch never decide one thing
 * (the backend's settleKey): a name in a document, a value of an entity's
 * property, or a held claim at its place; undefined for a review the load
 * doesn't hold, refused on its own.
 */
function settleKey(r: Record<string, unknown> | undefined): string | undefined {
  if (!r) return undefined;
  const reason = text(r.reason);
  if (["low_confidence", "unverified", "conflict"].includes(reason))
    return JSON.stringify([
      "claim",
      r.doc_id,
      r.section,
      r.start,
      r.end,
      r.claim_key,
    ]);
  if (reason === "prop_conflict")
    return JSON.stringify(["value", r.type, r.entity_key, r.prop]);
  return JSON.stringify(["name", r.type, r.doc_id, r.norm_name]);
}

/**
 * Settles one review of load `load` with `choice`, as `user` (the
 * backend's settleReviews and SettleFoundryReviews, one item): the decision
 * saved, or why it was refused. With `expectOpen`, another person's
 * decision of its card refuses it (DECIDED).
 */
function settleOne(
  s: { o: StoredOntology },
  load: string,
  reviewId: string,
  choice: FoundryReviewChoice,
  user: string,
  draw: ReviewDrawn | undefined,
  expectOpen: boolean,
): Settled {
  if (knobs.settleRefusals) {
    knobs.settleRefusals -= 1;
    return refuse("STALE", "FAILED_PRECONDITION", READS_DIFFERENTLY);
  }
  const graph = tenantGraph(s.o.tenantId);
  const r = reviewOf(s.o.tenantId, load, reviewId);
  if (!r)
    return refuse(
      "NOT_FOUND",
      "NOT_FOUND",
      "review not found in the current load",
    );
  // A held claim names no type: the engine reads what it states from its
  // document. One held as conflicting with what its link holds is
  // settled so only on a link that holds one value (contract 4.14.0).
  if (
    text(r.reason) === "conflict" &&
    !holdsOne(
      ontologyVersion(s.o.id, currentLoadVersionId(s.o.id) || "")?.definition,
      text(r.suggested_link),
    )
  )
    return refuse(
      "INVALID",
      "FAILED_PRECONDITION",
      "this claim conflicts with a property of a fact the graph holds; only a conflict on a link that holds one value can be approved",
    );
  if (["low_confidence", "unverified", "conflict"].includes(text(r.reason))) {
    const read = (choice.release ?? choice.reject)?.statementHash;
    if (read === undefined)
      return refuse(
        "INVALID",
        "INVALID_ARGUMENT",
        "this review requires a release or a reject decision",
      );
    const docId = text(r.doc_id),
      claimKey = text(r.claim_key),
      link = text(r.suggested_link),
      stored = text(r.statement);
    if (!docId || !/^[0-9a-f]{64}$/.test(claimKey) || !link || !stored)
      return refuse(
        "INVALID",
        "FAILED_PRECONDITION",
        "this review is missing its identity; start a new load before settling it",
      );
    const statementHash = createHash("sha256")
      .update(`${link}\u001f${stored}`)
      .digest("hex");
    if (read !== statementHash)
      return refuse("STALE", "FAILED_PRECONDITION", READS_DIFFERENTLY);
    // The claim's decisions: at its place, under its key or of what was
    // read there under another (a rebuild moves keys), as the engine
    // binds a release from contract 4.14.0 and the backend keeps them.
    // One of its kind of what was read here stands, the first decided,
    // and takes the claim's key; every other gives way, and an approval
    // the load has not written leaves its list too.
    const claim = {
      docId,
      claimKey,
      claimSection: Number(r.section),
      claimStart: Number(r.start),
      claimEnd: Number(r.end),
    };
    const kind = choice.reject ? "reject" : "release";
    const elsewhere = expectOpen
      ? decidedElsewhere(s.o.id, user, {
          kind: "release",
          type: "",
          ...claim,
          statementHash,
        })
      : undefined;
    if (elsewhere) return elsewhere;
    const own = decisions.get(s.o.id) || [];
    const mine = own.filter(
      (
        d,
      ): d is Extract<FoundryReviewDecision, { kind: "release" | "reject" }> =>
        (d.kind === "release" || d.kind === "reject") &&
        d.docId === claim.docId &&
        d.claimSection === claim.claimSection &&
        d.claimStart === claim.claimStart &&
        d.claimEnd === claim.claimEnd &&
        (d.claimKey === claim.claimKey || d.statementHash === statementHash),
    );
    const same = mine.filter((d) => d.kind === kind);
    const stands =
      same
        .filter((d) => d.statementHash === statementHash)
        .sort(
          (a, b) =>
            (a.decidedAt ?? "").localeCompare(b.decidedAt ?? "") ||
            a.id.localeCompare(b.id),
        )[0] ?? same.find((d) => d.claimKey === claim.claimKey);
    for (const d of mine)
      if (d !== stands && d.kind === "release") forgetRelease(s.o.id, d.id);
    decisions.set(s.o.id, [
      ...own.filter((d) => !mine.some((m) => m.id === d.id)),
      ...(stands ? [{ ...stands, claimKey: claim.claimKey }] : []),
    ]);
    const { decision: saved } = save(
      s.o.id,
      { kind, type: "", ...claim, statementHash },
      user,
      draw,
    );
    if (saved.kind === "release") owePendingRelease(s.o.id, saved);
    // A decision of the random slice is a label of the claim too, with
    // the score its review was read at, unless this person re-checked
    // the claim: that word stands.
    const rechecked = (labels.get(s.o.id) || []).some(
      (l) =>
        l.drawn === "recheck" &&
        l.decidedByUserId === user &&
        l.docId === claim.docId &&
        l.claimSection === claim.claimSection &&
        l.claimStart === claim.claimStart &&
        l.claimEnd === claim.claimEnd &&
        l.claimKey === claim.claimKey,
    );
    if (draw === "random" && !rechecked)
      saveLabel(s.o.id, {
        id: id("label"),
        drawn: "random",
        ...claim,
        statementHash,
        link,
        ...(typeof r.confidence === "number"
          ? { confidence: r.confidence }
          : {}),
        verdict: kind === "release" ? "right" : "wrong",
        decisionId: saved.id,
        loadId: load,
        decidedByUserId: user,
        decidedAt: now(),
      });
    return { decision: { ...saved, applied: appliedOf(s.o.id, saved) } };
  }
  const type = text(r.type);
  if (!type)
    return refuse(
      "INVALID",
      "FAILED_PRECONDITION",
      "this review is missing its identity; start a new load before settling it",
    );
  const types = decisionTypes(
    ontologyVersion(s.o.id, currentLoadVersionId(s.o.id) || "")?.definition,
  );
  const t = types[type];
  if (!t)
    return refuse(
      "STALE",
      "FAILED_PRECONDITION",
      "the review type is not in the loaded version",
    );
  let decision: ReviewDecision;
  switch (text(r.reason)) {
    case "unresolved":
    case "ambiguous":
    case "collision":
    case "identifier_conflict":
    case "adjudicated":
    case "legal_form":
    case "part_name":
    case "own_name":
      if (!choice.resolve)
        return refuse(
          "INVALID",
          "INVALID_ARGUMENT",
          "this review requires a resolve decision",
        );
      decision = {
        kind: "resolve",
        type,
        docId: text(r.doc_id),
        normName: text(r.norm_name),
        ...(choice.resolve.entityKey === undefined
          ? {}
          : { entityKey: choice.resolve.entityKey }),
      };
      break;
    case "prop_conflict": {
      if (choice.prop === undefined)
        return refuse(
          "INVALID",
          "INVALID_ARGUMENT",
          "this review requires a prop decision",
        );
      const prop = text(r.prop);
      if (!(prop in t.props))
        return refuse(
          "STALE",
          "FAILED_PRECONDITION",
          "the property is not in the loaded version",
        );
      const value = decisionValue(t.props[prop]!, choice.prop);
      if (value === undefined)
        return refuse(
          "INVALID",
          "INVALID_ARGUMENT",
          "the chosen value does not match the property's type",
        );
      decision = {
        kind: "prop",
        type,
        entityKey: text(r.entity_key),
        prop,
        value,
      };
      break;
    }
    default:
      return refuse(
        "INVALID",
        "INVALID_ARGUMENT",
        "this review kind cannot be settled",
      );
  }
  if (
    decision.kind === "resolve"
      ? !decision.docId || !decision.normName
      : !decision.entityKey || !decision.prop
  )
    return refuse(
      "INVALID",
      "FAILED_PRECONDITION",
      "the review is missing its decision identity",
    );
  // The chosen entity, or a property's entity, must be in this load.
  const key = decision.entityKey;
  const identity = t.key.length ? "entity_key" : "norm_name";
  if (
    key !== undefined &&
    [...graph.nodes.values()].filter(
      (n) =>
        n.label === type &&
        n.props[identity] === key &&
        n.props[FOUNDRY_LOAD] === load,
    ).length !== 1
  )
    return refuse(
      "INVALID",
      "INVALID_ARGUMENT",
      "the chosen entity is not in this load",
    );
  if (expectOpen) {
    const elsewhere = decidedElsewhere(s.o.id, user, decision);
    if (elsewhere) return elsewhere;
  }
  if (
    knobs.valueDecisionsFull &&
    decision.kind === "prop" &&
    !(decisions.get(s.o.id) || []).some(
      (d) =>
        d.kind === "prop" &&
        d.type === decision.type &&
        d.entityKey === decision.entityKey &&
        d.prop === decision.prop,
    )
  )
    return refuse(
      "FULL",
      "FAILED_PRECONDITION",
      "this ontology holds 10000 value decisions, the most a load can be sent; remove one before deciding another",
    );
  // The backend checks again under the ontology's lock: a load of another
  // version may have become current since the review was read.
  if (!decisionFits({ ...decision, id: "" }, types))
    return refuse(
      "STALE",
      "FAILED_PRECONDITION",
      "the current load's version no longer has this review's type or property; reload the review and try again",
    );
  const { decision: stored } = save(s.o.id, decision, user, draw);
  if (stored.kind === "prop") owePendingValue(s.o.id, stored);
  // A name the load links to no one is settled in place; one it links
  // already waits for the next load, as the engine would say bound.
  if (
    stored.kind === "resolve" &&
    ["unresolved", "ambiguous", "collision", "identifier_conflict"].includes(
      text(r.reason),
    )
  )
    owePendingResolve(s.o.id, stored);
  const applied = appliedOf(s.o.id, stored);
  return { decision: applied ? { ...stored, applied } : stored };
}

const RESOLVE_REASONS = [
  "unresolved",
  "ambiguous",
  "collision",
  "identifier_conflict",
  "adjudicated",
  "legal_form",
  "part_name",
  "own_name",
];
const HELD_REASONS = ["low_confidence", "unverified", "conflict"];
const REVIEW_PAGE = 50;
const MAX_REVIEW_OFFSET = 10_000;

/**
 * One review of load `load`, as ListFoundryReviews names it
 * (backend/api/reviews.go foundryReviewToProto): what settles it as
 * SettleFoundryReview would, its span and values, and the entities it
 * concerns. Nothing of the record is trusted.
 */
function listedReview(
  node: number,
  r: Record<string, unknown>,
  graph: ReturnType<typeof tenantGraph>,
  ontologyId: string,
): FoundryReview {
  const candidates = Array.isArray(r.candidates)
    ? [
        ...new Set(
          r.candidates.filter(
            (c): c is string => typeof c === "string" && c !== "",
          ),
        ),
      ]
    : [];
  const span = [r.section, r.start, r.end].every(
    (n) => typeof n === "number" && Number.isFinite(n) && n >= 0,
  )
    ? {
        section: String(r.section),
        start: String(r.start),
        end: String(r.end),
      }
    : undefined;
  let valuesRaw: unknown = r.values;
  if (typeof r.values === "string") {
    try {
      valuesRaw = JSON.parse(r.values);
    } catch {
      valuesRaw = undefined;
    }
  }
  const values = (Array.isArray(valuesRaw) ? valuesRaw : []).flatMap(
    (q): NonNullable<FoundryReview["values"]> =>
      isRecord(q) && q.value !== undefined
        ? [
            {
              valueJson: JSON.stringify(q.value),
              ...(typeof q.doc_id === "string" && q.doc_id
                ? { docId: q.doc_id }
                : {}),
              ...(typeof q.quote === "string" && q.quote
                ? { quote: q.quote }
                : {}),
            },
          ]
        : [],
  );
  const confidence =
    typeof r.confidence === "number" && r.confidence >= 0 && r.confidence <= 1
      ? r.confidence
      : undefined;
  const link = text(r.suggested_link),
    statement = text(r.statement),
    statementHash =
      link && statement
        ? createHash("sha256").update(`${link}\u001f${statement}`).digest("hex")
        : undefined;
  const stale = "FOUNDRY_REVIEW_SETTLE_STALE" as const;
  let settle: FoundryReview["settle"];
  if (!text(r.review_key)) settle = stale;
  else if (RESOLVE_REASONS.includes(text(r.reason)))
    settle =
      text(r.type) && text(r.doc_id) && text(r.norm_name)
        ? "FOUNDRY_REVIEW_SETTLE_RESOLVE"
        : stale;
  else if (text(r.reason) === "prop_conflict")
    settle =
      text(r.type) && text(r.entity_key) && text(r.prop)
        ? "FOUNDRY_REVIEW_SETTLE_PROP"
        : stale;
  else if (text(r.reason) === "conflict" && !statement)
    settle = "FOUNDRY_REVIEW_SETTLE_UNSPECIFIED";
  else if (HELD_REASONS.includes(text(r.reason))) {
    settle =
      text(r.doc_id) && text(r.claim_key) && span && statementHash
        ? "FOUNDRY_REVIEW_SETTLE_RELEASE"
        : stale;
    if (
      settle === "FOUNDRY_REVIEW_SETTLE_RELEASE" &&
      text(r.reason) === "conflict" &&
      !holdsOne(
        ontologyVersion(ontologyId, currentLoadVersionId(ontologyId) || "")
          ?.definition,
        link,
      )
    )
      settle = "FOUNDRY_REVIEW_SETTLE_UNSPECIFIED";
  }
  const entities = (graph.outgoing.get(node) || []).flatMap((e) => {
    const edge = graph.edges.get(e),
      n = edge?.label === E.CONCERNS ? graph.nodes.get(edge.to) : undefined;
    if (!n || isFoundryLabel("node", n.label)) return [];
    const key = text(n.props.entity_key),
      norm = text(n.props.norm_name),
      name = text(n.props.name);
    return !!key === !!norm
      ? []
      : [
          {
            type: n.label,
            ...(key ? { entityKey: key } : { normName: norm }),
            ...(name ? { name } : {}),
          },
        ];
  });
  return {
    reviewKey: text(r.review_key),
    reason: text(r.reason),
    ...(settle && { settle }),
    ...(text(r.type) && { type: text(r.type) }),
    ...(text(r.doc_id) && { docId: text(r.doc_id) }),
    ...(text(r.quote) && { quote: text(r.quote) }),
    ...(span && { span }),
    ...(text(r.norm_name) && { normName: text(r.norm_name) }),
    ...(candidates.length && { candidates }),
    ...(text(r.entity_key) && { entityKey: text(r.entity_key) }),
    ...(text(r.prop) && { prop: text(r.prop) }),
    ...(values.length && { values }),
    ...(link && { link }),
    ...(statement && { statementJson: statement }),
    ...(statementHash && { statementHash }),
    ...(confidence !== undefined && { confidence }),
    ...(entities.length && { entities }),
  };
}

export const reviewRoutes: MockRoute[] = [
  {
    method: "GET",
    path: `${BASE}/reviews`,
    handle: (req) => {
      const s = ontologyOf(req, false);
      if (!isScope(s)) return s;
      const keys = req.query.getAll("reviewKeys"),
        token = req.query.get("pageToken") || "";
      if (keys.length > REVIEW_PAGE)
        return fail("INVALID_ARGUMENT", "review_keys names at most 50 reviews");
      if (keys.length && token)
        return fail(
          "INVALID_ARGUMENT",
          "review_keys and page_token can't be used together",
        );
      let offset = 0;
      if (token) {
        const at = token.indexOf(":"),
          tokenLoad = at > 0 ? token.slice(0, at) : "",
          off = at > 0 ? Number(token.slice(at + 1)) : NaN;
        if (
          !tokenLoad ||
          !Number.isInteger(off) ||
          off <= 0 ||
          off > MAX_REVIEW_OFFSET ||
          String(off) !== token.slice(at + 1)
        )
          return fail(
            "INVALID_ARGUMENT",
            "page_token is not one this list returned",
          );
        offset = off;
      }
      if (
        keys.some(
          (k) => !k || k.length > 256 || /[\u0000-\u001f\u007f]/.test(k),
        )
      )
        return fail("INVALID_ARGUMENT", "each review key is 1 to 256 bytes");
      const load = servableLoad(s.o.id)?.loadId;
      if (!load) return fail("FAILED_PRECONDITION", "the load is not ready");
      if (token && token.slice(0, token.indexOf(":")) !== load)
        return fail(
          "FAILED_PRECONDITION",
          "another load became current since the first page: list the reviews again",
        );
      const graph = tenantGraph(s.o.tenantId);
      const held = [...graph.nodes.values()].filter(
        (n) =>
          n.label === N.Review &&
          n.props[FOUNDRY_LOAD] === load &&
          (!keys.length || keys.includes(text(n.props.review_key))),
      );
      const end = keys.length ? held.length : offset + REVIEW_PAGE + 1;
      const page = held.slice(offset, end);
      const listed =
        keys.length || page.length <= REVIEW_PAGE
          ? page
          : page.slice(0, REVIEW_PAGE);
      const next =
        !keys.length &&
        page.length > REVIEW_PAGE &&
        offset + REVIEW_PAGE <= MAX_REVIEW_OFFSET
          ? `${load}:${offset + REVIEW_PAGE}`
          : "";
      return ok({
        loadId: load,
        reviews: listed.map((n) => listedReview(n.id, n.props, graph, s.o.id)),
        nextPageToken: next,
      } satisfies ListFoundryReviewsResponse);
    },
  },
  {
    method: "POST",
    path: `${BASE}/reviews/{reviewId}:settle`,
    handle: (req) => {
      const s = ontologyOf(req, true);
      if (!isScope(s)) return s;
      const choice: unknown = req.body?.decision;
      if (!valid(choice))
        return fail(
          "INVALID_ARGUMENT",
          "choose a candidate, not in data, or a property value",
        );
      const drawn: unknown = req.body?.drawn;
      if (
        drawn !== undefined &&
        drawn !== "" &&
        drawn !== "ranked" &&
        drawn !== "random"
      )
        return fail(
          "INVALID_ARGUMENT",
          `drawn must be ranked or random, not "${String(drawn)}"`,
        );
      const load = currentLoadId(s.o.id);
      if (!load)
        return fail(
          "FAILED_PRECONDITION",
          "load the ontology before settling a review",
        );
      const out = settleOne(
        s,
        load,
        req.params.reviewId!,
        choice,
        req.principal.user.id,
        drawn || undefined,
        false,
      );
      return "refused" in out
        ? fail(out.refused.code, out.refused.message)
        : ok(out satisfies ReviewDecisionResponse);
    },
  },
  {
    method: "POST",
    path: `${BASE}/reviews:batchSettle`,
    handle: (req) => {
      const s = ontologyOf(req, true);
      if (!isScope(s)) return s;
      const body = (req.body || {}) as Partial<BatchSettleReviewsRequest>;
      const items: unknown = body.items;
      if (!Array.isArray(items) || !items.length || items.length > 100)
        return fail("INVALID_ARGUMENT", "items holds 1 to 100 reviews");
      if (
        items.some(
          (it) =>
            !isRecord(it) ||
            typeof it.reviewId !== "string" ||
            !it.reviewId ||
            it.reviewId.length > 256 ||
            !valid(it.decision),
        )
      )
        return fail(
          "INVALID_ARGUMENT",
          "each item has a review_id of 1 to 256 characters and a decision",
        );
      if (typeof body.loadId !== "string" || !body.loadId)
        return fail("INVALID_ARGUMENT", "load_id is required");
      const load = currentLoadId(s.o.id);
      if (!load)
        return fail(
          "FAILED_PRECONDITION",
          "load the ontology before settling a review",
        );
      if (load !== body.loadId)
        return fail(
          "FAILED_PRECONDITION",
          "another load became current: read the cards again",
        );
      const list = items as FoundryReviewSettleItem[];
      // Two items deciding one thing refuse the batch: the last would win.
      const keys = list.flatMap((it) => {
        const k = settleKey(reviewOf(s.o.tenantId, load, it.reviewId));
        return k ? [k] : [];
      });
      if (new Set(keys).size !== keys.length)
        return fail(
          "INVALID_ARGUMENT",
          "two items decide the same review; send one",
        );
      const results = list.map((it): FoundryReviewSettleResult => {
        const out = settleOne(
          s,
          load,
          it.reviewId,
          it.decision,
          req.principal.user.id,
          "ranked",
          !!body.expectOpen,
        );
        return "refused" in out
          ? {
              reviewId: it.reviewId,
              refused: {
                reason: `FOUNDRY_REVIEW_SETTLE_REFUSAL_REASON_${out.refused.reason}`,
                message: out.refused.message,
                ...(out.refused.decided && { decided: out.refused.decided }),
              },
            }
          : { reviewId: it.reviewId, decision: out.decision };
      });
      return ok({ results } satisfies BatchSettleReviewsResponse);
    },
  },
  {
    method: "GET",
    path: `${BASE}/review-decisions`,
    handle: (req) => {
      const s = ontologyOf(req, false);
      if (!isScope(s)) return s;
      const token = req.query.get("pageToken") || "",
        ids = req.query.getAll("ids");
      if (token.length > 26)
        return fail("INVALID_ARGUMENT", "invalid page_token");
      if (ids.length > 100)
        return fail("INVALID_ARGUMENT", "ids names at most 100 decisions");
      if (ids.length && token)
        return fail(
          "INVALID_ARGUMENT",
          "ids and page_token can't be used together",
        );
      if (ids.some((i) => !i || i.length > 26))
        return fail("INVALID_ARGUMENT", "an id is 1 to 26 characters");
      // Approvals whose job's step has passed are applied by now.
      advanceLoads(s.o.id);
      // Keyset paging: every decision after the token's id, and, for a
      // client that asks, the current load's withdraws, approvals taken back
      // from it (a client before them gets none, as the backend's does). By
      // id, only those named, in one page: one missing was removed, or
      // replaced by a new decision under a new id.
      const listed = [
        ...(decisions.get(s.o.id) || []),
        ...(req.query.get("includeWithdraws") === "true"
          ? currentWithdraws(s.o.id)
          : []),
      ].filter((d) => !ids.length || ids.includes(d.id));
      const after = listed
        .filter((d) => d.id > token)
        .toSorted((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
      const page = ids.length ? after : after.slice(0, PAGE);
      return ok({
        decisions: page.map((d) => {
          const applied = appliedOf(s.o.id, d);
          return applied ? { ...d, applied } : d;
        }),
        nextPageToken: page.length < after.length ? page.at(-1)!.id : "",
      } satisfies ListReviewDecisionsResponse);
    },
  },
  {
    method: "DELETE",
    path: `${BASE}/review-decisions/{id}`,
    handle: (req) => {
      const s = ontologyOf(req, true);
      if (!isScope(s)) return s;
      const own = decisions.get(s.o.id) || [];
      if (!own.some((d) => d.id === req.params.id))
        return fail("NOT_FOUND", "review decision not found");
      // One the current load has not written is taken back from it too, and
      // a chosen value from every load that holds it.
      forgetRelease(s.o.id, req.params.id!);
      forgetValue(s.o.id, req.params.id!);
      forgetResolve(s.o.id, req.params.id!);
      decisions.set(
        s.o.id,
        own.filter((d) => d.id !== req.params.id),
      );
      return ok();
    },
  },
  {
    method: "POST",
    path: `${BASE}/review-labels`,
    handle: (req) => {
      const s = ontologyOf(req, true);
      if (!isScope(s)) return s;
      const b = isRecord(req.body) ? req.body : {};
      const user = req.principal.user.id;
      if (b.verdict !== "right" && b.verdict !== "wrong")
        return fail("INVALID_ARGUMENT", "verdict must be right or wrong");
      if (b.drawn !== "random" && b.drawn !== "recheck")
        return fail("INVALID_ARGUMENT", "drawn must be random or recheck");
      const load = currentLoadId(s.o.id);
      if (!load)
        return fail(
          "FAILED_PRECONDITION",
          "load the ontology before labelling a claim",
        );
      const subjects = ["fact", "reviewId", "decisionId", "labelId"].filter(
        (k) => b[k] !== undefined,
      );
      if (subjects.length !== 1)
        return fail(
          "INVALID_ARGUMENT",
          "a label is of a fact, a held claim, a decision or a label",
        );
      const subject = subjects[0]!;
      // A draw is of a claim the load holds; a re-check of another's word.
      const random = b.drawn === "random";
      if (random !== (subject === "fact" || subject === "reviewId"))
        return fail(
          "INVALID_ARGUMENT",
          random
            ? "a decision or a label is re-checked, never drawn"
            : "a claim the load holds is labelled when drawn at random",
        );
      const base = {
        id: id("label"),
        drawn: b.drawn,
        verdict: b.verdict,
        loadId: load,
        decidedByUserId: user,
        decidedAt: now(),
      } as const;
      const graph = tenantGraph(s.o.tenantId);
      const own = labels.get(s.o.id) || [];
      let label: FoundryReviewLabel;
      if (subject === "fact") {
        const f = isRecord(b.fact) ? b.fact : {};
        const [section, start, end] = [f.section ?? 0, f.start ?? 0, f.end];
        if (
          typeof f.docId !== "string" ||
          !f.docId ||
          typeof f.factKey !== "string" ||
          !f.factKey ||
          f.factKey.length > 128 ||
          ![section, start, end].every(
            (n) => typeof n === "number" && Number.isSafeInteger(n) && n >= 0,
          ) ||
          (start as number) >= (end as number)
        )
          return fail(
            "INVALID_ARGUMENT",
            "a fact is its document, section, byte range and fact key",
          );
        // The quote as the current load holds it: its link and score.
        const quote = [...graph.nodes.values()].find((n) => {
          if (
            n.label !== N.Evidence ||
            n.props[FOUNDRY_LOAD] !== load ||
            n.props.fact_key !== f.factKey ||
            n.props.doc_id !== f.docId ||
            n.props.start !== start ||
            n.props.end !== end
          )
            return false;
          const at = (graph.outgoing.get(n.id) || [])
            .map((e) => graph.edges.get(e)!)
            .find((e) => e.label === E.FROM_SECTION)?.to;
          return (
            at !== undefined && graph.nodes.get(at)?.props.ordinal === section
          );
        });
        if (!quote || typeof quote.props.link !== "string")
          return fail(
            "NOT_FOUND",
            "the current load holds no such quote of the fact",
          );
        label = {
          ...base,
          docId: f.docId,
          claimSection: section as number,
          claimStart: start as number,
          claimEnd: end as number,
          factKey: f.factKey,
          link: quote.props.link,
          ...(typeof quote.props.confidence === "number"
            ? { confidence: quote.props.confidence }
            : {}),
        };
      } else if (subject === "reviewId") {
        const found = [...graph.nodes.values()].filter(
          (n) =>
            n.label === N.Review &&
            n.props.review_key === b.reviewId &&
            n.props[FOUNDRY_LOAD] === load,
        );
        if (found.length !== 1)
          return fail("NOT_FOUND", "review not found in the current load");
        const r = found[0]!.props;
        if (
          !["low_confidence", "unverified", "conflict"].includes(text(r.reason))
        )
          return fail(
            "FAILED_PRECONDITION",
            "only a held claim is labelled so",
          );
        const link = text(r.suggested_link),
          stored = text(r.statement);
        if (!text(r.doc_id) || !link || !stored)
          return fail(
            "FAILED_PRECONDITION",
            "this review is missing its identity; start a new load before labelling it",
          );
        label = {
          ...base,
          docId: text(r.doc_id),
          claimSection: Number(r.section),
          claimStart: Number(r.start),
          claimEnd: Number(r.end),
          claimKey: text(r.claim_key),
          statementHash: createHash("sha256")
            .update(`${link}\u001f${stored}`)
            .digest("hex"),
          link,
          ...(typeof r.confidence === "number"
            ? { confidence: r.confidence }
            : {}),
        };
      } else if (subject === "decisionId") {
        const d = (decisions.get(s.o.id) || []).find(
          (d) => d.id === b.decisionId,
        );
        if (!d) return fail("NOT_FOUND", "review decision not found");
        if (d.kind !== "release" && d.kind !== "reject")
          return fail(
            "FAILED_PRECONDITION",
            "only a decision on a held claim is re-checked",
          );
        if (d.decidedByUserId === user)
          return fail(
            "FAILED_PRECONDITION",
            "a re-check is another person's word, not the decision's own",
          );
        const random = own.find(
          (l) => l.decisionId === d.id && l.drawn === "random",
        );
        label = {
          ...base,
          docId: d.docId,
          claimSection: d.claimSection,
          claimStart: d.claimStart,
          claimEnd: d.claimEnd,
          claimKey: d.claimKey,
          statementHash: d.statementHash,
          decisionId: d.id,
          against: d.kind === "release" ? "right" : "wrong",
          ...(random?.link ? { link: random.link } : {}),
          ...(random?.confidence !== undefined
            ? { confidence: random.confidence }
            : {}),
        };
      } else {
        const l = own.find((l) => l.id === b.labelId);
        if (!l) return fail("NOT_FOUND", "review label not found");
        if (l.drawn !== "random")
          return fail(
            "FAILED_PRECONDITION",
            "only a label drawn at random is re-checked",
          );
        if (l.decidedByUserId === user)
          return fail(
            "FAILED_PRECONDITION",
            "a re-check is another person's word, not the label's own",
          );
        label = {
          ...base,
          docId: l.docId,
          claimSection: l.claimSection,
          claimStart: l.claimStart,
          claimEnd: l.claimEnd,
          ...(l.claimKey
            ? { claimKey: l.claimKey, statementHash: l.statementHash }
            : { factKey: l.factKey }),
          ...(l.link ? { link: l.link } : {}),
          ...(l.confidence !== undefined ? { confidence: l.confidence } : {}),
          against: l.verdict,
        };
      }
      // One label per person and claim: neither kind replaces the other.
      const other = own.find(
        (l) =>
          labelClaim(l) === labelClaim(label) &&
          l.decidedByUserId === user &&
          l.drawn !== label.drawn,
      );
      if (other)
        return fail(
          "FAILED_PRECONDITION",
          other.drawn === "random"
            ? "you have labelled this claim already; a re-check is another person's"
            : "you have re-checked this claim; that word stands",
        );
      return ok({
        label: saveLabel(s.o.id, label),
      } satisfies ReviewLabelResponse);
    },
  },
  {
    method: "GET",
    path: `${BASE}/review-labels`,
    handle: (req) => {
      const s = ontologyOf(req, false);
      if (!isScope(s)) return s;
      const token = req.query.get("pageToken") || "";
      if (token.length > 26)
        return fail("INVALID_ARGUMENT", "invalid page_token");
      const after = ontologyLabels(s.o.id, req.principal.user.id)
        .filter((l) => l.id > token)
        .toSorted((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
      const page = after.slice(0, PAGE);
      return ok({
        labels: page,
        nextPageToken: after.length > PAGE ? page.at(-1)!.id : "",
      } satisfies ListReviewLabelsResponse);
    },
  },
];
