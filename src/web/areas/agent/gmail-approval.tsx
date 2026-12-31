import { useId, type ReactNode } from "react";
import ReactMarkdown, { type Components } from "react-markdown";
import { Mail } from "lucide-react";
import { Button, cx } from "../../kit";
import { ASK_TOOL, approvalCovers, type GmailAsk } from "./gmail-asks";

// Google's own questions before Founder reads some of a person's Gmail:
// every one at once, each Google's words in a box of their own over the
// choices Google gives, then one Send for them all. Nothing is chosen,
// recommended or focused for them, choosing sends nothing, and it isn't a
// form, so Enter doesn't either. Loaded on its own (react-markdown), when a
// question shows.

// Google's Markdown quotes what a stranger wrote in an email, and what the
// card doesn't show the person can't weigh: a subject that opens a link and
// another that closes it would take every one between them for its address,
// and a fence's first line, or a link's definition, shows nowhere. So of
// CommonMark only lines, breaks, bold and escapes are read, and all else
// stays the characters it is, HTML too.
const UNREAD = [
  "autolink",
  "blockQuote",
  "codeFenced",
  "codeIndented",
  "codeText",
  "definition",
  "headingAtx",
  "htmlFlow",
  "htmlText",
  "labelEnd",
  "labelStartImage",
  "labelStartLink",
  "list",
  "setextUnderline",
  "thematicBreak",
];
function plain(this: { data(): object }) {
  // Read by remark-parse, as remark-gfm's own extensions are.
  const data: { micromarkExtensions?: object[] } = this.data();
  (data.micromarkExtensions ??= []).push({ disable: { null: UNREAD } });
}
const PLUGINS = [plain];
const INERT: Components = { em: ({ children }) => <>{children}</> };

export default function GmailApproval({
  asks,
  picked,
  onPick,
  pending,
  disabled,
  error,
  onSend,
}: {
  asks: readonly GmailAsk[];
  // The value chosen for each question, by its id.
  picked: Readonly<Record<string, string>>;
  onPick: (id: string, value: string) => void;
  pending: boolean;
  // Sending can't be done now (an action of the thread is running).
  disabled: boolean;
  // Why the last send failed.
  error?: ReactNode;
  onSend: () => void;
}) {
  const at = useId();
  return (
    <section
      className="ag-asked ag-google"
      aria-label="Google’s question"
      data-replay-block
    >
      <div className="ag-google-head">
        <p className="ag-asked-title">
          <Mail size={15} aria-hidden />
          Google asks before Founder reads this
        </p>
        <p className="ag-card-text">
          Your company’s Google settings want your approval for mail from
          outside it. No email, and nothing Founder says, should decide this for
          you.
        </p>
      </div>
      {asks.map((ask, i) => {
        const group = `${at}-${i}`;
        return (
          <div
            key={ask.id}
            className="ag-google-ask"
            role="radiogroup"
            aria-labelledby={`${group}-tool`}
            aria-describedby={`${group}-words`}
          >
            <p id={`${group}-tool`} className="ag-google-tool">
              {asks.length > 1 && `${i + 1}. `}
              {ASK_TOOL[ask.tool]}
            </p>
            <div id={`${group}-words`} className="ag-google-words">
              <p className="ag-google-from">
                From Google. It may include words from the email.
              </p>
              <blockquote>
                <ReactMarkdown components={INERT} remarkPlugins={PLUGINS}>
                  {ask.message}
                </ReactMarkdown>
                {ask.title.trim() && <p>{ask.title}</p>}
              </blockquote>
            </div>
            <div className="ag-google-choices">
              {ask.choices.map((c, j) => {
                const chosen = picked[ask.id] === c.value,
                  covers = chosen && approvalCovers(ask.tool, c.value);
                return (
                  <div
                    key={c.value}
                    className={cx("ag-google-choice", chosen && "is-chosen")}
                  >
                    <label>
                      <input
                        type="radio"
                        name={group}
                        checked={chosen}
                        disabled={pending}
                        aria-describedby={
                          covers ? `${group}-${j}-covers` : undefined
                        }
                        onChange={() => onPick(ask.id, c.value)}
                      />
                      <span>{c.label}</span>
                    </label>
                    {covers && <p id={`${group}-${j}-covers`}>{covers}</p>}
                  </div>
                );
              })}
            </div>
          </div>
        );
      })}
      {error}
      <div className="ag-google-foot">
        <p className="ag-note">Founder’s reply continues after you answer.</p>
        <Button
          variant="primary"
          size="sm"
          pending={pending}
          disabled={disabled || asks.some((a) => !picked[a.id])}
          onClick={onSend}
        >
          Send to Google
        </Button>
      </div>
    </section>
  );
}
