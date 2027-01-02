import ReactMarkdown, { type Components } from "react-markdown";

// The words of a question of Google's, set apart as its own: over a read of
// mail (gmail-approval.tsx) and an email Founder drafted (gmail-draft.tsx).
// Loaded on its own (react-markdown), when a question shows.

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

export default function GoogleWords({
  id,
  message,
  title,
}: {
  id?: string;
  // Markdown.
  message: string;
  title: string;
}) {
  return (
    <div id={id} className="ag-google-words">
      <p className="ag-google-from">
        From Google. It may include words from the email.
      </p>
      <blockquote>
        <ReactMarkdown components={INERT} remarkPlugins={PLUGINS}>
          {message}
        </ReactMarkdown>
        {title.trim() && <p>{title}</p>}
      </blockquote>
    </div>
  );
}
