import { useContext, useEffect, useId, useState } from "react";
import { Link, useLocation } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowLeft, MessageSquarePlus, SearchX } from "lucide-react";
import { CLAY } from "../../../shared/deployment";
import type { Connector, ConnectorKindName } from "../../../shared/wfe";
import {
  Button,
  Dialog,
  EmptyState,
  SearchInput,
  Segmented,
  Skeleton,
  SourceLogo,
  StatusBadge,
  Tag,
  cx,
  useMedia,
} from "../../kit";
import { paths } from "../../paths";
import { Loading, canManage, useWorkspace } from "../../ui";
import { ProGate } from "../workspace/pro-gate";
import { ConnectionForm } from "./connection-form";
import { connectorKindsQuery, connectorsQuery, signInQuery } from "./data-api";
import { EventSourceForm } from "./event-source-form";
import { EventSourceSetup } from "./event-source-setup";
import { GATEWAY_URL, GatewaySourceForm } from "./gateway-source";
import {
  DATABASE_PROVIDERS,
  addableKinds,
  catalogDescription,
  catalogEntry,
  catalogGroups,
  catalogSlug,
  catalogTitle,
  providerEngines,
  connectorProvider,
  isEventSource,
  isGatewaySource,
  isKnownKind,
  type Addable,
  type CatalogEntry,
  type DatabaseProvider,
} from "./model";
import { RequestConnectorDialog } from "./request-connector";
import { AgentSignIn, SignInReturn } from "./sign-in";
import { errorText } from "../../api";

// Adding data: the kinds the WFE's catalog offers as tiles (KindTile), the
// new-connector picker of them (ConnectorPicker: a search, then the kinds by
// group, enterprise systems first, and Request a connector), and one kind's
// form (KindForm: its credential form, an API source's or SharePoint
// Server's, the sign-in an agent's link started, or the Pro gate for a kind
// the workspace's plan leaves out). The Connectors pages show them as pages
// (./new-connector.tsx); the ontology's wizard and Generate, which stay
// where they are, in a dialog (ConnectData).
//
// Microsoft Teams is read by a Microsoft 365 connection with Teams on, not
// a kind of its own: its tile, beside Microsoft 365's, /data/new/teams and
// add=teams open the Microsoft 365 form with Teams on (the catalog's
// `teams` entry).
//
// Hosted databases (Supabase, Neon, Amazon RDS and Aurora, Google Cloud SQL,
// Azure Database, PlanetScale) are PostgreSQL and MySQL connections too: each
// tile, /data/new/<provider> and add=<provider> open its engine's form with
// the service's guide (model.ts DATABASE_PROVIDERS), a service of several
// engines with a choice of engine above the form (PlanetScale's Postgres,
// Neki and MySQL, providerEngines). A tile counts the connections
// whose host is the service's (connectorProvider).

// Set per stamp in next.config.ts: empty where API sources take pieces only
// over the Helix MCP (prod, local mode). The same door SharePoint Server's
// Helix Gateway pushes through (GATEWAY_URL).
const OVER_HTTP = !!process.env.NEXT_PUBLIC_HELIX_EVENTS_URL;

/** The kinds this workspace may add, from the WFE's catalog (see addableKinds). */
export function useAddableKinds(
  options: Omit<
    Parameters<typeof addableKinds>[1],
    "gateway" | "overHttp" | "clay"
  >,
) {
  const { id } = useWorkspace(),
    kinds = useQuery(connectorKindsQuery(id));
  return {
    query: kinds,
    kinds: addableKinds(kinds.data?.kinds || [], {
      ...options,
      gateway: !!GATEWAY_URL,
      overHttp: OVER_HTTP,
      clay: CLAY,
    }),
  };
}

/**
 * One kind to add: its logo, name and, unless `compact`, what it reads, a
 * Pro tag where the plan leaves it out and, as a status, whether the
 * workspace has connections of it (never a mark that reads as chosen: the
 * tile adds another). A link (`to`) or a button (`onPick`).
 */
export function KindTile({
  entry,
  count = 0,
  compact = false,
  to,
  onPick,
}: {
  entry: Addable;
  count?: number;
  compact?: boolean;
  to?: string;
  onPick?: () => void;
}) {
  const id = useId(),
    description = catalogDescription(entry, OVER_HTTP),
    connected = count > 1 ? `${count} connected` : "Connected";
  const body = (
    <>
      <SourceLogo source={catalogSlug(entry)} size={compact ? 36 : 44} />
      <span className="dc-tile-text">
        <strong>{entry.title}</strong>
        {!compact && (
          <span id={`${id}-d`} className="dc-tile-description">
            {description}
          </span>
        )}
        {count > 0 && (
          <span id={`${id}-c`} className="dc-tile-count">
            <StatusBadge status="healthy" size="sm" label={connected} />
          </span>
        )}
      </span>
      {!entry.available && (
        <span className="dc-tile-tags">
          <Tag tone="info">Pro</Tag>
          <span id={`${id}-p`} className="hf-sr-only">
            Needs Foundry Pro
          </span>
        </span>
      )}
    </>
  );
  const props = {
    className: cx("dc-tile", compact && "dc-tile--compact"),
    "aria-label": entry.title,
    // The name is the kind's; its description, how many are connected and
    // whether it needs Pro describe it.
    "aria-describedby": [
      `${id}-d`,
      count > 0 && `${id}-c`,
      !entry.available && `${id}-p`,
    ]
      .filter(Boolean)
      .join(" "),
    title: compact
      ? [description, !entry.available && "Needs Foundry Pro"]
          .filter(Boolean)
          .join(". ")
      : undefined,
  };
  const tile = to ? (
    <Link to={to} {...props}>
      {body}
    </Link>
  ) : (
    <button type="button" onClick={onPick} {...props}>
      {body}
    </button>
  );
  // A compact tile shows its description as a tooltip; a screen reader is
  // told it from a hidden span beside it, which its text leaves out.
  return compact ? (
    <>
      {tile}
      <span id={`${id}-d`} hidden>
        {description}
      </span>
    </>
  ) : (
    tile
  );
}

/**
 * How many connections of each catalog entry the workspace has: of its
 * kind, for Microsoft Teams those of Microsoft 365 with Teams on, and for a
 * hosted database those whose host is its service's.
 */
export function useKindCounts() {
  const { id } = useWorkspace(),
    connectors = useQuery(connectorsQuery(id)).data?.connectors || [];
  return (entry: CatalogEntry) =>
    connectors.filter((c) =>
      entry.provider
        ? connectorProvider(c) === entry.provider
        : c.kind === entry.kind &&
          (!entry.teams ||
            (!!c.config &&
              "microsoft365" in c.config &&
              !!c.config.microsoft365.teams)),
    ).length;
}

/**
 * The new-connector picker: a search over the kinds' names and what they
 * read, the kinds by group (Enterprise, Databases, Applications, From your
 * agent), and Request a connector under them, for members too. Each kind
 * links its form's page, or, with `onPick`, picks it in place.
 */
export function ConnectorPicker({
  onPick,
}: {
  onPick?: (entry: CatalogEntry) => void;
}) {
  const [term, setTerm] = useState(""),
    [requesting, setRequesting] = useState(false),
    fine = useMedia("(pointer: fine)");
  const { query, kinds } = useAddableKinds({ term }),
    count = useKindCounts(),
    groups = catalogGroups(kinds);
  return (
    <div className="dc-picker">
      <SearchInput
        className="dc-picker-search"
        value={term}
        onChange={setTerm}
        label="Search connectors"
        placeholder="Search connectors"
        // A keyboard starts typing at once; a phone isn't handed its
        // keyboard over the list it came to browse.
        autoFocus={fine}
      />
      {query.isPending ? (
        <KindTilesLoading />
      ) : query.error ? (
        <p role="alert" className="error-box">
          {errorText(query.error)}
        </p>
      ) : !groups.length ? (
        <EmptyState
          size="sm"
          icon={SearchX}
          title={`No connector matches “${term.trim()}”`}
          text="Request it, and Helix will tell you when it’s ready."
        />
      ) : (
        groups.map((g) => (
          <section
            key={g.group}
            className="dc-picker-group"
            aria-labelledby={`dc-group-${g.group}`}
          >
            <h2 id={`dc-group-${g.group}`}>
              {g.group === "agent" && OVER_HTTP
                ? "From your app or agent"
                : g.label}
            </h2>
            <div className="dc-tiles" role="list">
              {g.kinds.map((k) => (
                <div role="listitem" key={catalogSlug(k)}>
                  <KindTile
                    entry={k}
                    count={count(k)}
                    to={onPick ? undefined : paths.newConnector(catalogSlug(k))}
                    onPick={onPick && (() => onPick(k))}
                  />
                </div>
              ))}
            </div>
          </section>
        ))
      )}
      <p className="dc-request-line">
        Don’t see your tool or database?{" "}
        <Button
          variant="ghost"
          size="sm"
          icon={MessageSquarePlus}
          onClick={() => setRequesting(true)}
        >
          Request a connector
        </Button>
      </p>
      {requesting && (
        <RequestConnectorDialog onClose={() => setRequesting(false)} />
      )}
    </div>
  );
}

/**
 * One kind's form, as the WFE offers the kind: the Pro gate where the plan
 * leaves it out, an API source's or SharePoint Server's form, else its
 * credential form (with its guide; by signing in where the kind does). A
 * link's sign-in (`signIn`, an agent's &sign_in=) binds it to the sign-in
 * its agent started, for that sign-in's own kind (`onKind` moves to it),
 * until `onUnbind`. `teams` opens Microsoft 365's form with Teams on, and
 * `provider` a hosted database's engine's with its guide (a choice of its
 * engines the WFE offers above it). An API source's setup and a
 * Clay source's form (with Clay's steps) ask for no credential.
 * `onCreated` hears of a source as soon as it is made;
 * `onDone` of the connection made, with what to say. A sign-in's callback
 * returns to `returnPath` (else the page's SignInReturn, else the new
 * connection's page).
 */
export function KindForm({
  kind: entryKind,
  teams = false,
  provider,
  signIn,
  onKind,
  onUnbind,
  returnPath,
  draft = false,
  onCreated,
  onDone,
}: {
  kind: ConnectorKindName;
  teams?: boolean;
  provider?: DatabaseProvider;
  signIn?: string | null;
  onKind: (kind: ConnectorKindName) => void;
  onUnbind: () => void;
  returnPath?: string;
  // Whether an API source's setup ends with adding it to an ontology: a page
  // that chooses it itself (the wizard, Generate) leaves that out.
  draft?: boolean;
  onCreated?: (connector: Connector) => void;
  onDone: (connector: Connector, message: string) => void | Promise<void>;
}) {
  const { id } = useWorkspace(),
    kinds = useQuery(connectorKindsQuery(id));
  // A hosted database's engines whose kinds the WFE offers, and the one its
  // form is for (the first offered until another is chosen).
  const engines = provider
      ? providerEngines(provider).filter((e) =>
          (kinds.data?.kinds || []).some((o) => o.kind === e.kind),
        )
      : [],
    [picked, setPicked] = useState<string | null>(null),
    engine = engines.find((e) => e.value === picked) ?? engines[0],
    kind: ConnectorKindName = engine?.kind ?? entryKind;
  const bound = useQuery({
      ...signInQuery(id, signIn || ""),
      enabled: !!signIn,
    }),
    boundKind = bound.data?.signIn.kind;
  // A link's sign-in opens its own kind's form, whatever kind it named.
  useEffect(() => {
    if (signIn && boundKind && isKnownKind(boundKind) && boundKind !== kind)
      onKind(boundKind);
  }, [signIn, boundKind]);
  const chosen = (kinds.data?.kinds || []).find((k) => k.kind === kind);
  if (kinds.isPending) return <Loading />;
  if (kinds.error)
    return (
      <p role="alert" className="error-box">
        {errorText(kinds.error)}
      </p>
    );
  if (!chosen || (isGatewaySource(kind) && !GATEWAY_URL))
    return (
      <EmptyState
        size="sm"
        title="This connector isn’t offered here"
        text="Choose another source."
      />
    );
  if (
    signIn &&
    !bound.error &&
    (!boundKind || (isKnownKind(boundKind) && boundKind !== kind))
  )
    // Its kind isn't known yet, or the form moves to it.
    return <Loading />;
  if (signIn)
    return (
      <AgentSignIn
        signInId={signIn}
        returnPath={returnPath}
        onUnbind={onUnbind}
      />
    );
  const choice = engines.length > 1 && (
    <div className="dc-engine">
      <Segmented
        label="Engine"
        value={engine!.value}
        onChange={setPicked}
        options={engines.map((e) => ({ value: e.value, label: e.label }))}
      />
    </div>
  );
  if (chosen.available === false)
    return (
      <>
        {choice}
        <ProGate
          feature={
            isEventSource(kind)
              ? kind === "clay"
                ? "Clay sources"
                : "API sources"
              : `${(teams ? "Microsoft Teams" : provider ? DATABASE_PROVIDERS[provider].title : catalogTitle(kind)) || kind} connections`
          }
        />
      </>
    );
  if (isEventSource(kind))
    return kind === "clay" ? (
      <EventSourceForm onCreated={onCreated} onDone={onDone} />
    ) : (
      <EventSourceSetup draft={draft} onCreated={onCreated} onDone={onDone} />
    );
  if (isGatewaySource(kind))
    return <GatewaySourceForm onCreated={onCreated} onDone={onDone} />;
  return (
    <>
      {choice}
      <ConnectionForm
        key={
          kind +
          (teams ? ":teams" : "") +
          (provider ?? "") +
          (engine?.value ?? "")
        }
        kind={kind}
        teams={teams}
        provider={provider}
        engine={engine?.value}
        setup={chosen.s3}
        slack={chosen.slack}
        // Where Helix's Slack app reads Slack, it is how Slack connects:
        // Pipes' sign-in isn't offered beside it.
        signIn={!!chosen.signIn && !chosen.slack}
        installUrl={chosen.github?.installUrl}
        returnPath={returnPath}
        onDone={onDone}
      />
    </>
  );
}

/**
 * Adding data without leaving the page (the ontology's wizard and
 * Generate): the picker, then the kind's form, in a dialog; `initialKind`
 * (a slug: a kind, `teams` or a hosted database's provider) opens that kind's form (one the catalog
 * doesn't offer, the picker),
 * bound to an agent's sign-in (`signIn`). Once connected it closes, says
 * so and hands the connection to `onConnected`; a sign-in's callback comes
 * back to `returnPath`, else the page's SignInReturn, else this page.
 */
export function ConnectData({
  onClose,
  initialKind,
  signIn,
  returnPath,
  onCreated,
  onConnected,
}: {
  onClose: () => void;
  initialKind?: string | null;
  signIn?: string | null;
  returnPath?: string;
  onCreated?: (connector: Connector) => void;
  onConnected: (connector: Connector) => void;
}) {
  const { id, role, notify } = useWorkspace(),
    location = useLocation(),
    page = useContext(SignInReturn),
    qc = useQueryClient();
  const initial = initialKind ? catalogEntry(initialKind) : undefined;
  const [entry, setEntry] = useState<CatalogEntry | null>(
      initial && !(initial.kind === "clay" && !CLAY) ? initial : null,
    ),
    [bound, setBound] = useState(signIn || null),
    kind = entry?.kind;
  const done = (connector: Connector, message: string) => {
    void qc.invalidateQueries({ queryKey: [id, "connectors"] });
    onClose();
    notify(message);
    onConnected(connector);
  };
  return (
    <Dialog
      title={entry ? entry.title : "Add data"}
      size="lg"
      className="dc-connect-dialog"
      onClose={onClose}
    >
      {!canManage(role) ? (
        <p>An owner or admin can add data to this workspace.</p>
      ) : kind ? (
        <div className="dc-connect-form">
          <Button
            variant="ghost"
            size="sm"
            icon={ArrowLeft}
            className="dc-connect-back"
            onClick={() => {
              setBound(null);
              setEntry(null);
            }}
          >
            All connectors
          </Button>
          <KindForm
            kind={kind}
            teams={!!entry?.teams}
            provider={entry?.provider}
            signIn={bound}
            onKind={(k) => setEntry(catalogEntry(k) || null)}
            onUnbind={() => setBound(null)}
            returnPath={
              returnPath ?? page?.path ?? location.pathname + location.search
            }
            onCreated={onCreated}
            onDone={done}
          />
        </div>
      ) : (
        <ConnectorPicker onPick={setEntry} />
      )}
    </Dialog>
  );
}

// The picker's shape while the kinds are read: tiles where tiles will be, so
// nothing moves when they come and a fresh page never shows a lone spinner.
function KindTilesLoading() {
  return (
    <div className="dc-tiles" role="status" aria-label="Loading connectors">
      {Array.from({ length: 9 }, (_, i) => (
        <div key={i} className="dc-tile is-bone" aria-hidden>
          <Skeleton width={44} height={44} radius={8} />
          <span className="dc-tile-text">
            <Skeleton width="55%" height={14} />
            <Skeleton width="85%" height={12} />
          </span>
        </div>
      ))}
    </div>
  );
}
