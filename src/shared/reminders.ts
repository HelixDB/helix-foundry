// The reminders to try Foundry on a computer, shared by the sign-in page's
// form on a phone (src/web/remind.tsx) and the route that takes it
// (src/app/remind, src/server/reminders.ts): a visitor on a phone leaves an
// email, and Foundry's backend emails them to try Foundry on a computer (the
// foundry-events door's POST /v1/reminders). helix-website's landing page
// sends the same door the same consent, so the consent and its words stay
// the same in both.

/** Where the form posts `{email, timeZone, consent}`, and asks `RemindOffer`. */
export const REMIND_PATH = "/remind";

/**
 * The consent the form shows, by version: the backend keeps the version an
 * address agreed to. A change to the words is a new version, which the
 * backend must know first (backend/onboarding/reminder's Consent).
 */
export const CONSENT = "remind-v1";
export const CONSENT_TEXT =
  "By sending, you’re agreeing for us to use your email to remind you about Foundry.";

/** What GET /remind answers: whether this site takes reminders. */
export type RemindOffer = { available: boolean };

/** What POST /remind answers: when the first reminder goes, or why it won't. */
export type RemindAnswer =
  | { nextSendAt: string; again: boolean }
  | { error: "invalid" | "rate_limit" | "error" };
