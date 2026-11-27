// The Decisions nudges: the sidebar's (lazy in ../../shell/Sidebar.tsx, as
// the review nudge is) and the overview's notice (../ontology/home.tsx) tell
// someone, on any page, that an ontology has new decisions or leads, by the
// findings summary (api.ts: read every minute, every 15 s while a run is
// live). Later hides it until what is new grows by a quarter, in this browser.
import "../ontology/ontology.css";
import { useState } from "react";
import { Link, useLocation } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { Scale } from "lucide-react";
import { Button, ButtonLink, readStorage, writeStorage } from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { ontologyQueries } from "../ontology/queries";
import { Callout } from "../ontology/parts";
import { ontologyName, useOntology } from "../ontology/scope";
import { findingQueries } from "./api";
import {
  nudgeLater,
  nudgeShown,
  nudgeText,
  parseNudgeState,
  type NudgeState,
} from "./nudge-model";

const useNudgeState = (ws: string) => {
  const key = `foundry.decisions.nudge.v1:${ws}`;
  const [state, set] = useState<NudgeState>(() =>
    parseNudgeState(readStorage(key, "{}")),
  );
  return [
    state,
    (next: NudgeState) => (set(next), writeStorage(key, JSON.stringify(next))),
  ] as const;
};

export function FindingsNudge() {
  const { id: ws } = useWorkspace(),
    { pathname } = useLocation();
  const [state, save] = useNudgeState(ws);
  const summary = useQuery(findingQueries.summary(ws));
  const list = useQuery(ontologyQueries.list(ws));
  const shown = nudgeShown(state, summary.data ?? []);
  if (
    !shown ||
    pathname.startsWith(
      paths.ontologyDecisions(shown.ontologyId).split("?")[0]!,
    )
  )
    return null;
  const ontology = list.data?.ontologies?.find(
    (x) => x.id === shown.ontologyId,
  );
  return (
    <section className="on-job-card" aria-label="New decisions" role="status">
      <span className="on-job-card-icon" aria-hidden>
        <Scale size={16} />
      </span>
      <div className="on-job-card-text">
        <strong>{nudgeText(shown)}</strong>
        <span className="on-job-card-name">
          {ontology ? ontologyName(ontology) : "An ontology"}
        </span>
        <span className="on-card-actions">
          <Link
            className="on-job-card-link"
            to={paths.ontologyDecisions(shown.ontologyId)}
          >
            Open
          </Link>
          <button
            type="button"
            className="hf-btn hf-btn--ghost hf-btn--sm"
            onClick={() => save(nudgeLater(state, shown))}
          >
            Later
          </button>
        </span>
      </div>
    </section>
  );
}

/** The overview's notice. Mounted with `key` set to the ontology's id. */
export function FindingsNotice() {
  const { id: ws } = useWorkspace(),
    { id: o } = useOntology();
  const [state, save] = useNudgeState(ws);
  const summary = useQuery(findingQueries.summary(ws));
  const mine = summary.data?.find((s) => s.ontologyId === o);
  const shown = mine && nudgeShown(state, [mine]);
  if (!shown) return null;
  return (
    <Callout
      icon={Scale}
      tone="muted"
      title={nudgeText(shown)}
      text="Found in your data since you last looked."
      action={
        <span className="on-card-actions">
          <ButtonLink
            size="sm"
            variant="primary"
            to={paths.ontologyDecisions(o)}
          >
            See what’s new
          </ButtonLink>
          <Button
            size="sm"
            variant="ghost"
            onClick={() => save(nudgeLater(state, shown))}
          >
            Later
          </Button>
        </span>
      }
    />
  );
}
