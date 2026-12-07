import { REMIND_PATH } from "../shared/reminders";

// Vercel BotID marks the reminder form's POST /remind so its route can tell
// a person from a bot (src/app/remind), where the build turns it on
// (NEXT_PUBLIC_BOTID, next.config.ts: a stamp's own build). It starts from
// the form, not at app start-up: sign-in is often reached by a client-side
// navigation, and only a phone shows the form. Once per page load: each
// initBotId wraps fetch again. Other builds drop the import.
let started: Promise<unknown> | undefined;

/** Starts BotID's client for the reminder form, once, where the build has it. */
export function startBotId() {
  if (process.env.NEXT_PUBLIC_BOTID !== "1") return;
  started ??= import("botid/client/core").then(({ initBotId }) =>
    initBotId({ protect: [{ path: REMIND_PATH, method: "POST" }] }),
  );
}
