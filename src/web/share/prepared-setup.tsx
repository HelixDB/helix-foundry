import "../areas/dashboards/dashboards.css";
import "./prepared-setup.css";
import { ArrowRight, FileText, Link2Off } from "lucide-react";
import {
  DOCUMENTS,
  goalQuestions,
  type PreparedSetup,
  type PreparedSetupRead,
} from "../../shared/prepared-setup";
import { EmptyState, SourceLogo } from "../kit";
import { catalogTitle, isEventSource } from "../areas/data/model";

// The page of a setup Helix prepared for a company (/for/<token>), read
// before signing in, mostly on a phone from a message: what the company
// could ask of its data, one button that opens the wizard with it all filled
// in, then the questions it would answer and what to connect first. What
// Helix assumed about the company, which is guesswork from public pages, is
// folded under them, and the foot says whose words these are.

const SHOWN_QUESTIONS = 5;

/**
 * The wizard started from `token`'s setup: tagged, so sign-ups from a
 * prepared setup are told apart (src/web/first-touch.ts).
 */
const setUpHref = (token: string) =>
  `/ontology/new?setup=${token}&utm_source=outreach&utm_medium=prepared_setup`;

function Setup({ token, setup }: { token: string; setup: PreparedSetup }) {
  const questions = goalQuestions(setup.goal).slice(0, SHOWN_QUESTIONS),
    // A kind this build doesn't know is left out, as is an API source,
    // which the wizard's list leaves out too.
    sources = setup.sources.flatMap((s) => {
      const title =
        s.kind === DOCUMENTS
          ? "Documents"
          : isEventSource(s.kind)
            ? undefined
            : catalogTitle(s.kind);
      return title ? [{ ...s, title }] : [];
    });
  return (
    <>
      <div className="ps-hero">
        <p className="ps-for">Prepared for {setup.companyName}</p>
        <h1>{setup.lead}</h1>
        <p>
          Helix Foundry joins your systems and documents into one graph you can
          ask questions of.
        </p>
        <a className="hf-btn hf-btn--primary ps-start" href={setUpHref(token)}>
          Set it up
          <ArrowRight size={16} aria-hidden />
        </a>
        <p className="ps-note">
          Everything here is filled in for you. You connect the data.
        </p>
      </div>
      {questions.length > 0 && (
        <section className="ps-section" aria-labelledby="ps-questions">
          <h2 id="ps-questions">Questions it would answer</h2>
          <ul>
            {questions.map((q) => (
              <li key={q}>{q}</li>
            ))}
          </ul>
        </section>
      )}
      {sources.length > 0 && (
        <section className="ps-section" aria-labelledby="ps-sources">
          <h2 id="ps-sources">What to connect first</h2>
          <ul>
            {sources.map((s) => (
              <li key={s.kind + s.for} className="ps-source">
                {s.kind === DOCUMENTS ? (
                  <span className="hf-logo is-generic ps-documents">
                    <FileText size={17} aria-hidden />
                  </span>
                ) : (
                  <SourceLogo source={s.kind} size={28} />
                )}
                <span>
                  <strong>{s.title}</strong>
                  <small>{s.for}</small>
                </span>
              </li>
            ))}
          </ul>
        </section>
      )}
      <details className="ps-assumed">
        <summary>What we assumed about {setup.companyName}</summary>
        <p>{setup.summary}</p>
        <dl>
          {setup.questions.map((q) => (
            <div key={q.question}>
              <dt>{q.question}</dt>
              <dd>{q.bestGuess}</dd>
            </div>
          ))}
        </dl>
      </details>
      <footer className="db-public-foot">
        <p>
          Written by Helix from public information, not by {setup.companyName}.
          You can correct any of it as you set up. To have this page deleted,
          reply to whoever sent it.
        </p>
      </footer>
    </>
  );
}

export function PreparedSetupPage({
  token,
  read,
}: {
  token: string;
  read: PreparedSetupRead;
}) {
  return (
    <div className="db-public">
      <header className="db-public-bar">
        <div className="db-public-bar-inner ps-width">
          <a
            href="/"
            className="db-public-brand"
            rel="noopener noreferrer"
            aria-label="Helix Foundry"
          >
            helix<span>foundry</span>
          </a>
        </div>
      </header>
      <main className="db-public-main ps-width">
        {read.kind === "found" ? (
          <Setup token={token} setup={read.setup} />
        ) : (
          <div className="db-public-state">
            <EmptyState
              icon={Link2Off}
              size="lg"
              title={
                read.kind === "missing"
                  ? "There’s nothing at this link"
                  : "Couldn’t open this page"
              }
              text={
                read.kind === "missing"
                  ? "It may have been deleted, or the link may be mistyped. Ask whoever sent it for a new one."
                  : "Reload the page to try again."
              }
            />
          </div>
        )}
      </main>
    </div>
  );
}
