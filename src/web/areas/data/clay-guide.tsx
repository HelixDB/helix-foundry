import { Copy, Sheet } from "lucide-react";
import { Button } from "../../kit";
import { useWorkspace } from "../../ui";
import { Callout } from "../ontology/parts";
import { clayBodyExample, eventSourceSendUrl } from "./event-source-prompt";

// How a Clay table sends its rows to a Clay source (kind clay): an HTTP API
// column (Clay's Growth and Enterprise plans) POSTs each row to the source's
// HTTP door, the token in a saved Clay account. The source's send panel shows
// this under the tokens, where the stamp takes pieces over HTTP (eventsUrl).
// The words name Clay's own labels as its docs give them
// (university.clay.com: HTTP API integration, table settings).

/**
 * The Clay steps for source `sourceId` at `eventsUrl`: the account holding
 * the token, the method, URL and body (keyed by its `keyColumn`, its text in
 * `textField`), empty fields left out, the column's rate, and what re-runs,
 * deletes and the text field do.
 */
export function ClayGuide({
  sourceId,
  eventsUrl,
  keyColumn,
  textField,
}: {
  sourceId: string;
  eventsUrl: string;
  keyColumn?: string;
  textField?: string;
}) {
  const { notify } = useWorkspace(),
    url = eventSourceSendUrl({ eventsUrl, sourceId }),
    body = clayBodyExample({ keyColumn, textField }),
    key = keyColumn?.trim();
  const copy = (text: string, what: string) =>
    navigator.clipboard
      .writeText(text)
      .then(() => notify(`Copied the ${what}.`))
      .catch(() => notify(`Couldn’t copy the ${what}.`, true));
  return (
    <section className="dc-event-http" aria-label="Send from Clay">
      <Callout
        icon={Sheet}
        tone="muted"
        title="Send from Clay"
        text="An HTTP API column sends each row of a Clay table here as a piece. It needs Clay’s Growth or Enterprise plan, and each run uses a Clay action."
      />
      <ol className="dc-steps">
        <li>Create a send token above, and copy it.</li>
        <li>
          In your Clay table, add a column: <strong>Add enrichment</strong>,
          then <strong>HTTP API</strong>.
        </li>
        <li>
          Under <strong>Account</strong>, add a new account with one header,{" "}
          <code>Authorization</code>, whose value is <code>Bearer </code> and
          the token. Clay keeps an account’s headers encrypted. Never put the
          token in the column’s own headers: anyone who can open the table reads
          those.
        </li>
        <li>
          Method <strong>POST</strong>, to this endpoint:
          <figure className="dc-policy" aria-label="Endpoint">
            <pre>{url}</pre>
            <Button
              size="sm"
              variant="ghost"
              icon={Copy}
              aria-label="Copy endpoint"
              onClick={() => void copy(url, "endpoint")}
            >
              Copy
            </Button>
          </figure>
        </li>
        <li>
          The body: one piece a row. Type <code>/</code> to put your own columns
          where these are. Quote text columns; leave number columns unquoted,
          and a field stays the type it first arrived as.
          <figure className="dc-policy" aria-label="Body">
            <pre>{body}</pre>
            <Button
              size="sm"
              variant="ghost"
              icon={Copy}
              aria-label="Copy body"
              onClick={() => void copy(body, "body")}
            >
              Copy
            </Button>
          </figure>
        </li>
        <li>
          The <code>id</code> is the row’s key
          {key ? (
            <>
              , your <strong>{key}</strong> column
            </>
          ) : null}
          , the same every time the row is sent: a domain, an email or a
          LinkedIn URL. An id is 1 to 128 characters with no spaces, so for a
          key with spaces, such as a company name, add a{" "}
          <strong>Formula</strong> column that writes it in lower case with
          dashes for spaces, and use that.
        </li>
        <li>
          Turn on the option to leave empty fields out of the request, so an
          empty cell drops its field instead of breaking the JSON.
        </li>
        <li>
          Set the column’s rate limit to at most 5 requests every 1,000 ms: a
          source takes 5 sends a second. Then run the column. Pieces reach the
          source’s table about a minute after they arrive.
        </li>
      </ol>
      <ul className="dc-unavailable">
        <li>
          Clay can’t give each send its own <code>client_token</code>, so the
          body leaves it out: Foundry takes each call as a send of its own, and
          a row sent again replaces its piece, which changes nothing.
        </li>
        <li>
          A cell that already holds a result doesn’t run again while the table’s{" "}
          <strong>Keep existing results</strong> is on, so a row that changes is
          sent again only when you run its cell again, or turn that off. Each
          run uses another Clay action.
        </li>
        <li>
          A row you delete in Clay stays in Foundry: Clay doesn’t tell anyone
          it’s gone.
        </li>
        <li>
          {textField ? (
            <>
              Foundry reads each piece’s <code>{textField}</code> as a document
              of the source’s Pieces set: send a text column there, such as a
              Claygent summary.
            </>
          ) : (
            <>
              To read a text column as documents, such as a Claygent summary,
              send it in <code>data</code> and choose it as this source’s text
              field on its page once a piece has arrived.
            </>
          )}
        </li>
        <li>
          If Clay shows 401, the token is wrong or was revoked: create another
          and put it in the account.
        </li>
      </ul>
    </section>
  );
}
