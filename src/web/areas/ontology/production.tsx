import "./production.css";
import {
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { useQueries, useQuery } from "@tanstack/react-query";
import { useNavigate } from "react-router-dom";
import { Check, ChevronDown, Copy, Rocket, Zap } from "lucide-react";
import { FOUNDER, SELF_HOSTED } from "../../../shared/deployment";
import { Button, ButtonLink, cx, readStorage, writeStorage } from "../../kit";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import { agentQueries } from "../agent/queries";
import { MCP_URL } from "./agent-setup";
import {
  cardStartsMinimised,
  gettingStarted,
  gettingStartedKey,
  ownOntologies,
  parseGettingStartedState,
} from "./production-model";
import { connectAgentPrompt } from "./production-prompt";
import { ontologyQueries, questionQueries } from "./queries";
import { useOntology } from "./scope";
import { useSampleOntology } from "./use-sample-ontology";

// Getting started: loading the workspace's own data, then asking it a
// question, with the next steps under them (Create agent, and Connect agent,
// a prompt for the user's own agent that adds the Helix MCP): a card under
// the Analyst's bar. Connect agent is hosted only: a self-hosted build's MCP
// isn't the Helix MCP the prompt signs in to.

const TITLE = "Getting started";

// What this browser remembers. Another tab's change comes through `storage`.
const listeners = new Set<() => void>();
const subscribe = (listener: () => void) => {
  listeners.add(listener);
  window.addEventListener("storage", listener);
  return () => {
    listeners.delete(listener);
    window.removeEventListener("storage", listener);
  };
};

/**
 * The workspace's steps (`progress`, undefined until they can be told), from
 * what the app already keeps: the ontology list, the sample's hook, and, read
 * from the cache only, the own ontologies' questions and Founder's threads
 * (not read yet is not asked yet). And whether the card was minimised.
 */
function useGettingStarted(open: string) {
  const { id } = useWorkspace(),
    key = gettingStartedKey(id);
  const raw = useSyncExternalStore(subscribe, () => readStorage(key)),
    state = useMemo(() => parseGettingStartedState(raw), [raw]);
  const list = useQuery({ ...ontologyQueries.list(id), enabled: false }).data,
    own = ownOntologies(list && (list.ontologies || []), useSampleOntology());
  const questions = useQueries({
      queries: (own || []).map((o) => ({
        ...questionQueries.list(id, o.id),
        enabled: false,
      })),
    }),
    threads = useQuery({ ...agentQueries.threads(id), enabled: false }).data;
  const asked =
    questions.some((q) => !!q.data?.questions?.length) ||
    (FOUNDER && threads !== "off" && !!threads?.threads?.length);
  return {
    state,
    minimise: (minimised: boolean) => {
      writeStorage(key, JSON.stringify({ ...state, minimised }));
      listeners.forEach((listener) => listener());
    },
    progress: own && gettingStarted(own, open, asked),
  };
}

/**
 * The Analyst's card: a box under the bar's right that opens over the
 * conversation, or on a phone a row the conversation sits under
 * (production.css). Whether it starts open is decided once, before it paints,
 * so a step done meanwhile leaves it open until the next visit.
 */
export function ProductionCard() {
  const { id, name, role, notify } = useWorkspace(),
    { ontology } = useOntology(),
    { state, minimise, progress } = useGettingStarted(ontology.id),
    navigate = useNavigate();
  const card = useRef<HTMLElement>(null),
    bodyId = useId(),
    [open, setOpen] = useState(false),
    known = !!progress;
  useLayoutEffect(() => {
    if (known && card.current)
      setOpen(
        !cardStartsMinimised(
          state.minimised,
          progress?.current === null,
          getComputedStyle(card.current)
            .getPropertyValue("--pd-fits")
            .trim() === "1",
        ),
      );
  }, [known]);
  if (!progress) return null;
  const manager = canManage(role);
  const copy = () =>
    navigator.clipboard
      .writeText(
        connectAgentPrompt({
          origin: window.location.origin,
          mcpUrl: MCP_URL,
          workspace: { id, name },
          ontology,
        }),
      )
      .then(() => notify("Copied the prompt."))
      .catch(() => notify("Couldn’t copy the prompt.", true));
  return (
    <div className="pd-room">
      <section
        ref={card}
        className={cx("pd-card", !open && "is-minimised")}
        aria-label={TITLE}
      >
        <button
          type="button"
          className="pd-card-head"
          aria-expanded={open}
          aria-controls={open ? bodyId : undefined}
          title={open ? "Minimise" : "Show the steps"}
          onClick={() => {
            setOpen(!open);
            minimise(open);
          }}
        >
          <Rocket size={14} className="pd-card-icon" aria-hidden />
          <span className="pd-card-title">{TITLE}</span>
          <span className="pd-card-count">{progress.done} of 2</span>
          <ChevronDown size={16} className="pd-card-chevron" aria-hidden />
        </button>
        {open && (
          <div id={bodyId} className="pd-body">
            <ol className="pd-steps">
              {progress.steps.map((s, i) => (
                <li
                  key={s.id}
                  className={cx("pd-step", `is-${s.state}`)}
                  aria-current={s.state === "current" ? "step" : undefined}
                >
                  <span className="pd-step-mark" aria-hidden>
                    {s.state === "done" ? <Check size={12} /> : i + 1}
                  </span>
                  <div className="pd-step-text">
                    <span className="pd-step-title">
                      {s.title}
                      {s.state === "done" && (
                        <span className="hf-sr-only"> (done)</span>
                      )}
                    </span>
                    {s.state === "done" ? null : s.id === "ask" ? (
                      <>
                        <p className="pd-step-note">
                          Ask about your own data, in words: the answer cites
                          what it read.
                        </p>
                        {progress.ask && progress.ask !== ontology.id ? (
                          <ButtonLink
                            size="sm"
                            to={paths.ask(progress.ask, { new: true })}
                          >
                            Ask a question
                          </ButtonLink>
                        ) : (
                          <Button
                            size="sm"
                            disabled={!progress.ask}
                            onClick={() => {
                              // The page's composer, else (a narrow screen's
                              // threads, a thread read only) a new thread.
                              const input = document.querySelector<HTMLElement>(
                                "main .ag-composer .ag-input",
                              );
                              if (input) input.focus();
                              else if (progress.ask)
                                navigate(
                                  paths.ask(progress.ask, { new: true }),
                                );
                            }}
                          >
                            Ask a question
                          </Button>
                        )}
                      </>
                    ) : progress.load?.kind === "loading" ? (
                      <>
                        <p className="pd-step-note">
                          Your data is loading: this is done once it finishes.
                        </p>
                        <ButtonLink
                          size="sm"
                          to={paths.ontology(progress.load.ontologyId)}
                        >
                          See progress
                        </ButtonLink>
                      </>
                    ) : !manager ? (
                      <p className="pd-step-note">
                        An owner or admin of this workspace does this.
                      </p>
                    ) : progress.load?.kind === "load" ? (
                      <>
                        <p className="pd-step-note">
                          Your ontology holds nothing yet: load your data into
                          it.
                        </p>
                        <ButtonLink
                          size="sm"
                          to={paths.newLoad(progress.load.ontologyId)}
                        >
                          Load data
                        </ButtonLink>
                      </>
                    ) : (
                      <>
                        <p className="pd-step-note">
                          The sample shows how it works. Connect your own data
                          to build an ontology of it.
                        </p>
                        <ButtonLink size="sm" to={paths.newOntology()}>
                          Connect data
                        </ButtonLink>
                      </>
                    )}
                  </div>
                </li>
              ))}
            </ol>
            <div className="pd-next">
              <span className="pd-next-title">Next steps</span>
              <p className="pd-step-note">
                {SELF_HOSTED
                  ? "Have an agent work on your data for you."
                  : "Have an agent work on your data, or connect yours (Claude Code, Codex) through the Helix MCP."}
              </p>
              <div className="pd-next-actions">
                <ButtonLink size="sm" icon={Zap} to={paths.newAutomation()}>
                  Create agent
                </ButtonLink>
                {!SELF_HOSTED && (
                  <Button size="sm" icon={Copy} onClick={copy}>
                    Connect agent
                  </Button>
                )}
              </div>
            </div>
          </div>
        )}
      </section>
    </div>
  );
}
