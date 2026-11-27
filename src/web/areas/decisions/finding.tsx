import "../ontology/ontology.css";
import "./decisions.css";
import { useEffect, useMemo, useRef, useState } from "react";
import { useParams, useSearchParams } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Ban,
  Check,
  CircleAlert,
  MessageCircle,
  MessageSquarePlus,
  RefreshCw,
  Undo2,
  Scale,
} from "lucide-react";
import { FOUNDER } from "../../../shared/deployment";
import {
  Button,
  ButtonLink,
  Dialog,
  EmptyState,
  Page,
  PageHeader,
  SkeletonText,
  Tag,
  formatDate,
  formatRelative,
  plural,
} from "../../kit";
import { ApiError } from "../../api";
import { paths } from "../../paths";
import { useShell } from "../../shell/context";
import { canManage, useWorkspace } from "../../ui";
import { trackEvent } from "../../analytics";
import { entityId } from "../explore/model";
import { Callout } from "../ontology/parts";
import { useOntology } from "../ontology/scope";
import {
  acceptFinding,
  acknowledgeFinding,
  checkFinding,
  dismissFinding,
  findingQueries,
  findingsKey,
  FindingsParseError,
  restoreFinding,
} from "./api";
import { AddToDashboard } from "./add-to-dashboard";
import { Flips } from "./flips";
import {
  ACTION_LABELS,
  KIND_LABELS,
  LEAD_DISMISSALS,
  MODEL_JUDGEMENT,
  STALE_TEXT,
  claimEvidence,
  failureText,
  findingTags,
  findingTitle,
  parseProof,
  statusLabel,
  tabOf,
  type Check as CheckResult,
  type DismissReason,
  type Evidence,
  type Finding,
  type Option,
  type Proof,
} from "./model";
import {
  EntityLink,
  EvidenceCard,
  Provenance,
  ProofGone,
  WhySection,
  Words,
  evidenceDomId,
  measuredText,
  useFindingView,
  whyChains,
  type FindingView,
} from "./proof";

// A finding's page (/decisions/:ontologyId/:fingerprint): its words with
// every value a chip to the evidence it comes from; by kind, what it says
// (a decision's action, options and what would flip it; a lead's "Why it
// fits" and "Why it was missed"; a change's before and after; an emerging
// pattern's history); the evidence as the Analyst draws an answer; why a
// derived claim holds and where the data came from; and what a person may do
// (Re-check, Acknowledge, Accept, Dismiss with a 5 s Undo, Restore).
// Model-written words (an option's label and cost, the tradeoff) are shown
// as text, tagged "Model’s judgement, not proven"; no number or name is
// taken from them.

/** How long a dismissal waits for an Undo before it is sent. */
export const UNDO_MS = 5000;

export function FindingPage() {
  const { fingerprint = "" } = useParams();
  const { id: ws } = useWorkspace(),
    { id: o } = useOntology();
  const [params] = useSearchParams();
  const q = useQuery(findingQueries.get(ws, o, fingerprint));
  const back = paths.ontologyDecisions(o, {
    tab: tabOf(params.get("tab")),
    goalId: params.get("goal") || undefined,
    dismissed: params.get("dismissed") === "1",
  });
  if (q.isPending)
    return (
      <Page>
        <SkeletonText lines={6} />
      </Page>
    );
  if (!q.data)
    return (
      <Page width="narrow">
        <EmptyState
          icon={Scale}
          title={
            q.error instanceof ApiError && q.error.status === 404
              ? "This finding isn’t here"
              : q.error instanceof FindingsParseError
                ? "Couldn’t read this finding"
                : "Couldn’t load this finding"
          }
          text={
            q.error instanceof ApiError && q.error.status === 404
              ? "It may be gone, or hidden from you: a finding shows only when everything it rests on is shared with you."
              : q.error instanceof FindingsParseError
                ? failureText(q.error.failure)
                : q.error?.message
          }
          action={
            <span className="on-card-actions">
              <ButtonLink to={back}>Back to decisions</ButtonLink>
              {!(q.error instanceof ApiError && q.error.status === 404) && (
                <Button onClick={() => void q.refetch()}>Retry</Button>
              )}
            </span>
          }
        />
      </Page>
    );
  return <FindingBody key={fingerprint} finding={q.data} back={back} />;
}

type Pending = { reason?: DismissReason };

function FindingBody({ finding: f, back }: { finding: Finding; back: string }) {
  const { id: ws, role, notify } = useWorkspace(),
    { id: o } = useOntology(),
    qc = useQueryClient(),
    shell = useShell();
  const manage = canManage(role);
  const view = useFindingView(f);
  const fingerprint = f.base.fingerprint;
  const [focused, setFocused] = useState<string | null>(null),
    [busy, setBusy] = useState<string | null>(null),
    [error, setError] = useState(""),
    [check, setCheck] = useState<{
      prior: Finding;
      result: CheckResult;
    } | null>(null),
    [asking, setAsking] = useState(false),
    [pending, setPending] = useState<Pending | null>(null);

  useEffect(() => {
    trackEvent("finding_viewed", {
      kind: f.kind,
      family: f.base.family,
      status: f.base.status.kind,
    });
    // Once per finding opened.
  }, [fingerprint]);

  const proof = useMemo(() => {
    const p = f.base.proof;
    return p.kind === "absent"
      ? undefined
      : parseProof(p.json, p.kind === "expired");
  }, [f.base.proof]);
  const parsed: Proof | undefined = proof?.ok ? proof.value : undefined;

  // Reads of a finding are refreshed when something changes it.
  const keep = (next: Finding) => {
    // A re-check's or a decision's answer may carry no proof: keep the one read.
    const keepProof =
      next.base.proof.kind === "absent" &&
      next.base.status.kind !== "dismissed";
    qc.setQueryData(
      findingQueries.get(ws, o, fingerprint).queryKey,
      keepProof
        ? { ...next, base: { ...next.base, proof: f.base.proof } }
        : next,
    );
    void qc.invalidateQueries({
      queryKey: findingsKey(ws, o),
      predicate: (x) => x.queryKey[4] === "list",
    });
    void qc.invalidateQueries({ queryKey: [ws, "findings-summary"] });
  };
  const run = async <T,>(
    what: string,
    act: () => Promise<T>,
    then: (r: T) => void,
  ) => {
    setBusy(what);
    setError("");
    try {
      then(await act());
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(null);
    }
  };

  // A dismissal waits UNDO_MS for an Undo and is sent when it passes, or
  // when the page is left.
  const sent = useRef<Pending | null>(null);
  const timer = useRef<number | undefined>(undefined);
  const latest = useRef({ f, ws, o });
  latest.current = { f, ws, o };
  const flush = async () => {
    const p = sent.current;
    if (!p) return;
    sent.current = null;
    window.clearTimeout(timer.current);
    const { f: cur, ws: w, o: oid } = latest.current;
    try {
      const next = await dismissFinding(w, oid, cur, p.reason);
      qc.setQueryData(findingQueries.get(w, oid, fingerprint).queryKey, next);
      void qc.invalidateQueries({
        queryKey: findingsKey(w, oid),
        predicate: (x) => x.queryKey[4] === "list",
      });
      void qc.invalidateQueries({ queryKey: [w, "findings-summary"] });
    } catch (e) {
      setError((e as Error).message);
      notify((e as Error).message, true);
    } finally {
      setPending(null);
    }
  };
  useEffect(
    () => () => {
      window.clearTimeout(timer.current);
      if (sent.current) void flush();
    },
    [],
  );
  const dismiss = (reason?: DismissReason) => {
    sent.current = { reason };
    setPending({ reason });
    timer.current = window.setTimeout(() => void flush(), UNDO_MS);
  };
  const undo = () => {
    window.clearTimeout(timer.current);
    sent.current = null;
    setPending(null);
  };

  const show = (id: string) => {
    setFocused(id);
    requestAnimationFrame(() =>
      document
        .getElementById(evidenceDomId(id))
        ?.scrollIntoView({ block: "nearest", behavior: "smooth" }),
    );
  };

  const status = f.base.status;
  const open =
    status.kind === "new" ||
    status.kind === "acknowledged" ||
    status.kind === "accepted";
  const canAck =
    manage && !pending && status.kind === "new" && f.kind !== "decision";
  const canAccept =
    manage &&
    !pending &&
    f.kind === "decision" &&
    (status.kind === "new" || status.kind === "acknowledged");
  const canDismiss = manage && !pending && (open || status.kind === "stale");
  const canRestore = manage && !pending && status.kind === "dismissed";
  const title = findingTitle(f);
  // A lead is about its subject first, then the entities its evidence names.
  const about =
    f.kind === "lead"
      ? [
          f.subject,
          ...f.base.targets.filter(
            (t) => t.type !== f.subject.type || t.id !== f.subject.id,
          ),
        ]
      : f.base.targets;

  // Evidence by where it is shown: each once, those the Why and Where it
  // comes from sections draw left to their sections.
  const shown = new Set<string>();
  if (parsed) {
    for (const w of whyChains(parsed)) shown.add(w.evidence);
    for (const p of parsed.provenance) shown.add(p);
  }
  const take = (ev: Evidence[]) =>
    ev.filter((e) => !shown.has(e.id) && !!shown.add(e.id));
  const cards = (ev: Evidence[]) =>
    ev.map((e) => (
      <EvidenceCard key={e.id} ev={e} view={view} focused={focused === e.id} />
    ));
  const byClaims = (ids: readonly string[]) =>
    parsed ? take(claimEvidence(parsed, ids)) : [];
  const section = (heading: string, ev: Evidence[], note?: string) =>
    ev.length || note ? (
      <section className="dd-section" aria-label={heading} key={heading}>
        <h3>{heading}</h3>
        {note && <p className="on-muted">{note}</p>}
        {cards(ev)}
      </section>
    ) : null;

  const sections = (() => {
    switch (f.kind) {
      case "insight":
        return [section("What it rests on", byClaims(f.claims))];
      case "change": {
        const get = (id: string) => parsed?.evidence.find((e) => e.id === id);
        const before = get(f.before),
          after = get(f.after);
        const pair = [before, after].filter(
          (e): e is Evidence => !!e && take([e]).length > 0,
        );
        return [
          pair.length ? (
            <section
              className="dd-section"
              aria-label="Before and after"
              key="pair"
            >
              <h3>Before and after</h3>
              <p className="on-muted">
                {f.dir === "up" ? "Up" : "Down"} since the load it was recorded
                on.
              </p>
              <div className="dd-pair">{cards(pair)}</div>
            </section>
          ) : null,
          section("What it rests on", byClaims(f.claims)),
        ];
      }
      case "decision":
        return [
          <Flips
            key="flips"
            finding={f}
            proof={parsed}
            view={view}
            onShow={show}
          />,
          section("What it rests on", byClaims(f.restsOn)),
          // The impact reads of its verified flips.
          section(
            "What removing a fact does",
            take(
              f.flips.flatMap((x) =>
                x.kind === "verified" && parsed
                  ? parsed.evidence.filter((e) => e.id === x.impact)
                  : [],
              ),
            ),
          ),
        ];
      case "lead":
        return [
          section("Why it fits", byClaims(f.match)),
          section(
            "Why it was missed",
            byClaims([...f.gap, ...(f.success ? [f.success] : [])]),
            f.success
              ? undefined
              : "Not pursued: no later success is recorded.",
          ),
        ];
      case "emerging":
        return [
          <p className="dd-since" key="since">
            Since {formatDate(f.since, false)}, over {plural(f.loads, "load")}.{" "}
            {f.dir === "up" ? "Rising." : "Falling."}
          </p>,
          section("How it moved", byClaims(f.claims)),
        ];
    }
  })();
  const rest = parsed ? take(parsed.evidence) : [];

  const askTarget = f.kind === "lead" ? f.subject : f.base.targets[0];
  const keyed = askTarget
    ? view.refView.naming.types.get(askTarget.type)?.key.length
    : undefined;
  const askLink = askTarget
    ? paths.ask(o, {
        new: true,
        about:
          view.name({ type: askTarget.type, id: askTarget.id }) ||
          askTarget.label ||
          askTarget.id,
        focus: entityId(
          keyed === 0
            ? { type: askTarget.type, name: askTarget.id }
            : { type: askTarget.type, key: askTarget.id },
        ),
      })
    : paths.ask(o, { new: true, about: title.slice(0, 200) });

  const evidenceForDashboard = parsed
    ? parsed.evidence.filter((e) => e.at.k === "live" || e.at.k === "recorded")
    : [];

  return (
    <Page>
      <PageHeader
        breadcrumbs={[
          { label: "Decisions", to: back },
          { label: KIND_LABELS[f.kind] },
        ]}
        title={KIND_LABELS[f.kind]}
        documentTitle={`${KIND_LABELS[f.kind]} · Decisions`}
        meta={
          <>
            <Tag
              tone={
                status.kind === "stale"
                  ? "warning"
                  : status.kind === "new"
                    ? "accent"
                    : "neutral"
              }
            >
              {statusLabel(f)}
            </Tag>
            {findingTags(f).map((t) => (
              <Tag
                key={t.id}
                tone={t.id === "challenged" ? "warning" : "neutral"}
              >
                {t.label}
              </Tag>
            ))}
            <span>{measuredText(f)}</span>
          </>
        }
        actions={
          <>
            <ButtonLink icon={MessageSquarePlus} to={askLink}>
              Ask about this
            </ButtonLink>
            {FOUNDER && shell.assistant.available && (
              <Button
                icon={MessageCircle}
                onClick={() =>
                  shell.assistant.compose(
                    "What should I know about this finding, and what should I do about it?",
                    "button",
                  )
                }
              >
                Discuss with Founder
              </Button>
            )}
            <AddToDashboard evidence={evidenceForDashboard} title={title} />
          </>
        }
      />
      {pending && (
        <Callout
          icon={Ban}
          title="Dismissed"
          text={`It goes from the list in ${UNDO_MS / 1000} seconds unless you undo it.`}
          action={
            <Button icon={Undo2} onClick={undo}>
              Undo
            </Button>
          }
          live
        />
      )}
      <p className="dd-words" aria-label="What it says">
        <Words segments={f.base.segments} proof={parsed} onShow={show} />
      </p>
      {about.length > 0 && (
        <p className="dd-targets">
          About{" "}
          {about.map((t, i) => (
            <span key={`${t.type}:${t.id}`}>
              {i > 0 && ", "}
              <EntityLink entity={t} view={view} />
            </span>
          ))}
        </p>
      )}
      {status.kind === "stale" && (
        <Callout
          icon={CircleAlert}
          tone="muted"
          title={statusLabel(f)}
          text={
            <>
              {STALE_TEXT[status.reason]}{" "}
              {status.at && `(${formatRelative(status.at)}.)`}
              {Object.keys(status.detail).length > 0 && (
                <span className="dd-detail">
                  {Object.entries(status.detail).map(([k, v]) => (
                    <span key={k}>
                      {" "}
                      {k}: {v}
                    </span>
                  ))}
                </span>
              )}
            </>
          }
        />
      )}
      {error && (
        <p role="alert" className="hf-form-error">
          {error}
        </p>
      )}
      {check && <CheckPanel prior={check.prior} result={check.result} />}
      {f.kind === "decision" && (
        <Decision
          f={f}
          view={view}
          canAccept={canAccept}
          busy={busy}
          onAccept={(opt) =>
            void run(
              `accept:${opt.id}`,
              () => acceptFinding(ws, o, f, opt.id),
              keep,
            )
          }
        />
      )}
      {proof && !proof.ok && (
        <Callout
          icon={CircleAlert}
          tone="danger"
          title="Couldn’t read its proof"
          text={failureText(proof.failure)}
        />
      )}
      {f.base.proof.kind === "absent" && status.kind === "dismissed" && (
        <ProofGone expired={false} />
      )}
      {f.base.proof.kind === "expired" && <ProofGone expired />}
      {sections}
      {parsed && <WhySection proof={parsed} view={view} />}
      {parsed && <Provenance proof={parsed} />}
      {rest.length > 0 && (
        <section className="dd-section" aria-label="More evidence">
          <h3>More evidence</h3>
          {cards(rest)}
        </section>
      )}
      <Notes f={f} parsed={parsed} />
      <div className="dd-bar" role="group" aria-label="What to do">
        {f.base.proof.kind === "present" && (
          <Button
            icon={RefreshCw}
            pending={busy === "check"}
            disabled={!!busy || !!pending}
            onClick={() =>
              void run(
                "check",
                () => checkFinding(ws, o, f),
                (r) => {
                  setCheck({ prior: f, result: r });
                  keep(r.finding);
                },
              )
            }
          >
            Re-check
          </Button>
        )}
        {canAck && (
          <Button
            icon={Check}
            pending={busy === "ack"}
            disabled={!!busy}
            onClick={() =>
              void run("ack", () => acknowledgeFinding(ws, o, f), keep)
            }
          >
            {f.kind === "lead" ? "Following up" : "Acknowledge"}
          </Button>
        )}
        {canDismiss && (
          <Button
            icon={Ban}
            disabled={!!busy}
            onClick={() => (f.kind === "lead" ? setAsking(true) : dismiss())}
          >
            Dismiss
          </Button>
        )}
        {canRestore && (
          <Button
            icon={Undo2}
            pending={busy === "restore"}
            disabled={!!busy}
            onClick={() =>
              void run(
                "restore",
                () => restoreFinding(ws, o, f),
                (r) => {
                  if (r) keep(r);
                  else {
                    void qc.invalidateQueries({ queryKey: findingsKey(ws, o) });
                    void qc.invalidateQueries({
                      queryKey: [ws, "findings-summary"],
                    });
                    notify("Restored: its next pass finds it again.");
                  }
                },
              )
            }
          >
            Restore
          </Button>
        )}
        {!manage && (
          <small className="on-muted">
            An owner or admin decides what to do with a finding.
          </small>
        )}
      </div>
      {asking && f.kind === "lead" && (
        <DismissLead
          onClose={() => setAsking(false)}
          onPick={(reason) => {
            setAsking(false);
            dismiss(reason);
          }}
        />
      )}
    </Page>
  );
}

/** The stored words against what a re-check reads now. */
function CheckPanel({
  prior,
  result,
}: {
  prior: Finding;
  result: CheckResult;
}) {
  const same = findingTitle(prior) === findingTitle(result.finding);
  return (
    <Callout
      icon={result.holds ? Check : CircleAlert}
      tone={result.holds ? undefined : "danger"}
      title={result.holds ? "Still holds" : "No longer holds"}
      text={
        result.holds && same
          ? "Every claim held when it was re-read, with the same numbers."
          : undefined
      }
    >
      {!(result.holds && same) && (
        <dl className="dd-check">
          <dt>Stored</dt>
          <dd>
            <Words segments={prior.base.segments} />
          </dd>
          <dt>Now</dt>
          <dd>
            <Words segments={result.finding.base.segments} />
          </dd>
          {result.changes.length > 0 && (
            <>
              <dt>What moved</dt>
              <dd>
                <Words segments={result.changes} />
              </dd>
            </>
          )}
        </dl>
      )}
    </Callout>
  );
}

/** A decision's action, options (the model's judgement, tagged) and tradeoff. */
function Decision({
  f,
  view,
  canAccept,
  busy,
  onAccept,
}: {
  f: Finding & { kind: "decision" };
  view: FindingView;
  canAccept: boolean;
  busy: string | null;
  onAccept: (o: Option) => void;
}) {
  const status = f.base.status;
  const accepted = status.kind === "accepted" ? status.optionId : undefined;
  return (
    <section className="dd-section" aria-label="The decision">
      <h3>
        {ACTION_LABELS[f.action.kind]}
        {f.action.targets.length > 0 && ": "}
        {f.action.targets.map((t, i) => (
          <span key={`${t.type}:${t.id}`}>
            {i > 0 && ", "}
            <EntityLink entity={t} view={view} />
          </span>
        ))}
      </h3>
      <ul className="dd-options" aria-label="Options">
        {f.options.map((opt) => (
          <li
            key={opt.id}
            className={
              opt.id === accepted ? "dd-option is-accepted" : "dd-option"
            }
          >
            <div>
              {opt.doNothing ? (
                <strong>Do nothing</strong>
              ) : (
                <>
                  <strong>{opt.label}</strong>
                  <Tag>{MODEL_JUDGEMENT}</Tag>
                  {opt.cost && <p className="on-muted">Cost: {opt.cost}</p>}
                </>
              )}
              {opt.id === accepted && <Tag tone="success">Accepted</Tag>}
            </div>
            {canAccept && (
              <Button
                size="sm"
                variant={opt.doNothing ? "secondary" : "primary"}
                pending={busy === `accept:${opt.id}`}
                disabled={!!busy}
                onClick={() => onAccept(opt)}
                aria-label={`Accept: ${opt.doNothing ? "do nothing" : opt.label}`}
              >
                Accept
              </Button>
            )}
          </li>
        ))}
      </ul>
      {f.tradeoff && (
        <p className="dd-tradeoff">
          <Tag>{MODEL_JUDGEMENT}</Tag> {f.tradeoff}
        </p>
      )}
    </section>
  );
}

/** What the page can say of how complete a finding is. */
function Notes({ f, parsed }: { f: Finding; parsed?: Proof }) {
  const { id: o } = useOntology();
  const unfilled = parsed?.evidence.some((e) => e.unfilled);
  const breaks = f.base.family === "breaks";
  if (!unfilled && !breaks && f.base.tab !== "health") return null;
  return (
    <section className="dd-section" aria-label="Coverage notes">
      <h3>Notes</h3>
      <ul className="dd-notes">
        {unfilled && (
          <li>
            A rule here read a field few or none of its entities have, so the
            answer holds because it is empty; no claim rests on it.
          </li>
        )}
        {breaks && f.base.loadId && (
          <li>
            <ButtonLink size="sm" to={paths.loadRuleBreaks(o, f.base.loadId)}>
              See the rule breaks
            </ButtonLink>
          </li>
        )}
        {f.base.tab === "health" && (
          <li>
            <ButtonLink size="sm" to={paths.review(o)}>
              Open Review
            </ButtonLink>
          </li>
        )}
      </ul>
    </section>
  );
}

/** The reason a lead is dismissed with. */
function DismissLead({
  onClose,
  onPick,
}: {
  onClose: () => void;
  onPick: (r: DismissReason) => void;
}) {
  const [reason, setReason] = useState<DismissReason | null>(null);
  return (
    <Dialog
      title="Dismiss this lead"
      description="A lead is dismissed with a reason, which decides if it can come back."
      size="sm"
      onClose={onClose}
    >
      <form
        onSubmit={(e) => {
          e.preventDefault();
          if (reason) onPick(reason);
        }}
      >
        <fieldset className="dd-reasons">
          <legend className="hf-sr-only">Reason</legend>
          {LEAD_DISMISSALS.map((r) => (
            <label key={r.reason} className="dd-reason">
              <input
                type="radio"
                name="reason"
                checked={reason === r.reason}
                onChange={() => setReason(r.reason)}
              />
              <span>
                {r.label}
                <small>{r.hint}</small>
              </span>
            </label>
          ))}
        </fieldset>
        <div className="hf-form-actions">
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" disabled={!reason}>
            Dismiss
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
