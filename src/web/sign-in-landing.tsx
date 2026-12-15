import "./sign-in-landing.css";
import type { ReactNode } from "react";
import { ArrowRight, ArrowUp, Check } from "lucide-react";
import { PLAN_PRICE } from "./areas/workspace/plan";
import { SourceLogo, useTitle } from "./kit";
import { SignInDemo } from "./sign-in-demo";

// The hosted sign-in page as Foundry's front door (sign-in.tsx's
// SignInPage): most of its visitors come from a link on X or LinkedIn, on a
// phone, inside the app's own browser, and decide in seconds. So its first
// phone screen says what Foundry is in a line, shows it in a small demo,
// and holds the ways to sign in, which a returning user taps without
// scrolling; what Foundry does, what it reads and what it costs follow
// under it. On a wide screen the sign-in sits left, the demo and the rest
// right. A failed sign-in's alert leads the sign-in, and on a phone takes
// the demo's place, so it is read first.

/** The Ask demo on Foundry's landing page (helix-website's `#foundry-ask`). */
const ASK_DEMO_URL =
  "https://www.helix-db.com/?utm_source=foundry&utm_medium=login&utm_campaign=pitch#foundry-ask";

/** The sources shown under "Works with": every one a kind Foundry has. */
const SOURCES = [
  "postgres",
  "mysql",
  "snowflake",
  "stripe",
  "salesforce",
  "hubspot",
  "slack",
  "notion",
  "google",
  "github",
  "linear",
  "bigquery",
] as const;

const steps = [
  {
    title: "Connect.",
    text: "Add your databases, apps and documents: Postgres, Stripe, Slack, Notion, PDFs and more.",
  },
  {
    title: "Review.",
    text: "Say what you want to know. Foundry drafts the types, links and rules, and you check them.",
  },
  {
    title: "Ask.",
    text: "Ask in plain words, or let your agents query it over the Helix MCP. Every answer cites its sources.",
  },
] as const;

export function SignInLanding({
  alert,
  children,
}: {
  /** Why the last sign-in came back here, if it failed. */
  alert?: ReactNode;
  /** The ways to sign in. */
  children: ReactNode;
}) {
  useTitle("Sign in to Helix Foundry");
  return (
    <div className="hf-app hf-signin-page">
      <main className={"hf-signin" + (alert ? " has-error" : "")}>
        <header className="hf-signin-hero">
          <div className="hf-signin-top">
            <a href="/" className="hf-signin-brand" aria-label="Helix Foundry">
              <span className="hf-brand-name">
                helix<span>foundry</span>
              </span>
            </a>
            <span className="hf-signin-free">Free to start</span>
          </div>
          <h1 className="hf-signin-title">Ask your company anything.</h1>
          <p className="hf-signin-sub">
            Your databases, apps and docs as one graph. Every answer names its
            sources.
          </p>
        </header>
        <SignInDemo />
        <section
          id="sign-in"
          className="hf-signin-card"
          aria-labelledby="sign-in-title"
        >
          {alert}
          <h2 id="sign-in-title" className="hf-signin-card-title" tabIndex={-1}>
            Sign in to Helix Foundry
          </h2>
          <p className="hf-signin-card-lede">
            New here? Continuing creates your account.
          </p>
          {children}
        </section>
        <div className="hf-signin-more">
          <section className="hf-signin-pitch" aria-labelledby="sign-in-pitch">
            <h2 id="sign-in-pitch" className="hf-signin-h2">
              Your company’s data as one graph your agents can query.
            </h2>
            <ol className="hf-signin-steps">
              {steps.map((s, i) => (
                <li key={s.title}>
                  <span className="hf-signin-step-n" aria-hidden>
                    {i + 1}
                  </span>
                  <p>
                    <strong>{s.title}</strong> {s.text}
                  </p>
                </li>
              ))}
            </ol>
            <a className="hf-signin-link" href={ASK_DEMO_URL}>
              See it answer a question
              <ArrowRight size={14} aria-hidden />
            </a>
          </section>
          <section
            className="hf-signin-sources"
            aria-labelledby="sign-in-sources"
          >
            <h2 id="sign-in-sources" className="hf-signin-label">
              Works with
            </h2>
            <ul>
              {SOURCES.map((s) => (
                <li key={s}>
                  <SourceLogo source={s} size={32} />
                </li>
              ))}
            </ul>
            <p className="hf-signin-note">
              And 25 more, plus PDF, Markdown, CSV and Parquet files.
            </p>
          </section>
          <ul className="hf-signin-facts">
            <li>
              <Check size={14} aria-hidden />
              <span>
                Every fact keeps its source: the row or quote it came from.
              </span>
            </li>
            <li>
              <Check size={14} aria-hidden />
              <span>
                A customer in your database, Stripe and a contract is one
                entity.
              </span>
            </li>
            <li>
              <Check size={14} aria-hidden />
              <span>
                A match it isn’t sure of waits for a person to review.
              </span>
            </li>
            <li>
              <Check size={14} aria-hidden />
              <span>
                <a href="https://github.com/HelixDB/helix-foundry">
                  Open source
                </a>{" "}
                under Apache 2.0: use it here, or run it yourself with{" "}
                <code>docker compose up</code>.
              </span>
            </li>
          </ul>
          <p className="hf-signin-note">
            Free to start. Pro is {PLAN_PRICE.pro} a month.
          </p>
          <a
            className="hf-signin-back"
            href="#sign-in"
            onClick={(e) => {
              e.preventDefault();
              document
                .getElementById("sign-in")
                ?.scrollIntoView({ behavior: "smooth", block: "start" });
              document
                .getElementById("sign-in-title")
                ?.focus({ preventScroll: true });
            }}
          >
            <ArrowUp size={14} aria-hidden />
            Back to sign in
          </a>
        </div>
      </main>
    </div>
  );
}
