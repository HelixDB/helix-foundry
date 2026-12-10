import { useEffect, useId, useRef, useState, type FormEvent } from "react";
import { flushSync } from "react-dom";
import { useQuery } from "@tanstack/react-query";
import {
  CONSENT,
  CONSENT_TEXT,
  REMIND_PATH,
  type RemindOffer,
} from "../shared/reminders";
import { trackEvent } from "./analytics";
import { startBotId } from "./botid";
import type { InApp } from "./in-app-browser";
import { Button } from "./kit";
import {
  browserTimeZone,
  failureText,
  whenText,
  type RemindFailure,
} from "./remind-text";

type State =
  | { kind: "idle" }
  | { kind: "sending" }
  | { kind: "sent"; text: string }
  | { kind: "failed"; text: string };

// Whether this site takes reminders (GET /remind: it holds the door's
// secret). Asked once a page load; a failed read is asked again by the next.
const offerQuery = {
  queryKey: ["remind-offer"],
  queryFn: async (): Promise<RemindOffer> => {
    const res = await fetch(REMIND_PATH, {
      headers: { Accept: "application/json" },
    });
    if (!res.ok) throw new Error(`GET ${REMIND_PATH} answered ${res.status}`);
    const body = (await res.json()) as Partial<RemindOffer> | null;
    return { available: body?.available === true };
  },
  staleTime: Infinity,
  retry: false,
} as const;

/**
 * The sign-in page's hand-off on a phone, above its ways to sign in: an
 * email, and Foundry's backend reminds its person to try Foundry on a
 * computer, the first at the next weekday 9am in the browser's time zone
 * (src/shared/reminders.ts, POST /remind). Most phone visitors never sign
 * in, and Foundry is built for a bigger screen, so this is what a phone is
 * asked first; signing in stays right under it.
 *
 * It shows from the first paint, so the sign-in buttons under it never
 * move, and goes only where the site says it takes no reminders (a build
 * without the door's secret). The consent shows once something is typed.
 * Session replay leaves the form out (data-replay-block), and analytics
 * hears only that a reminder was set up, or why it wasn't, with the app
 * whose browser it was asked in: never the address.
 */
export function Remind({ inApp }: { inApp: InApp | "none" }) {
  const id = useId();
  const offer = useQuery(offerQuery);
  const [email, setEmail] = useState("");
  const [state, setState] = useState<State>({ kind: "idle" });
  const sending = state.kind === "sending";
  // The field and its button go once it's sent, and "Use another address"
  // goes once clicked: focus moves on to what replaced them, not the page.
  const field = useRef<HTMLInputElement>(null);
  const status = useRef<HTMLParagraphElement>(null);
  useEffect(startBotId, []);
  if (offer.data?.available === false) return null;

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (sending) return;
    const timeZone = browserTimeZone();
    setState({ kind: "sending" });
    let reason: RemindFailure = "error";
    let retryAfter: string | null = null;
    try {
      const res = await fetch(REMIND_PATH, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          email: email.trim(),
          timeZone,
          consent: CONSENT,
        }),
      });
      const body: unknown = await res.json().catch(() => null);
      const answer = (body ?? {}) as Record<string, unknown>;
      const at =
        res.ok && typeof answer.nextSendAt === "string"
          ? new Date(answer.nextSendAt)
          : null;
      if (at && !Number.isNaN(at.getTime())) {
        trackEvent("reminder_requested", {
          again: answer.again === true,
          in_app: inApp,
        });
        flushSync(() =>
          setState({
            kind: "sent",
            text: `We’ll email you ${whenText(at, timeZone, new Date())}. Open it on your computer to start.`,
          }),
        );
        status.current?.focus();
        return;
      }
      if (answer.error === "invalid" || answer.error === "rate_limit")
        reason = answer.error;
      retryAfter = res.headers.get("Retry-After");
    } catch {
      // The network failed: say so as any other failure.
    }
    trackEvent("reminder_refused", { reason, in_app: inApp });
    setState({ kind: "failed", text: failureText(reason, retryAfter) });
  };

  return (
    <>
      <form
        className="hf-remind"
        onSubmit={(event) => void submit(event)}
        aria-labelledby={`${id}-title`}
        data-replay-block
      >
        <h2 className="hf-remind-title" id={`${id}-title`}>
          Try it on your computer
        </h2>
        <p className="hf-remind-lead">
          Foundry is built for a bigger screen. Leave your email and we’ll
          remind you when you’re at your desk.
        </p>
        {state.kind !== "sent" && (
          <>
            {/* What every platform's autofill reads: the type, name and
                autocomplete token, which iOS Safari's suggestions, Android's
                autofill (Chrome, Samsung Internet and the apps' built-in
                browsers) and password managers fill from, and a label tied
                to the field by its id. The keyboard is the email one, with
                no capital or correction. */}
            <label className="hf-sr-only" htmlFor={`${id}-email`}>
              Your email
            </label>
            <div className="hf-remind-row">
              <input
                ref={field}
                id={`${id}-email`}
                type="email"
                name="email"
                autoComplete="email"
                inputMode="email"
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
                enterKeyHint="send"
                required
                maxLength={254}
                placeholder="you@company.com"
                aria-describedby={`${id}-consent`}
                value={email}
                onChange={(event) => {
                  setEmail(event.target.value);
                  if (state.kind === "failed") setState({ kind: "idle" });
                }}
              />
              <Button
                type="submit"
                variant="primary"
                size="lg"
                pending={sending}
              >
                Remind me
              </Button>
            </div>
            <p
              id={`${id}-consent`}
              className="hf-remind-note"
              hidden={!email.trim()}
            >
              {CONSENT_TEXT}
            </p>
          </>
        )}
        <p
          ref={status}
          className="hf-remind-status"
          // A failure is said where the field keeps focus; the confirmation
          // takes focus, which reads it, so as a live region too it would be
          // read twice.
          role={state.kind === "sent" ? undefined : "status"}
          tabIndex={-1}
          data-failed={state.kind === "failed" || undefined}
        >
          {state.kind === "sent" || state.kind === "failed" ? state.text : ""}
        </p>
        {state.kind === "sent" && (
          <button
            type="button"
            className="hf-gate-link"
            onClick={() => {
              flushSync(() => {
                setEmail("");
                setState({ kind: "idle" });
              });
              field.current?.focus();
            }}
          >
            Use another address
          </button>
        )}
      </form>
      <p className="hf-gate-or" aria-hidden>
        <span>or sign in on this phone</span>
      </p>
    </>
  );
}
