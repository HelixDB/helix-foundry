import "./ask.css";
import { useState } from "react";
import { Link, useLocation, useSearchParams } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus } from "lucide-react";
import { Button, RelativeTime, SkeletonText, cx, useMedia } from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { askOntologyId, askView, threadsOf } from "./ask-model";
import { withLoad } from "./model";
import { readAccess } from "../workspace/access-model";
import { moreQuestions, ontologyQueries, questionQueries } from "./queries";
import { errorText } from "../../api";

// Ask's threads, in the shell's sidebar under the sections (and, on a narrow
// screen, as the Ask page itself until a thread is chosen): a "Threads" head
// whose + is New thread, and the threads by recency, newest first. The
// shell renders it outside the ontology's scope, so it reads the ontology
// from the path and the threads from the questions list the page shares;
// its links keep the page's `?load=`.

export function AskThreads({ onNavigate }: { onNavigate?: () => void }) {
  const o = askOntologyId(useLocation().pathname);
  if (!o)
    return (
      <p className="hf-section-panel-note">
        Threads show here once there’s an ontology to ask about.
      </p>
    );
  return <Threads key={o} ontologyId={o} onNavigate={onNavigate} />;
}

/** The end of a list with more to read: `read` reads its next page. */
export function ShowMore({
  read,
  children,
}: {
  read: () => Promise<void>;
  children: string;
}) {
  const { notify } = useWorkspace(),
    [pending, setPending] = useState(false);
  return (
    <p className="ak-threads-note">
      <Button
        size="sm"
        variant="ghost"
        pending={pending}
        onClick={() => {
          setPending(true);
          void read()
            .catch((e: unknown) => notify(errorText(e), true))
            .finally(() => setPending(false));
        }}
      >
        {children}
      </Button>
    </p>
  );
}

function Threads({
  ontologyId: o,
  onNavigate,
}: {
  ontologyId: string;
  onNavigate?: () => void;
}) {
  // Someone who can't read the ontology (readAccess) has no threads of it to
  // list. Through grants, the budget is the asker's own.
  const me = useWorkspace(),
    { id: ws } = me,
    qc = useQueryClient(),
    [params] = useSearchParams();
  const read = useQuery(ontologyQueries.ontology(ws, o)),
    ontology = read.data?.ontology;
  const unread = !!ontology && readAccess(me, ontology) === "none";
  const list = useQuery({
    ...questionQueries.list(ws, o),
    enabled: !!ontology && !unread,
  });
  const threads = threadsOf(list.data?.questions || []);
  // What the page shows: on a narrow screen without a thread chosen, these
  // threads, and a new thread about an entity isn't New thread's page.
  const view = askView(
      params,
      useMedia("(max-width: 800px)"),
      list.data ? threads.length : undefined,
    ),
    thread = view.kind === "thread" ? view.id : "",
    fresh = view.kind === "new" && !params.get("focus");
  const link = (to: { thread?: string; new?: boolean }) =>
    withLoad(paths.ask(o, to), params.get("load"));
  return (
    <div className="ak-panel">
      <div className="ak-threads-head">
        <h2>Threads</h2>
        <Link
          to={link({ new: true })}
          className="hf-btn hf-btn--ghost hf-btn--sm hf-btn--icon"
          aria-label="New thread"
          title="New thread"
          aria-current={fresh ? "page" : undefined}
          onClick={onNavigate}
        >
          <Plus size={15} aria-hidden />
        </Link>
      </div>
      <nav className="ak-threads" aria-label="Threads">
        {unread ? (
          <p className="ak-threads-note">Not shared with you.</p>
        ) : !ontology && read.isError ? (
          <p className="ak-threads-note" role="alert">
            Couldn’t read the threads. {errorText(read.error)}{" "}
            <button
              type="button"
              className="ak-retry"
              onClick={() => void read.refetch()}
            >
              Retry
            </button>
          </p>
        ) : list.isPending ? (
          <div className="ak-threads-note" aria-busy="true">
            <SkeletonText lines={3} />
          </div>
        ) : list.isError ? (
          <p className="ak-threads-note" role="alert">
            Couldn’t read the threads. {errorText(list.error)}{" "}
            <button
              type="button"
              className="ak-retry"
              onClick={() => void list.refetch()}
            >
              Retry
            </button>
          </p>
        ) : !threads.length ? (
          <p className="ak-threads-note">
            Nothing asked yet. Questions and their answers stay here.
          </p>
        ) : (
          <section className="ak-group">
            <ul aria-label="Threads">
              {threads.map((t) => {
                const first = t.questions[0]!,
                  n = t.questions.length;
                return (
                  <li key={t.id}>
                    <Link
                      to={link({ thread: t.id })}
                      onClick={onNavigate}
                      className={cx(
                        "ak-thread",
                        t.id === thread && "is-active",
                      )}
                      aria-current={t.id === thread ? "page" : undefined}
                      title={first.question}
                    >
                      <span className="ak-thread-title">{first.question}</span>
                      <small>
                        {t.live && (
                          <span className="ak-thread-dot" aria-hidden />
                        )}
                        {t.live ? (
                          "Answering…"
                        ) : (
                          <RelativeTime
                            value={t.last}
                            prefix={n > 1 ? `${n} questions · ` : ""}
                          />
                        )}
                      </small>
                    </Link>
                  </li>
                );
              })}
            </ul>
            {list.data.nextPageToken && (
              <ShowMore read={() => moreQuestions(qc, ws, o)}>
                Show older threads
              </ShowMore>
            )}
          </section>
        )}
      </nav>
    </div>
  );
}
