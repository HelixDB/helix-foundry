import "./sign-in-landing.css";
import type { ReactNode } from "react";
import { Bot, Quote, Zap, type LucideIcon } from "lucide-react";
import { SourceLogo, useTitle } from "./kit";
import { SignInDemo } from "./sign-in-demo";

// The hosted sign-in page as Foundry's front door (sign-in.tsx's
// SignInPage): most of its visitors come from a link on X or LinkedIn, on a
// phone, inside the app's own browser, and decide in seconds without
// reading. So it leads with what they get, in a line, shows it in a small
// demo, and holds the ways to sign in in the first phone screen, which a
// returning user taps without scrolling; three short benefits and the
// sources it reads follow. On a wide screen the sign-in sits left, the demo
// and the rest right. A failed sign-in's alert leads the sign-in, and on a
// phone takes the demo's place, so it is read first.

/** The sources shown: every one a kind Foundry has. */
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

const benefits: { icon: LucideIcon; text: string }[] = [
  { icon: Zap, text: "No SQL, no dashboards, no digging." },
  { icon: Quote, text: "Every answer links to its source." },
  { icon: Bot, text: "Your AI agents can ask it too." },
];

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
            <span
              className="hf-signin-brand"
              role="img"
              aria-label="Helix Foundry"
            >
              <span className="hf-brand-name">
                helix<span>foundry</span>
              </span>
            </span>
            <span className="hf-signin-free">Free to start</span>
          </div>
          <h1 className="hf-signin-title">
            Answers about your business, in seconds.
          </h1>
          <p className="hf-signin-sub">
            All your tools, your infrastructure, your models. Every answer
            grounded by your data.
          </p>
        </header>
        <SignInDemo />
        <section
          id="sign-in"
          className="hf-signin-card"
          aria-labelledby="sign-in-title"
        >
          {alert}
          <h2 id="sign-in-title" className="hf-sr-only">
            Sign in to Helix Foundry
          </h2>
          {children}
        </section>
        <div className="hf-signin-more">
          <section className="hf-signin-pitch" aria-labelledby="sign-in-pitch">
            <h2 id="sign-in-pitch" className="hf-sr-only">
              What you get
            </h2>
            <ul className="hf-signin-benefits">
              {benefits.map(({ icon: Icon, text }) => (
                <li key={text}>
                  <span className="hf-signin-benefit-icon">
                    <Icon size={16} aria-hidden />
                  </span>
                  {text}
                </li>
              ))}
            </ul>
          </section>
          <section
            className="hf-signin-sources"
            aria-labelledby="sign-in-sources"
          >
            <h2 id="sign-in-sources" className="hf-signin-label">
              Connects to the tools you already use
            </h2>
            <ul>
              {SOURCES.map((s) => (
                <li key={s}>
                  <SourceLogo source={s} size={32} />
                </li>
              ))}
            </ul>
          </section>
        </div>
      </main>
    </div>
  );
}
