import "../ontology/ontology.css";
import { Link } from "react-router-dom";
import { Info } from "lucide-react";
import type {
  FoundryOntologyAccess,
  FoundrySubgraphGrant,
  ListFoundryAccessResponse,
} from "../../../shared/wfe";
import { Button } from "../../kit";
import { paths } from "../../paths";
import { Callout } from "../ontology/parts";
import { subgraphHue } from "../ontology/plan-model";
import {
  alsoReadableIn,
  grantState,
  grantStateText,
  joinAnd,
  sharedNeedText,
  subgraphChoice,
  subgraphGrantsOf,
  subgraphKey,
  subgraphReadsText,
  usesCallout,
  type Names,
  type Principal,
  type SubgraphRef,
} from "./access-model";

// The grants editor's "By subgraph" (GrantsDialog, access.tsx): each
// ontology whose current load is read at a version with subgraphs offers
// them one by one while granting by subgraph is on (`subgraphGrantsOn`),
// each with what it holds and reads; a subgraph that uses others offers to
// grant them too, unticked, and says what is lost without them. Every
// subgraph grant the principal holds lists with what it gives, flag or not,
// and can be taken away. A source a subgraph shares is given only with
// every subgraph that reads it; tables and sets are given wherever any
// ontology reads them. Connected apps' keys are never offered it (their
// sources are Settings › Connected apps').

/**
 * The section, controlled: `picks` are the subgraphs chosen one by one,
 * `alsoUses` the picks (by subgraphKey) whose used subgraphs go with them,
 * `granted` what a save sends (effectiveRefs of both).
 */
export function SubgraphGrants({
  access,
  principal,
  picks,
  alsoUses,
  granted,
  names,
  onPicks,
  onAlsoUses,
}: {
  access: ListFoundryAccessResponse;
  principal: Principal;
  picks: readonly SubgraphRef[];
  alsoUses: ReadonlySet<string>;
  granted: readonly SubgraphRef[];
  names: Names & { ontology: (id: string) => string };
  onPicks: (picks: SubgraphRef[]) => void;
  onAlsoUses: (alsoUses: Set<string>) => void;
}) {
  const on = !!access.subgraphGrantsOn;
  const held = subgraphGrantsOf(access.subgraphGrants || [], principal);
  const picked = new Set(picks.map(subgraphKey)),
    given = new Set(granted.map(subgraphKey));
  // The ontologies that offer subgraphs, or could once loaded, then those
  // only a held grant names, in the list's order.
  const listed = access.ontologies || [];
  const ids = [
    ...listed
      .filter((o) => (o.subgraphs || []).length || o.splitVersion)
      .map((o) => o.ontologyId || ""),
    ...held.map((g) => g.ontologyId || ""),
  ].filter((id, i, all) => id && all.indexOf(id) === i);
  const toggle = (ref: SubgraphRef) => {
    const key = subgraphKey(ref);
    if (picked.has(key)) {
      onPicks(picks.filter((r) => subgraphKey(r) !== key));
      const next = new Set(alsoUses);
      next.delete(key);
      onAlsoUses(next);
    } else onPicks([...picks, ref]);
  };
  return (
    <fieldset className="wk-access-sources wk-access-subgraphs">
      <legend>By subgraph</legend>
      {ids.map((id) => (
        <OntologySubgraphs
          key={id}
          ontologyId={id}
          ontology={listed.find((o) => o.ontologyId === id)}
          access={access}
          held={held.filter((g) => g.ontologyId === id)}
          on={on}
          picked={picked}
          given={given}
          alsoUses={alsoUses}
          names={names}
          onToggle={toggle}
          onAlsoUses={(key, tick) => {
            const next = new Set(alsoUses);
            if (tick) next.add(key);
            else next.delete(key);
            onAlsoUses(next);
          }}
        />
      ))}
      <p className="wk-note">
        Owners, admins and members who can query this database see every
        subgraph.
      </p>
    </fieldset>
  );
}

function OntologySubgraphs({
  ontologyId,
  ontology,
  access,
  held,
  on,
  picked,
  given,
  alsoUses,
  names,
  onToggle,
  onAlsoUses,
}: {
  ontologyId: string;
  // Its current load as grants see it; none without a current load.
  ontology?: FoundryOntologyAccess;
  access: ListFoundryAccessResponse;
  held: readonly FoundrySubgraphGrant[];
  on: boolean;
  picked: ReadonlySet<string>;
  given: ReadonlySet<string>;
  alsoUses: ReadonlySet<string>;
  names: Names & { ontology: (id: string) => string };
  onToggle: (ref: SubgraphRef) => void;
  onAlsoUses: (key: string, tick: boolean) => void;
}) {
  const name = names.ontology(ontologyId);
  const subgraphs = ontology?.subgraphs || [];
  const offered = on ? subgraphs : [];
  const hues = subgraphs.map((s) => s.name || "");
  const ref = (subgraph: string): SubgraphRef => ({ ontologyId, subgraph });
  const isGiven = (n: string) => given.has(subgraphKey(ref(n)));
  // The names a save grants of this ontology, and what they read together.
  const granted = new Set(hues.filter(isGiven));
  const choice = ontology
    ? subgraphChoice(ontology, granted, false)
    : { reaches: [], needs: [] };
  const elsewhere = ontology
    ? alsoReadableIn(access, ontologyId, choice.reaches)
    : [];
  // Held grants not offered one by one: granting by subgraph is off, or
  // the current load's version lacks the subgraph.
  const apart = held.filter((g) => !offered.some((s) => s.name === g.subgraph));
  const rowOf = (n: string) => held.find((g) => g.subgraph === n);
  return (
    <section
      className="wk-access-subgraph-group"
      aria-label={`Subgraphs of ${name}`}
    >
      <h5>{name}</h5>
      {!subgraphs.length && ontology?.splitVersion && (
        <p className="wk-note">
          <Link to={paths.loads(ontologyId)}>
            Load {ontology.splitVersion} to grant by subgraph
          </Link>
        </p>
      )}
      {offered.length > 0 && (
        <ul aria-label={`Subgraphs of ${name} to grant`}>
          {offered.map((s) => {
            const n = s.name || "",
              key = subgraphKey(ref(n)),
              own = picked.has(key),
              // Granted with a pick whose used subgraphs go with it.
              covered = !own && isGiven(n),
              row = rowOf(n),
              state = row && grantState(row);
            const callout =
              own && !alsoUses.has(key)
                ? usesCallout(ontology!, n, granted)
                : null;
            const needs = own
              ? choice.needs.filter((x) =>
                  (s.shared || []).some(
                    (sh) =>
                      JSON.stringify(sh.target) === JSON.stringify(x.target),
                  ),
                )
              : [];
            return (
              <li key={n}>
                <label
                  className="checkbox wk-access-source wk-access-subgraph"
                  title={
                    covered
                      ? "Granted with the subgraphs that use it"
                      : undefined
                  }
                >
                  <input
                    type="checkbox"
                    checked={own || covered}
                    disabled={covered}
                    onChange={() => onToggle(ref(n))}
                  />
                  <span
                    className="wk-access-hue"
                    aria-hidden
                    style={{ background: subgraphHue(hues, n) }}
                  />
                  <span>
                    <span className="hf-mono">{n}</span>
                    {s.description && <small> · {s.description}</small>}
                    {(s.types || []).length > 0 && (
                      <small className="wk-access-line">
                        Types: {joinAnd(s.types || [])}
                      </small>
                    )}
                    <small className="wk-access-line">
                      {subgraphReadsText(s, names)}
                    </small>
                    {row && state && state.kind !== "active" && (
                      <small className="wk-access-line wk-access-state">
                        {grantStateText(state, row, name)}
                      </small>
                    )}
                  </span>
                </label>
                {own && (s.uses || []).length > 0 && (
                  <label className="checkbox wk-access-source wk-access-nested">
                    <input
                      type="checkbox"
                      checked={alsoUses.has(key)}
                      onChange={(e) => onAlsoUses(key, e.target.checked)}
                    />
                    Also grant the subgraphs it uses
                  </label>
                )}
                {callout && (
                  <div className="wk-access-nested">
                    <Callout
                      icon={Info}
                      title={callout.title}
                      text={callout.text}
                    />
                  </div>
                )}
                {needs.map((x) => (
                  <p
                    key={JSON.stringify(x.target)}
                    className="wk-note wk-access-nested"
                  >
                    {sharedNeedText(x, names)}
                  </p>
                ))}
              </li>
            );
          })}
        </ul>
      )}
      {apart.length > 0 && (
        <ul aria-label={`Subgraphs granted of ${name}`}>
          {apart.map((g) => {
            const n = g.subgraph || "",
              key = subgraphKey(ref(n)),
              kept = picked.has(key);
            return (
              <li key={n} className="wk-access-held" aria-label={n}>
                <span>
                  <span className="hf-mono">{n}</span>
                  <small className="wk-access-line">
                    {kept
                      ? grantStateText(grantState(g), g, name)
                      : "Taken away when you save"}
                  </small>
                </span>
                <Button
                  size="sm"
                  variant="ghost"
                  aria-label={`${kept ? "Remove" : "Keep"} ${n} of ${name}`}
                  onClick={() => onToggle(ref(n))}
                >
                  {kept ? "Remove" : "Keep"}
                </Button>
              </li>
            );
          })}
        </ul>
      )}
      {granted.size > 0 && elsewhere.length > 0 && (
        <p className="wk-note">
          Tables and sets are granted wherever they’re read. Also readable in:{" "}
          {joinAnd(elsewhere.map(names.ontology))}.
        </p>
      )}
      {granted.size > 0 && ontology?.enrichesPeople && (
        <p className="wk-note">
          People enrichment profiles stay behind their own grant.
        </p>
      )}
    </section>
  );
}
