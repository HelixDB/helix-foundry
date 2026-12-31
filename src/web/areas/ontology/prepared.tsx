import "./prepared.css";
import { useEffect, useState, type ReactNode } from "react";
import { useNavigate } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { FileText, RotateCcw, Upload } from "lucide-react";
import {
  DOCUMENTS,
  parsePreparedSetup,
  type PreparedSetupRead,
  type PreparedSource,
} from "../../../shared/prepared-setup";
import type { Connector } from "../../../shared/wfe";
import {
  Button,
  Page,
  Panel,
  SkeletonText,
  SourceLogo,
  StatusBadge,
  Tag,
  formatNumber,
  plural,
} from "../../kit";
import { trackEvent } from "../../analytics";
import { errorText } from "../../api";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { ConnectData, useAddableKinds } from "../data/connect-data";
import { connectorsQuery } from "../data/data-api";
import {
  catalogSlug,
  connectorBadge,
  isEventSource,
  isLiveSync,
  isOfEntry,
} from "../data/model";
import { useDataUpload } from "../data/upload";
import {
  documentQueries,
  documentSetQueries,
} from "../documents/documents-api";
import { fileRead } from "../documents/model";
import { keepNewOntology } from "./new-ontology";
import { savedFrom } from "./prepared-model";
import { isSampleConnector, isSampleSet } from "./sample";

// The new-ontology wizard started from a setup Helix prepared for a company
// (src/shared/prepared-setup.ts): the setup read into this tab's choices
// (PreparingSetup), and the sources step leading with what it says to
// connect first (StartWith).

/** The setup at `token`, from this site (src/app/setups). */
const readSetup = async (
  token: string,
  signal: AbortSignal,
): Promise<PreparedSetupRead> => {
  const res = await fetch(`/setups/${encodeURIComponent(token)}`, { signal });
  if (res.status === 404) return { kind: "missing" };
  const setup = res.ok ? parsePreparedSetup(await res.json()) : undefined;
  return setup ? { kind: "found", setup } : { kind: "failed" };
};

/**
 * Reads the setup at `token` into this tab's new-ontology choices, in place
 * of any kept, then opens the wizard on its sources step: the company and
 * goal are done. Without one it says so and opens the wizard as it is.
 */
export function PreparingSetup({ token }: { token: string }) {
  const { id, notify } = useWorkspace(),
    navigate = useNavigate();
  useEffect(() => {
    const abort = new AbortController();
    void readSetup(token, abort.signal)
      .catch((): PreparedSetupRead => ({ kind: "failed" }))
      .then((read) => {
        if (abort.signal.aborted) return;
        trackEvent("prepared_setup_opened", { outcome: read.kind });
        if (read.kind === "found")
          keepNewOntology(
            id,
            savedFrom(token, read.setup, crypto.randomUUID()),
          );
        else
          notify(
            read.kind === "missing"
              ? "The setup this link names was deleted. You can start your own here."
              : "Couldn’t read the setup this link names. Open the link again, or start your own here.",
            true,
          );
        navigate(
          paths.newOntology() + (read.kind === "found" ? "?step=sources" : ""),
          { replace: true },
        );
      });
    return () => abort.abort();
  }, [token, id]);
  return (
    <Page width="narrow">
      <div aria-busy="true" aria-label="Opening your setup">
        <SkeletonText lines={6} />
      </div>
    </Page>
  );
}

/**
 * The sources step of a prepared setup: what to connect first and what each
 * gives, one button each (a connector's form over the page, a file chooser
 * for documents, or taking the documents the workspace already has), and
 * what is chosen already said in its place. A kind this deployment doesn't
 * offer is left out, as is an API source, which needs more than a form. The
 * step's own pickers (`children`) stay folded under it until the step is
 * blocked by what only they show: a sync that failed, too many tables.
 */
export function StartWith({
  sources,
  chosenSets,
  blocked,
  onConnected,
  onChooseSet,
  children,
}: {
  sources: readonly PreparedSource[];
  chosenSets: ReadonlySet<string> | null;
  /** Whether what is chosen keeps the step from going on. */
  blocked: boolean;
  onConnected: (c: Connector) => void;
  onChooseSet: (setId: string) => void;
  children: ReactNode;
}) {
  const { id } = useWorkspace(),
    [connecting, setConnecting] = useState<string | null>(null),
    [open, setOpen] = useState(false),
    { query, kinds } = useAddableKinds({}),
    files = useDataUpload(onChooseSet);
  const connectors = (
      useQuery(connectorsQuery(id)).data?.connectors || []
    ).filter((c) => !isSampleConnector(c)),
    documents = useQuery(documentQueries.workspace(id)).data || [],
    // The sets people made that hold documents, and how many.
    held = (useQuery(documentSetQueries.list(id)).data || [])
      .filter((s) => !isSampleSet(s) && !s.connector)
      .map((s) => ({
        id: s.id,
        documents: documents.filter((d) => d.setId === s.id).length,
      }))
      .filter((s) => s.documents > 0),
    count = (sets: typeof held) => sets.reduce((n, s) => n + s.documents, 0),
    chosen = count(held.filter((s) => chosenSets?.has(s.id))),
    others = held.filter((s) => !chosenSets?.has(s.id));
  const rows = sources.flatMap((s): Row[] => {
    if (s.kind === DOCUMENTS)
      return [
        {
          key: s.kind + s.for,
          logo: (
            <span className="on-set-icon">
              <FileText size={20} aria-hidden />
            </span>
          ),
          title: "Documents",
          for: s.for,
          action: (
            <>
              {chosen > 0 && (
                <StatusBadge
                  status="healthy"
                  size="sm"
                  label={`${formatNumber(chosen)} chosen`}
                />
              )}
              {!chosen && others.length > 0 && (
                <Button
                  size="sm"
                  onClick={() => others.forEach((o) => onChooseSet(o.id))}
                >
                  Use {plural(count(others), "uploaded document")}
                </Button>
              )}
              <Button
                size="sm"
                icon={Upload}
                disabled={!files.ready}
                aria-label="Upload documents"
                onClick={() => files.choose()}
              >
                Upload
              </Button>
            </>
          ),
        },
      ];
    const entry = kinds.find((k) => catalogSlug(k) === s.kind);
    if (!entry || isEventSource(entry.kind)) return [];
    const made = connectors.find((c) => isOfEntry(entry, c)),
      badge = made && connectorBadge(made);
    return [
      {
        key: s.kind + s.for,
        logo: <SourceLogo source={s.kind} size={28} />,
        title: entry.title,
        for: s.for,
        action: badge ? (
          <StatusBadge status={badge.status} label={badge.label} size="sm" />
        ) : (
          <>
            {!entry.available && <Tag tone="info">Pro</Tag>}
            <Button
              size="sm"
              aria-label={`Connect ${entry.title}`}
              onClick={() => setConnecting(s.kind)}
            >
              Connect
            </Button>
          </>
        ),
      },
    ];
  });
  // None this deployment offers: the step as it always is.
  if (query.isSuccess && !rows.length) return children;
  const hasData = connectors.length > 0 || held.length > 0,
    // A first sync or a file being read ends on its own.
    waiting =
      connectors.some((c) => isLiveSync(c.lastSync)) ||
      documents.some((d) => fileRead(d).state === "reading");
  return (
    <>
      <Panel padded={false}>
        {query.isPending ? (
          <div className="on-pad">
            <SkeletonText lines={3} />
          </div>
        ) : (
          <>
            {!kinds.length && query.error && (
              <p className="on-pad hf-form-error" role="alert">
                Couldn’t read which connectors you can add.{" "}
                {errorText(query.error)}{" "}
                <Button
                  size="sm"
                  icon={RotateCcw}
                  onClick={() => void query.refetch()}
                >
                  Retry
                </Button>
              </p>
            )}
            <ul className="on-connectors" aria-label="Connect first">
              {rows.map((r) => (
                <li key={r.key} className="on-connector">
                  <div className="on-connector-row on-start-with">
                    {r.logo}
                    <span className="on-connector-text">
                      <strong>{r.title}</strong>
                      <small>{r.for}</small>
                    </span>
                    <span className="on-start-with-action">{r.action}</span>
                  </div>
                </li>
              ))}
            </ul>
          </>
        )}
      </Panel>
      {files.chooser}
      {files.list}
      <details
        className="on-advanced"
        open={open || (blocked && hasData && !waiting)}
        onToggle={(e) => setOpen(e.currentTarget.open)}
      >
        <summary>
          {hasData ? "Change what’s chosen" : "Use something else"}
        </summary>
        {children}
      </details>
      {connecting !== null && (
        <ConnectData
          initialKind={connecting}
          onClose={() => setConnecting(null)}
          onConnected={(c) => {
            if (!isEventSource(c.kind)) onConnected(c);
          }}
        />
      )}
    </>
  );
}

/** One source to connect first, with what it takes or what became of it. */
type Row = {
  key: string;
  logo: ReactNode;
  title: string;
  for: string;
  action: ReactNode;
};
