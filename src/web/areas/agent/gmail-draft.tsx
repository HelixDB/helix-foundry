import "./gmail-draft.css";
import {
  Suspense,
  lazy,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
  type Ref,
} from "react";
import { useLocation } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Check,
  ChevronDown,
  CircleAlert,
  LoaderCircle,
  RotateCw,
  SquarePen,
  TriangleAlert,
} from "lucide-react";
import { GMAIL_LINK_TEXT } from "../../../shared/gmail-link";
import type { SendFoundryGmailDraftRequest } from "../../../shared/wfe";
import { ApiError, errorText } from "../../api";
import { trackEvent } from "../../analytics";
import {
  Button,
  CopyButton,
  DropdownMenu,
  MenuItem,
  SkeletonText,
  cx,
  useDelayedFlag,
  useNow,
  usePreview,
} from "../../kit";
import { useWorkspace } from "../../ui";
import { startGmail, type GmailBackState } from "../data/gmail-api";
import { tabStorage } from "../data/sign-ins";
import { useAreaAccess } from "../workspace/roles-access";
import { DENY } from "./gmail-asks";
import {
  closeMailDraft,
  mailDraftQuery,
  sendMailDraft,
  sendingMail,
  useKeptEdit,
  type MailDraftRead,
} from "./gmail-draft-api";
import { forgetEdits, keepEdit, steer } from "./gmail-draft-edits";
import {
  ALLOW_ONCE,
  REFUSAL_TEXT,
  SETTLES_MS,
  askedOf,
  emailIn,
  fieldsOf,
  firstName,
  founderChanged,
  heldBy,
  mailLines,
  mailTitle,
  placeholders,
  sendFailure,
  sendingCovers,
  someOf,
  unsendable,
  type Fields,
  type MailDraft,
  type MailLine,
  type MailQuestion,
} from "./gmail-drafts";
import { PromptInput } from "./prompt-input";

// An email Founder drafted, on a card in the turn that last drafted it: its
// person reads it whole, changes it, and finishes with it, has Founder change
// it (Steer) or presses Send. Only that press sends, once, and exactly the
// words on the card: no key does, a Send is never repeated, and what became
// of it is read. Every word here is Founder's or an email's, shown as plain
// text. It never takes the focus as it shows.

// The drafts whose cards showed, for one event each.
const shown = new Set<string>();

const GoogleWords = lazy(() => import("./google-words"));

export default function GmailDraftCard({
  id,
  threadId,
  turnId,
  revision,
  busy,
  onNavigate,
}: {
  id: string;
  threadId: string;
  turnId: string;
  // What the turn left it at: an older one is read again.
  revision: number;
  // Founder is working on its chat.
  busy: boolean;
  onNavigate?: () => void;
}) {
  const { id: ws, user } = useWorkspace(),
    qc = useQueryClient();
  const read = useQuery(mailDraftQuery(qc, ws, threadId, id)),
    d = read.data;
  const behind = !!d && d !== "gone" && d.revision < revision;
  useEffect(() => {
    if (behind) void read.refetch();
  }, [behind, revision]);
  // Once Founder is done, it waits to be read again, by any read since.
  const [stale, setStale] = useState(busy),
    doneAt = useRef(Infinity);
  if (busy && !stale) setStale(true);
  useEffect(() => {
    if (busy || !stale) return;
    doneAt.current = Date.now();
    void read.refetch();
    return () => {
      doneAt.current = Infinity;
    };
  }, [busy, stale]);
  useEffect(() => {
    if (read.dataUpdatedAt >= doneAt.current) setStale(false);
  }, [read.dataUpdatedAt]);
  const settled =
    d === "gone" || d?.state.kind === "sent" || d?.state.kind === "done";
  useEffect(() => {
    if (settled) forgetEdits({ ids: [id] });
  }, [settled, id]);
  if (d === "gone")
    return (
      <Frame title="Email draft">
        <p className="ag-mail-note">
          This draft was deleted. Foundry keeps drafts for 30 days.
        </p>
      </Frame>
    );
  if (!d)
    return (
      <Frame title="Email draft">
        {read.isError ? (
          <div className="ag-mail-line">
            <p className="ag-mail-note" role="alert">
              {errorText(read.error)}
            </p>
            <Button size="sm" onClick={() => void read.refetch()}>
              Try again
            </Button>
          </div>
        ) : (
          <SkeletonText lines={4} />
        )}
      </Frame>
    );
  // A later turn changed it, and shows it.
  if (d.turnId !== turnId) return null;
  return (
    <Card
      key={user.id}
      draft={d}
      working={busy || stale || behind}
      unread={!busy && (stale || behind) && read.isError}
      reread={async () => {
        const r = await read.refetch();
        return r.isError ? undefined : r.data;
      }}
      onNavigate={onNavigate}
    />
  );
}

/**
 * What stands in the way of the last press, over the buttons; `yields` to why
 * the draft itself says nothing was sent, once that is read.
 */
type Problem = { text: string; yields?: boolean } | null;

function Card({
  draft: d,
  working,
  unread,
  reread,
  onNavigate,
}: {
  draft: MailDraft;
  // Founder may be changing it: nothing here does until it is read again.
  working: boolean;
  // It couldn't be read again since.
  unread: boolean;
  // Undefined when it couldn't be.
  reread: () => Promise<MailDraftRead | undefined>;
  onNavigate?: () => void;
}) {
  const { id: ws, user } = useWorkspace(),
    qc = useQueryClient(),
    location = useLocation(),
    preview = usePreview(),
    mayEdit = useAreaAccess("founder") === "edit";
  const kept = useKeptEdit(user.id, d.id),
    held = heldBy(d, kept);
  // Back from Google, which wasn't asked to let Foundry send.
  const back = (location.state as Partial<GmailBackState> | null)?.gmailDraft,
    unticked = back?.id === d.id && !back.sends && d.sending !== "ready";
  const [pending, setPending] = useState<"send" | "close" | null>(null),
    [problem, setProblem] = useState<Problem>(() =>
      unticked
        ? {
            text: "Google wasn’t asked to let Foundry send, so nothing was sent.",
          }
        : null,
    ),
    // Google's page is the next step.
    [toGoogle, setToGoogle] = useState(false),
    // The question of Google's its person went back to the email from.
    [editing, setEditing] = useState(""),
    [addsCc, setAddsCc] = useState(false);
  const article = useRef<HTMLElement>(null),
    pressed = useRef(false);
  useEffect(() => {
    if (preview || shown.has(d.id)) return;
    shown.add(d.id);
    trackEvent("gmail_draft_shown");
  }, []);

  const { state } = d;
  const question = askedOf(d, kept),
    asking = question?.id === editing ? null : question;
  const open = state.kind === "open" || state.kind === "asking";
  const view = asking
    ? "asking"
    : pending === "send"
      ? "sending"
      : open
        ? "open"
        : state.kind;
  // While Google asks, and once it is sent, it is the email that goes,
  // whatever this tab holds: a yes sends that one.
  const fields = asking || !open ? fieldsOf(d.email) : held.fields,
    email = emailIn(d, fields);
  // The button pressed is gone with what it was pressed on: the card keeps
  // the focus, so a keyboard goes on from here.
  useLayoutEffect(() => {
    if (!pressed.current) return;
    if (document.activeElement === document.body)
      article.current?.focus({ preventScroll: true });
  }, [view, toGoogle]);

  const set = (patch: Partial<Fields>) => {
    setProblem(null);
    keepEdit(
      user.id,
      d.id,
      { workspaceId: ws, threadId: d.threadId },
      {
        revision: d.revision,
        fields: { ...fields, ...patch },
        ...(held.mine ? { mine: held.mine } : {}),
      },
    );
  };

  const send = async (
    what:
      | { email: ReturnType<typeof emailIn> }
      | { answer: { questionId: string; value: string } },
  ) => {
    if (pending) return;
    setPending("send");
    setProblem(null);
    try {
      const next = await sendMailDraft(qc, ws, d, {
        revision: d.revision,
        ...what,
      } satisfies SendFoundryGmailDraftRequest);
      // The WFE has it now, but for the hidden characters it took out: that
      // email isn't kept until it is sent.
      if (next.state.kind === "open" && next.state.refusal === "cleaned")
        keepEdit(
          user.id,
          d.id,
          { workspaceId: ws, threadId: d.threadId },
          { revision: next.revision, fields: fieldsOf(next.email) },
        );
      else forgetEdits({ ids: [d.id] });
      setPending(null);
    } catch (e) {
      const why = sendFailure(e),
        refused = e instanceof ApiError && e.status < 500;
      // Whatever became of it, what is there now says: a Send that didn't
      // answer may have gone, so it is read until it can be, never sent again.
      const now = await reread();
      if (!now && !refused)
        sendingMail(qc, ws, d, "email" in what ? what.email : d.email);
      // Its question can't be answered any more: back to the email.
      if (why === "question_closed" && "answer" in what)
        setEditing(what.answer.questionId);
      setPending(null);
      if (why === "needs_permission" || why === "needs_sign_in")
        setToGoogle(true);
      // Shown once it can be sent again.
      else
        setProblem({
          text:
            why === "changed"
              ? "This email changed since you read it. Read it again, then press Send. Nothing was sent."
              : why === "question_closed"
                ? "Google’s question ran out. Press Send again. Nothing was sent."
                : why === "off"
                  ? "Foundry doesn’t send email in this workspace now. Nothing was sent."
                  : `${errorText(e)}${refused ? " Nothing was sent." : ""}`,
          yields: !refused || why === "changed",
        });
    }
  };
  const close = async () => {
    if (pending) return;
    setPending("close");
    setProblem(null);
    try {
      await closeMailDraft(qc, ws, d, email);
    } catch (e) {
      setProblem({
        text:
          sendFailure(e) === "changed"
            ? "This email changed since you read it. Read it again, then press Done."
            : errorText(e),
      });
      void reread();
    } finally {
      setPending(null);
    }
  };

  const title = mailTitle(d, email),
    name = d.people.get((email.to[0] ?? "").toLowerCase()) ?? "",
    copies = d.copies && (
      <p className="ag-mail-note">
        {state.kind === "sent" ? "An earlier copy" : "A copy"} may be in your
        Gmail drafts. {d.draftsUrl && <Out href={d.draftsUrl}>Open drafts</Out>}
      </p>
    );

  if (state.kind === "sent" || state.kind === "done")
    return (
      <Frame title={title} ref={article}>
        {state.kind === "sent" ? (
          <div className="ag-mail-line" role="status">
            <p className="ag-mail-sent">
              <Check size={15} aria-hidden />
              <span>Sent to {someOf([...d.email.to, ...d.email.cc])}</span>
            </p>
            {state.threadUrl ? (
              <Out href={state.threadUrl}>{GMAIL_LINK_TEXT}</Out>
            ) : (
              d.sentUrl && <Out href={d.sentUrl}>Open Sent mail</Out>
            )}
          </div>
        ) : (
          <div className="ag-mail-line" role="status">
            <p className="ag-mail-note">
              You finished with this draft. Nothing was sent.
            </p>
            <CopyButton
              size="sm"
              variant="ghost"
              text={d.email.body}
              what="the email"
            >
              Copy text
            </CopyButton>
          </div>
        )}
        {state.kind === "sent" && !state.threadUrl && (
          <p className="ag-mail-note">
            Google’s answer was lost, but the draft has left your Gmail drafts.
          </p>
        )}
        {copies}
      </Frame>
    );

  const lines = mailLines(d, email),
    locked = working || !mayEdit || view !== "open" || !!pending,
    // An unanswered question of Google's may have been led by the email.
    why = d.why && state.kind !== "asking" ? d.why : "",
    mine = held.mine && emailIn(d, held.mine),
    changes =
      mine && open && !asking
        ? founderChanged(mine, d.email)
        : { people: "", text: false },
    changed = [
      fields.to === fieldsOf(d.email).to && fields.cc === fieldsOf(d.email).cc
        ? changes.people
        : "",
      !held.edited && changes.text ? "Founder changed the text." : "",
    ].filter(Boolean),
    blanks = placeholders(fields.body),
    wrong = open && !asking ? unsendable(email) : undefined,
    // It is of the email as it was sent: an edit answers it. What Foundry
    // cleaned is an edit itself.
    refusal =
      state.kind === "open" && (!held.edited || state.refusal === "cleaned")
        ? state.refusal
        : undefined,
    said = refusal ? REFUSAL_TEXT[refusal] : "",
    trouble = problem?.yields ? said || problem.text : (problem?.text ?? said),
    // The refusal says itself that it may have been sent.
    checks = lines.email.filter(
      (l) => l.about.kind !== "maybe_sent" || trouble !== REFUSAL_TEXT.gone,
    );
  return (
    <Frame title={title} ref={article} ruled>
      {why && !asking && <p className="ag-mail-why">{why}</p>}
      {changed.length > 0 && !locked && (
        <div className="ag-mail-changed">
          <p>{changed.join(" ")}</p>
          <Button
            size="sm"
            variant="ghost"
            onClick={() => held.mine && set(held.mine)}
          >
            Undo
          </Button>
        </div>
      )}
      <div className="ag-mail-who">
        <Field
          label="To"
          value={fields.to}
          readOnly={locked}
          onChange={(to) => set({ to })}
        >
          {!fields.cc && !addsCc && !locked && (
            <button
              type="button"
              className="ag-mail-cc"
              onClick={() => setAddsCc(true)}
            >
              Add Cc
            </button>
          )}
        </Field>
        {(fields.cc || addsCc) && (
          <Field
            label="Cc"
            value={fields.cc}
            readOnly={locked}
            focused={addsCc}
            onChange={(cc) => set({ cc })}
          />
        )}
        {!d.reply && (
          <Field
            label="Subject"
            value={fields.subject}
            readOnly={locked}
            onChange={(subject) => set({ subject })}
          />
        )}
        <Lines lines={lines.recipients} />
      </div>
      <Body
        value={fields.body}
        readOnly={locked}
        onChange={(body) => set({ body })}
      />
      {d.below.trim() && (
        <details
          key={String(refusal === "below")}
          className="ag-mail-below"
          open={refusal === "below"}
        >
          <summary>
            {d.reply
              ? "Gmail adds the email you answer below"
              : "Gmail adds more text below"}
          </summary>
          {d.reply && (
            <p className="ag-mail-note">
              It goes with its pictures and formatting.
            </p>
          )}
          <p className="ag-mail-below-text">{d.below}</p>
        </details>
      )}
      <Lines lines={checks} />
      {blanks.length > 0 && !locked && (
        <p className="ag-mail-note">
          Fill in {someOf(blanks)} before you send.
        </p>
      )}
      {wrong?.shown && !locked && <p className="ag-mail-wrong">{wrong.why}</p>}
      {trouble && (view === "open" || asking) && !toGoogle && (
        <p className="ag-mail-wrong" role="alert">
          {trouble}
        </p>
      )}
      {open && !asking && copies}
      {!mayEdit ? null : view === "sending" ? (
        pending ? (
          <Buttons>
            <Button variant="primary" pending>
              Send
            </Button>
          </Buttons>
        ) : (
          <Unsettled draft={d} reread={reread} onNavigate={onNavigate} />
        )
      ) : toGoogle ? (
        <ToGoogle
          draft={d}
          onNavigate={onNavigate}
          onCancel={() => setToGoogle(false)}
        />
      ) : asking ? (
        <Asks
          question={asking}
          pressed={pressed.current}
          pending={!!pending}
          onAnswer={(value) => {
            pressed.current = true;
            void send({ answer: { questionId: asking.id, value } });
          }}
          onEdit={() => {
            pressed.current = true;
            setEditing(asking.id);
          }}
        />
      ) : (
        <>
          <Waits working={working} unread={unread} reread={reread} />
          <Buttons>
            <Button
              icon={Check}
              pending={pending === "close"}
              disabled={working}
              onClick={() => {
                pressed.current = true;
                void close();
              }}
            >
              Done
            </Button>
            <Button
              icon={SquarePen}
              disabled={working}
              onClick={() =>
                steer({
                  threadId: d.threadId,
                  draftId: d.id,
                  placeholder: d.reply
                    ? `What should Founder change in the reply${firstName(name) ? ` to ${firstName(name)}` : ""}?`
                    : "What should Founder change in this email?",
                })
              }
            >
              Steer
            </Button>
            <Button
              variant="primary"
              disabled={working || !!wrong?.shown}
              disabledReason={
                working || wrong?.shown
                  ? undefined
                  : (wrong?.why ??
                    (d.sending === "off"
                      ? "Foundry doesn’t send email in this workspace now."
                      : undefined))
              }
              onClick={() => {
                pressed.current = true;
                if (d.sending === "ready") void send({ email });
                else setToGoogle(true);
              }}
            >
              Send
            </Button>
          </Buttons>
        </>
      )}
    </Frame>
  );
}

/** The card: Gmail's mark, what the email is, whole on hover and focus, and the rest. */
function Frame({
  title,
  ruled = false,
  ref,
  children,
}: {
  title: string;
  // A line under the title, over an email shown whole.
  ruled?: boolean;
  ref?: Ref<HTMLElement>;
  children: ReactNode;
}) {
  const at = useId();
  return (
    <article
      ref={ref}
      tabIndex={-1}
      className={cx("ag-mail", ruled && "is-ruled")}
      aria-labelledby={at}
      data-replay-block
    >
      <header className="ag-mail-head">
        <img src="/connectors/gmail.svg" alt="" width={24} height={18} />
        <h4 id={at} title={title} tabIndex={0}>
          {title}
        </h4>
      </header>
      {children}
    </article>
  );
}

/** Brings what took the buttons' place into view: it is taller than they were. */
const intoView = (el: Element | null) =>
  el?.scrollIntoView({ block: "nearest" });

const Buttons = ({ children }: { children: ReactNode }) => (
  <div className="ag-mail-foot">{children}</div>
);

/** A link to their Gmail, one Foundry made. */
const Out = ({ href, children }: { href: string; children: ReactNode }) => (
  <a
    className="ag-mail-out"
    href={href}
    target="_blank"
    rel="noopener noreferrer"
  >
    {children}
  </a>
);

/**
 * A line of the email: all of what it holds shows, however long, and it takes
 * no line break. Enter does nothing here.
 */
function Field({
  label,
  value,
  readOnly,
  focused = false,
  onChange,
  children,
}: {
  label: string;
  value: string;
  readOnly: boolean;
  // Its person just asked for it.
  focused?: boolean;
  onChange: (value: string) => void;
  children?: ReactNode;
}) {
  const input = useRef<HTMLTextAreaElement>(null);
  useEffect(() => {
    if (focused) input.current?.focus();
  }, []);
  return (
    <div className={cx("ag-mail-field", readOnly && "is-off")}>
      <label>
        <span>{label}</span>
        <PromptInput
          inputRef={input}
          minRows={1}
          maxRows={Infinity}
          value={value}
          readOnly={readOnly}
          autoComplete="off"
          spellCheck={label === "Subject"}
          onChange={(e) =>
            onChange(
              e.target.value.replace(
                /\s*\n+/g,
                label === "Subject" ? " " : ", ",
              ),
            )
          }
          onKeyDown={(e) => {
            if (e.key === "Enter") e.preventDefault();
          }}
        />
      </label>
      {children}
    </div>
  );
}

function Body({
  value,
  readOnly,
  onChange,
}: {
  value: string;
  readOnly: boolean;
  onChange: (value: string) => void;
}) {
  return (
    <PromptInput
      inputRef={useRef<HTMLTextAreaElement>(null)}
      className={cx("ag-mail-body", readOnly && "is-off")}
      aria-label="Email"
      minRows={3}
      maxRows={Infinity}
      value={value}
      readOnly={readOnly}
      onChange={(e) => onChange(e.target.value)}
    />
  );
}

/** What to check: the warnings in one strip, then what is only worth knowing. */
function Lines({ lines }: { lines: readonly MailLine[] }) {
  const warnings = lines.filter((l) => l.warning),
    notes = lines.filter((l) => !l.warning);
  return (
    <>
      {warnings.length > 0 && (
        <div className="ag-mail-warn">
          <TriangleAlert size={14} aria-hidden />
          <div>
            {warnings.map((l, i) => (
              <p key={i}>
                <Named line={l} />
              </p>
            ))}
          </div>
        </div>
      )}
      {notes.map((l, i) => (
        <p key={i} className="ag-mail-note">
          <Named line={l} />
        </p>
      ))}
    </>
  );
}

/** A line with the address or link it is about marked. */
function Named({ line: { text, about } }: { line: MailLine }) {
  const what =
      about.kind === "address"
        ? about.address
        : about.kind === "host"
          ? about.host
          : "",
    i = what ? text.toLowerCase().lastIndexOf(what.toLowerCase()) : -1;
  return i < 0 ? (
    text
  ) : (
    <>
      {text.slice(0, i)}
      <strong>{text.slice(i, i + what.length)}</strong>
      {text.slice(i + what.length)}
    </>
  );
}

/** Why the card waits: Founder is at work, or it couldn't be read since. */
function Waits({
  working,
  unread,
  reread,
}: {
  working: boolean;
  unread: boolean;
  reread: () => void;
}) {
  const shown = useDelayedFlag(working);
  return unread ? (
    <div className="ag-mail-line">
      <p className="ag-mail-note" role="alert">
        This email couldn’t be read again.
      </p>
      <Button size="sm" icon={RotateCw} onClick={reread}>
        Try again
      </Button>
    </div>
  ) : (
    shown && (
      <p className="ag-mail-note" role="status">
        Founder is working on this chat.
      </p>
    )
  );
}

/**
 * A Send no one knows the end of: read until Google says, and after two
 * minutes said plainly, with nothing that could send it twice.
 */
function Unsettled({
  draft: d,
  reread,
  onNavigate,
}: {
  draft: MailDraft;
  reread: () => Promise<unknown>;
  onNavigate?: () => void;
}) {
  const now = useNow(1000),
    [checking, setChecking] = useState(false);
  const late = now - d.updatedAt > SETTLES_MS,
    ended = late && d.sending === "needs_sign_in";
  if (!late)
    return (
      <p className="ag-mail-note is-busy" role="status">
        <LoaderCircle size={14} className="hf-spin" aria-hidden />
        Checking with Google whether this was sent…
      </p>
    );
  return (
    <>
      <p className="ag-mail-note" role="status">
        We can’t tell yet whether this was sent.{" "}
        {ended
          ? "Google ended your sign-in: sign in again to find out."
          : "Google couldn’t be asked."}
      </p>
      <Buttons>
        <CopyButton text={d.email.body} what="the email">
          Copy text
        </CopyButton>
        {d.sentUrl && (
          <a
            className="hf-btn hf-btn--secondary hf-btn--md"
            href={d.sentUrl}
            target="_blank"
            rel="noopener noreferrer"
          >
            Open Sent mail
          </a>
        )}
        {ended ? (
          <Google draft={d} onNavigate={onNavigate}>
            Sign in again
          </Google>
        ) : (
          <Button
            pending={checking}
            onClick={async () => {
              setChecking(true);
              await reread();
              setChecking(false);
            }}
          >
            Check again
          </Button>
        )}
      </Buttons>
    </>
  );
}

/**
 * What Google asks before it lets a Send go on, in its own words, over its
 * choices, which act at once. They start at the left, so none is where Send
 * was pressed.
 */
function Asks({
  question: q,
  pressed,
  pending,
  onAnswer,
  onEdit,
}: {
  question: MailQuestion;
  // It follows a press on the card, here and now.
  pressed: boolean;
  pending: boolean;
  onAnswer: (value: string) => void;
  onEdit: () => void;
}) {
  const at = useId(),
    [chosen, setChosen] = useState(""),
    answer = (value: string) => {
      setChosen(value);
      onAnswer(value);
    },
    label = (value: string) => q.choices.find((c) => c.value === value)?.label,
    // One Foundry can't explain isn't offered.
    always = q.choices.flatMap((c) => {
      const covers = sendingCovers(q, c.value);
      return covers ? [{ ...c, covers }] : [];
    });
  return (
    <section className="ag-mail-ask" aria-labelledby={at}>
      <p id={at} className="ag-mail-ask-title" role="status">
        {q.saving
          ? "Google asks before this is saved in your Gmail drafts, then sent"
          : "Google asks before this is sent"}
      </p>
      {/* Nothing is answered before its question can be read. */}
      <Suspense fallback={<SkeletonText lines={2} />}>
        {q.choices.length ? (
          <GoogleWords message={q.message} title={q.title} />
        ) : (
          <p className="ag-mail-wrong">
            Google’s question couldn’t be shown. Go back to the email and press
            Send again.
          </p>
        )}
        <div
          ref={pressed ? intoView : undefined}
          className="ag-mail-foot is-start"
        >
          {label(DENY) && (
            <Button
              pending={pending && chosen === DENY}
              disabled={pending && chosen !== DENY}
              onClick={() => answer(DENY)}
            >
              {label(DENY)}
            </Button>
          )}
          {label(ALLOW_ONCE) && (
            <span className="ag-mail-allow">
              <Button
                variant="primary"
                pending={pending && chosen !== DENY}
                disabled={pending && chosen === DENY}
                onClick={() => answer(ALLOW_ONCE)}
              >
                {label(ALLOW_ONCE)}
              </Button>
              {always.length > 0 && !pending && (
                <DropdownMenu
                  label="Always allow"
                  align="start"
                  side="top"
                  trigger={<ChevronDown size={16} aria-hidden />}
                  triggerClassName="hf-btn hf-btn--secondary hf-btn--md hf-btn--icon"
                >
                  {always.map((c) => (
                    <MenuItem key={c.value} onSelect={() => answer(c.value)}>
                      <span className="ag-mail-always">
                        <strong>{c.label}</strong>
                        <span>{c.covers}</span>
                      </span>
                    </MenuItem>
                  ))}
                  <p className="ag-mail-always-note">
                    Foundry sends only the emails you press Send on.
                  </p>
                </DropdownMenu>
              )}
            </span>
          )}
          <Button variant="ghost" disabled={pending} onClick={onEdit}>
            Edit again
          </Button>
        </div>
      </Suspense>
    </section>
  );
}

/** In the buttons' place at the first Send: what Google is asked, and what comes back. */
function ToGoogle({
  draft,
  onNavigate,
  onCancel,
}: {
  draft: MailDraft;
  onNavigate?: () => void;
  onCancel: () => void;
}) {
  const ended = draft.sending === "needs_sign_in";
  return (
    <section className="ag-mail-ask" ref={intoView}>
      <div role="status">
        <p className="ag-mail-ask-title">
          {ended ? "Google ended your sign-in" : "Google needs your OK first"}
        </p>
        <p className="ag-mail-ask-text">
          {ended
            ? "Sign in again, and allow Foundry to manage drafts and send email as you. "
            : "Allow Foundry to manage drafts and send email as you. "}
          You’ll come back to this draft; nothing is sent until you press Send
          again.
        </p>
      </div>
      <Google draft={draft} onNavigate={onNavigate} onCancel={onCancel}>
        Continue to Google
      </Google>
    </section>
  );
}

/** Leaves for Google's page, to come back to this draft, or says why it can't. */
function Google({
  draft,
  onNavigate,
  onCancel,
  children,
}: {
  draft: MailDraft;
  onNavigate?: () => void;
  onCancel?: () => void;
  children: ReactNode;
}) {
  const { id: ws } = useWorkspace(),
    location = useLocation();
  const [leaving, setLeaving] = useState(false),
    [error, setError] = useState("");
  const leave = async () => {
    setLeaving(true);
    setError("");
    try {
      window.location.assign(
        await startGmail(ws, tabStorage(), {
          send: true,
          back: {
            draftId: draft.id,
            // A phone's drawer doesn't open with its page: Founder's own does.
            path: onNavigate
              ? `/ask?chat=${encodeURIComponent(draft.threadId)}`
              : location.pathname + location.search,
          },
        }),
      );
    } catch (e) {
      setError(errorText(e));
      setLeaving(false);
    }
  };
  const button = (
    <Button
      variant={onCancel ? "primary" : "secondary"}
      pending={leaving}
      onClick={() => void leave()}
    >
      {children}
    </Button>
  );
  return (
    <>
      {error && (
        <p className="ag-mail-wrong" role="alert">
          <CircleAlert size={14} aria-hidden /> {error}
        </p>
      )}
      {onCancel ? (
        <Buttons>
          <Button onClick={onCancel}>Not now</Button>
          {button}
        </Buttons>
      ) : (
        button
      )}
    </>
  );
}
