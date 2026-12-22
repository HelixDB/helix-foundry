---
name: ux-writing
description: Write and review the words in an interface like a senior content designer — buttons that say the verb and the thing ("Save changes", "Delete project", "Pay $240", never "OK", "Submit", "Yes" or "Click here"), errors that say what happened and how to fix it in two sentences or fewer (never "Something went wrong", "Invalid input", "Error 402" or error.message on screen), destructive confirmations whose title names the action and the thing ("Delete “Q4 roadmap”?"), whose body says what goes with it and whose button repeats the verb, with no "Are you sure?" ever, and undo instead of a dialog when the action can be reversed; empty states that say what goes here and offer the next step; toasts that lead with the thing and a past-tense verb ("Ada Lin removed from Design" with Undo, never "Success!"); one name per concept across the whole product (sign in or log in, never both) kept in a glossary; Sentence case for buttons, titles, menus, tabs and labels; front-loaded sentences (the first two words carry the meaning); numbers as numerals; no "please" in controls; contractions; inclusive words (allowlist, not whitelist); real plurals with Intl.PluralRules instead of "file(s)"; placeholders that show an example instead of instructions; a word and character budget per role that leaves room for translation; and the tone for each moment (success, routine, waiting, error, destructive, onboarding). Ships a zero-dependency copy linter and builder (lint, fix, confirm, error, empty, toast, button, plural, glossary, scan, overlay) that flags every miss with a suggested rewrite, and a checker that finds vague buttons, generic errors, "Are you sure?", Title Case, "please", inconsistent terms and "(s)" plurals in JSX, Vue, Svelte, HTML and locale files. Use when writing, editing or reviewing any user-facing string — buttons, CTAs, links, dialogs, alerts, form errors, validation messages, toasts, empty states, onboarding, settings, menus, tooltips, placeholders, en.json or other locale files — and whenever the user says the copy "feels off", "is confusing", "sounds robotic", "users don't know what this button does", asks for microcopy, UX writing, content design, a voice and tone guide, a glossary or terminology list, better error messages, a confirmation dialog, empty state copy, or "make this sound better", even if they never say "writing".
---

# UX writing

Most interface copy is written last, by whoever wrote the code, in the words the code uses. The dialog says "Are you sure?" and the buttons say "Cancel" and "OK", so the person reads the question twice and still doesn't know what OK destroys. The form says "Invalid input" under a field that holds `mira@acme`, and the card field says "Error 402: card_declined". The page with nothing on it says "No Data". The toast says "Success!". The sidebar says "Log in", the email says "sign in", the settings page says "Login". Half the buttons are Title Case, the other half aren't, and "please" appears eleven times in the signup flow. None of these is a bug. Together they make a product feel like it was assembled rather than designed, and every one of them costs someone a second of doubt.

This skill writes every string from the same few rules: **say what happens, in the user's words, before they have to ask: a button is the verb and the thing, an error is what happened and how to fix it, a confirmation names what it destroys, and one thing has one name everywhere.**

## The moments

| Moment | What the words do | Budget | Builder |
| --- | --- | --- | --- |
| A button, link, menu item or tab | The verb and the thing: "Save changes", "Delete project", "Pay $240", "Invite people". A link is its destination: "Read the billing guide". "Cancel", "Close", "Done", "Next" and "Back" are fine alone | **1–4 words**, ≤ 24 characters | `button(verb, thing)` |
| Something will be destroyed for good | The title names the action and the thing as a question; the body says what goes with it and for whom, then "You can’t undo this."; the button repeats the title's verb; Cancel stays | title ≤ 8 words, body ≤ 2 sentences | `confirm({ verb, thing, kind, consequence, who })` |
| The action can be undone | No dialog. Do it, then a toast with Undo | toast ≤ 64 characters, Undo for **5–8 s** | `confirm({ …, undoable: true })` → `prefer: "undo"` |
| Something failed | What happened (plain, past tense, no blame), why if it helps, then how to fix it. The error code goes on a second, quieter line | **≤ 2 sentences**, ≤ 140 characters | `error({ what, why, fix, code })` |
| A field is wrong | What's needed, with an example: "Enter the full address, like mira@acme.com." Never "Invalid", never the field's name in shouting | 1 sentence | `error({ fix })` |
| Something finished | The thing first, then the past-tense verb, then where: "Ada Lin removed from Design", "Invite sent to Mira Sol". Undo when it can be undone | ≤ 10 words, 1 sentence | `toast({ verb, thing, where, undo })` |
| Nothing is here yet | What goes here and why it's worth having, then the button that makes the first one | title ≤ 6 words, body 1–2 sentences, **1 primary action** | `empty({ thing, purpose })` |
| A search or filter found nothing | What didn't match, in quotes, and the way out | title + 1 sentence + "Clear filters" | `empty({ things, query })` |
| Waiting | What's happening and how far along, honestly: "Uploading 3 of 12 files…" | 1 line | — |

Out of scope here, and owned by sibling skills: the casing *system* for a product that has chosen something other than Sentence case (ui-casing: this skill defaults to Sentence case and defers to its `ui-casing.json`), where an error appears, how it's announced and how the form recovers (error-ux and form-flow), the layout and illustration of empty states (proactive-emptystates), number, date, currency and relative-time formats (data-formatting), text expansion and right-to-left layouts (i18n-layout), and how a changing label animates (text-motion).

### The numbers, and why

- **Buttons: 1–4 words, 24 characters.** A button is read in a glance, not a sentence. German and Finnish run about 30–35% longer than English, so 24 characters of English is ~32 in translation, which still fits a 160 px button at 13 px.
- **Errors: 2 sentences, 140 characters.** One for what happened, one for the fix. A third sentence is almost always an apology or a technicality nobody reads.
- **Sentences: under 20 words, reading grade 8 or below.** Comprehension falls quickly past 20 words; grade 8 is what most adults read comfortably under stress (and an error is stress). `readability(text)` gives the Flesch–Kincaid grade and the longest sentence.
- **The first two words carry the line.** People scanning a list, a menu or a notification read the start of each line and skip the rest. "Delete project", not "Project deletion"; "3 people haven’t signed in", not "There are three people who…".
- **Numbers are numerals, always.** "3 invites pending", not "three". A digit stands out in a line of words and is what the eye scans for. "One" stays a word in phrases ("one more step", "no one").
- **At most one exclamation mark per screen, and only for success.** Never in an error, a warning or a destructive dialog.
- **"Please": zero in controls, at most one per flow.** Use it when you're asking someone to do us a favor ("Please keep this tab open while we import"), never for routine steps.

## The style

- **Name the action, not the dialog.** "OK", "Yes", "Submit", "Confirm", "Proceed" and "Accept" say a button exists. The label is what pressing it does: "Delete project", "Send invite", "Create account", "Leave call", "Accept invite". In a dialog the confirming button repeats the title's verb, so the question and the answer read as one sentence: "Delete “Q4 roadmap”?" → "Delete project".
- **Never "Are you sure?".** It asks people to doubt themselves and tells them nothing. Ask the real question ("Delete “Q4 roadmap”?"), say what goes with it ("This permanently deletes its 12 pages and 38 comments for everyone in Acme."), and say whether it can be undone. Confirm only what is both destructive and permanent; everything else gets Undo. A confirmation for something people do twenty times a day is noise they learn to click through.
- **Errors say what happened and how to fix it.** Plain words, past tense or present state, no blame: "Your card was declined. Try another card or contact your bank." Not "Invalid card", "Payment failed!" or "Error 402: card_declined". Never "Oops", never a joke: the user has a problem now. Never `error.message`, a status code, a stack frame or `null` on screen; map known failures to words, show a generic "Couldn’t save “Q4 roadmap”. Check your connection and try again." for the rest, and keep the code on a second line for support ("Error 402").
- **Don't blame.** "Invalid", "illegal", "wrong", "you must", "you forgot" put the fault on the person. Say what's needed: "Enter a date after today", "Use at least 12 characters".
- **Empty states point forward.** What goes here, why it's worth it, and one button that makes the first one: "No projects yet. Projects keep your team’s tasks, docs and files in one place. Create project". Never "No data", "Nothing here" or a blank panel. A filtered empty state says what didn't match ("No projects match “zoom”") and offers the way back ("Clear filters").
- **Toasts say what was done to what.** Thing first, past-tense verb, then where: "Ada Lin removed from Design", "3 files moved to Archive". "Success!", "Done", "Saved successfully" and "Operation completed" make people check whether it worked. Add Undo when it can be undone.
- **One thing, one name.** Pick one word per concept and use it in every string, screen, email and doc: sign in (not log in, login, log on), sign out, email (not e-mail), workspace or organization or team (one of them). The verb pairs mean different things: **delete** is gone for good, **remove** takes something out of a container that still exists ("Remove from Design"), **archive** hides it and can be undone. Write the glossary into `ux-writing.json` at the repo root; the checker enforces it.
- **Sentence case.** Buttons, titles, headings, menus, tabs, labels, placeholders: only the first word and names are capitalized. "Delete account", not "Delete Account". It reads faster, it looks calmer, and nobody has to decide whether "to" or "With" gets a capital. Names keep their case ("Connect GitHub", "Pro plan"); list your product's names in the glossary so the rule doesn't lowercase them. If the product has chosen another casing, ui-casing owns that rule; follow it.
- **Front-load.** Start with the words that matter. Cut "In order to" (→ "To"), "Please note that", "It looks like", "Unfortunately", "You can", "There is/are". A sentence that starts with filler is a sentence whose first two words are wasted.
- **Write like a person.** Contractions ("can’t", "don’t", "you’ll"), active voice, "you" for the user, "we" sparingly for the product. Use typographic apostrophes and quotes (’ “ ”) and a real ellipsis (…) in UI copy.
- **Inclusive words.** allowlist and blocklist (not whitelist and blacklist), primary and replica (not master and slave), placeholder (not dummy), quick check (not sanity check), legacy (not grandfathered), everyone (not guys). Cut "simply", "just", "easy", "obviously": to someone who is stuck they say it should have been easy.
- **Device-neutral verbs.** "Select", "choose" or the thing's name, not "click" or "tap", unless the instruction only exists on one device.
- **Plurals with rules, not "(s)".** `plural(n, { one: "file", other: "files", zero: "No files" })` (Intl.PluralRules under the hood, so Polish's four forms and Arabic's six work too). Never "file(s)", never `n + " files"`, never concatenate a sentence from pieces (word order changes in translation); use one message with placeholders.
- **Placeholders show, labels tell.** A placeholder disappears on the first keystroke: it holds an example ("name@company.com"), never an instruction ("Please enter your email") and never the label.
- **Voice is constant, tone moves with the moment.** The product always sounds like the same person; how much warmth it shows depends on what just happened:

| Moment | Tone | Example |
| --- | --- | --- |
| Success | warm and brief; one exclamation mark at most | "Invite sent to Mira Sol" |
| Routine | neutral and plain | "Save changes" |
| Waiting | honest about progress and time | "Uploading 3 of 12 files…" |
| Error | calm and specific; no jokes, no exclamation marks; "sorry" only when it's our fault | "Couldn’t sync 3 files. Check your connection and try again." |
| Destructive | serious and exact; name the thing | "Delete “Q4 roadmap”?" |
| Onboarding | encouraging; one idea per screen | "Create your first project" |

## Workflow

### 1. Find the copy that makes people guess

```bash
node <this-skill>/scripts/check-ux-writing.mjs src
```

It reads every button, link, menu item, heading, dialog title, label, placeholder, toast, validation message and `<p>` in JSX/TSX, Vue, Svelte, Astro and HTML, plus English locale files (`en.json`, `locales/en/*.json`, `en-US.json` and friends, with keys like `buttons.submit` telling it the role), and lists vague buttons and links, "Are you sure?", generic and blaming errors (and `error.message` shown in the UI), Title Case in controls and headings, "please", one concept under several names across the project, spelled-out numbers, exclusive words, "(s)" plurals, and tone and length issues. `✗` is almost certainly a problem; `?` needs a look in context. `?` findings fold per file; `--all` lists each one. Read every finding before changing anything.

### 2. Write the glossary and the voice, once

Before rewriting strings, write `ux-writing.json` at the repo root (start from `examples/ux-writing.json`): the product's word for each concept and the variants it replaces, the names that keep their capitals, and the folders to skip. Pick the word most of the product already uses unless it's wrong; the checker's `terms` section says how often each variant appears. Add a short "UI writing" section to `CLAUDE.md` / `AGENTS.md` that points at it, so every future change follows it:

```markdown
## UI writing
Buttons are the verb and the thing ("Save changes"), errors say what happened and how to fix it, no "Are you sure?",
Sentence case, numerals, no "please" in controls. Terms and names: ux-writing.json. Check with
`node scripts/check-ux-writing.mjs src`.
```

### 3. Rewrite with the builders

Write each string from its facts, not from the old string. Copy `scripts/ux-writing.js` into the project (e.g. `src/lib/`) if you want the builders and the linter at runtime or in a build step; it's one ES module with no dependencies (about 31 KB of commented source, 12 KB gzipped).

```js
import { confirm, error, empty, toast, button, plural, fix, lint, TERMS } from "./lib/ux-writing.js";

confirm({ verb: "delete", thing: "Q4 roadmap", kind: "project", consequence: "its 12 pages and 38 comments", who: "everyone in Acme" });
// { title: "Delete “Q4 roadmap”?", body: "This permanently deletes its 12 pages and 38 comments for everyone in Acme. You can’t undo this.",
//   confirm: "Delete project", cancel: "Cancel", tone: "destructive" }
confirm({ verb: "archive", thing: "Q4 roadmap", undoable: true });   // { prefer: "undo", toast: { message: "Q4 roadmap archived", action: "Undo" } }
error({ what: "Your card was declined", fix: "try another card or contact your bank", code: 402 });
// { message: "Your card was declined. Try another card or contact your bank.", detail: "Error 402" }
empty({ thing: "project", purpose: "projects keep your team’s tasks, docs and files in one place" });
// { title: "No projects yet", body: "Projects keep your team’s tasks, docs and files in one place.", action: "Create project" }
toast({ verb: "remove", thing: "Ada Lin", where: "from Design", undo: true });   // { message: "Ada Lin removed from Design", action: "Undo" }
button("pay", "$240");                        // "Pay $240"
plural(3, { one: "invite", other: "invites" }) + " pending";   // "3 invites pending"
fix("Three people haven’t logged in yet", { terms: TERMS });     // "3 people haven’t signed in yet"
lint("OK", { role: "button" });               // [{ rule: "vague-button", sure: true, message: "“OK” doesn't say what happens…" }]
```

- **`fix()` applies only the safe rewrites** (Sentence case in controls, the glossary, numerals, no "please", contractions, inclusive words, filler cut, no exclamation in errors). What needs context — a vague button, "Are you sure?", a generic error — it leaves alone; `lint()` says what's needed, and the builders write it from the facts.
- **In locale files**, rewrite the English source and leave the other locales to translation; never edit a translated string to "fix" its English casing.
- **In React**, keep strings in one place (the locale file, or a `copy.ts` per feature) so the glossary has one surface to check; components render `t("projects.empty.title")`, never inline English mixed with variables.

### 4. Check the page itself

The checker reads source; the page is what people read. In the running app (or a story), open the console and run:

```js
const { scan, overlay } = await import("/src/lib/ux-writing.js");
scan(document.body);      // every visible string, linted by its role, plus .terms: concepts that appear under two names on this page
overlay(document.body);   // a wavy underline under each finding (red when sure, amber when not); hover it for the message and the rewrite
```

### 5. Verify

- **Read every screen top to bottom, out loud.** Each button should finish the sentence "I want to…"; each error should answer "what happened?" and "what do I do?".
- **Dialogs.** Every destructive confirmation names the thing in its title and repeats the verb on its button; no "Are you sure?", no "OK". Everything reversible uses Undo instead.
- **Errors.** Trigger each one you can (bad input, offline, a declined card, a 500): none says "Something went wrong" alone, none shows a code or `error.message` as the message.
- **Empty and filtered states.** Clear the data and filter to nothing: each says what goes here and offers the next step.
- **Terms.** `check-ux-writing.mjs` reports no `terms` findings with the glossary in place, and the product's emails and docs use the same words (search them).
- **Translation room.** Pseudo-localize (stretch every string by 35%, or switch to German): no button truncates, no label wraps under its field.
- **Run the checker again** and report what is fixed and what is left as `?` on purpose.

State what you could not check (the emails, the marketing site, translated locales, strings that come from the server), rather than implying it was.

## Edge cases

- **Strings from the server.** API error messages are written for developers. Map known codes to copy on the client (`{ card_declined: error({ what: "Your card was declined", fix: "…" }) }`) and fall back to a generic message with the code on a second line. Never render the server's text as-is.
- **Legal, regulated and brand copy.** Terms, privacy text, financial disclosures and trademarked taglines can have mandated wording or casing. List those folders in `ignore`, and flag rather than rewrite.
- **Names that look like Title Case.** "Smart Inbox", "Pro plan", "Google Calendar": put product and feature names in `names`, and the Sentence case rule keeps them.
- **"OK" that's right.** A notice with nothing to decide ("Your export is ready") can close with "Got it" or "Close"; an OS-style alert may need "OK" by platform convention. That's a `?` to accept, not a rule to break silently.
- **Short languages, long words.** Japanese and Chinese strings are shorter, German compounds longer; the character budgets are for English source. Leave the button room to grow instead of truncating translations.
- **Dynamic strings.** "Delete {name}?" is fine; "Delete " + name + "?" isn't (word order changes). Use one message with placeholders and ICU plurals; the checker reads `{{name}}`, `{name}` and `%{name}` as placeholders.
- **Voice products and chat.** Agent and assistant copy follows the same rules for its buttons, errors and confirmations; the agent's own replies are agent-chat's concern.
- **UK English.** The default term groups are spelling-neutral; add "canceled" or "cancelled", "organization" or "organisation" to the glossary as the product chose.

## Runtime reference

```
lint(text, { role, terms, names, context }) → [{ rule, sure, message, at, len, suggest? }]
  role       button | title | label | error | toast | empty | placeholder | tooltip | body (default)
  terms      your glossary { "sign in": ["log in", "login"] } (lint enforces it only when given)
  names      words that keep their capitals ("Acme", "Smart Inbox")
  context    { verb, thing, kind }: lets lint suggest the specific rewrite for "OK" or "Are you sure?"
  rules      vague-button · vague-link · vague-toast · are-you-sure · generic-error · blame · no-fix · exclamation
             title-case · please · terms · numerals · contractions · inclusive · front-load · placeholder · plural · length
fix(text, { role, terms, names }) → string      every safe rewrite at once
button(verb, thing, { names }) → "Delete project"
confirm({ verb, thing, kind, consequence, who, undoable }) → { title, body, confirm, cancel, tone } | { prefer: "undo", toast }
error({ what, why, fix, code }) → { message, detail?, tone }
empty({ thing, things, purpose, query, action }) → { title, body, action }
toast({ verb, thing, where, undo }) → { message, action?, tone }
plural(n, { one, other, zero, few, many, two }, locale) → "3 files"
sentenceCase(text, { names }) · titleWords(text) · isTitleCase(text) · numerals(text) · contractions(text)
dropPlease(text) · frontLoad(text) · inclusive(text) · readability(text) → { words, sentences, longest, grade }
glossary(terms) → { find(text), replace(text), check(strings) → [{ word, variants }] }
scan(root, { terms, names, visible }) → [{ el, role, text, issues }] with .terms (concepts under two names on the page)
overlay(root, opts) → { el, findings, remove() }        dev only: wavy underlines with the message and rewrite
squiggle(color) → data URL of the 6 × 4 px wavy underline
constants   LIMITS (words and characters per role) · TONE (per moment) · TERMS (the default term groups)
```

## Checker reference

```
node scripts/check-ux-writing.mjs [dirs…] [options]
  --only <rules>   comma separated: vague, are-you-sure, errors, title-case, please, terms,
                   numerals, inclusive, plural, tone
  --json           machine-readable output
  --check          exit 1 when there are ✗ findings (CI, pre-commit)
  --all            list every ? finding instead of folding them per file
```

It reads JSX/TSX, JS/TS, Vue, Svelte, Astro and HTML (elements by name: `<Button>`, `<a>`, `<Link>`, `<DropdownMenuItem>`, `<DialogTitle>`, `<h1>`–`<h6>`, `<Label>`, `<FormMessage>`, `<p>`…; copy attributes: `label`, `title`, `placeholder`, `aria-label`, `confirmText`…; calls: `toast()`, `toast.error()`, `alert()`, `confirm()`, `setError()`, zod and yup messages; Lingui `t\`…\`` and `<Trans>`), and English locale JSON, where the key path gives the role. It skips `node_modules`, build folders, dot-folders, tests, stories, fixtures, seeds and minified bundles. With `ux-writing.json` at a scanned root it enforces that glossary (every banned variant is `✗`) and its `names` and `ignore`; without one it reports concepts that appear under more than one name across the project. With `ui-casing.json` it uses its names and skips the Title Case rule for roles whose casing isn't Sentence case. The rules live in `ux-writing.js` beside it: copy both files. It is a regex heuristic, not a parser: it can't see strings built at runtime or fetched from the server, it reads the role from the element or key name (a `<span>` styled as a button is invisible to it), and it doesn't know your product's names until you list them. Confirm each finding in context.
