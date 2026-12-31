import { useState } from "react";
import {
  Navigate,
  useNavigate,
  useParams,
  useSearchParams,
} from "react-router-dom";
import { useQueryClient } from "@tanstack/react-query";
import { Cable } from "lucide-react";
import { CLAY } from "../../../shared/deployment";
import type { Connector } from "../../../shared/wfe";
import {
  ButtonLink,
  EmptyState,
  Page,
  PageHeader,
  SourceLogo,
} from "../../kit";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import { ConnectorPicker, KindForm } from "./connect-data";
import { catalogDescription, catalogEntry, catalogSlug } from "./model";

const OVER_HTTP = !!process.env.NEXT_PUBLIC_HELIX_EVENTS_URL;

// Adding a connection, as pages of the Connectors section: /data/new, the
// kinds to choose from (./connect-data.tsx ConnectorPicker), and
// /data/new/:kind, that kind's form under its logo and name (KindForm),
// bound to an agent's sign-in by ?sign_in=<id>; /data/new/events is an API
// source's setup (./event-source-setup.tsx), /data/new/teams Microsoft
// 365's with Teams on, /data/new/clay a Clay source's with Clay's guide, and /data/new/<provider> (rds, supabase…)
// a hosted database's engine's with its guide. Once connected the
// connection's page takes the form's place in the history, so Back goes to
// the kinds. Members are told an owner or admin adds data; they may still
// request a connector from the picker.

const crumbs = [{ label: "Connectors", to: paths.data() }];

// /data/new
export function NewConnectorPage() {
  return (
    <Page>
      <PageHeader
        breadcrumbs={[...crumbs, { label: "New connector" }]}
        title="New connector"
        subtitle="Choose where your data lives. Foundry syncs it and keeps it up to date."
      />
      <ConnectorPicker />
    </Page>
  );
}

// /data/new/:kind
export function NewConnectionPage() {
  const { kind = "" } = useParams(),
    { id, role, notify } = useWorkspace(),
    navigate = useNavigate(),
    qc = useQueryClient(),
    [params, setParams] = useSearchParams(),
    signIn = params.get("sign_in"),
    // The API source its setup made here before a reload.
    [made] = useState(() => params.get("source"));
  // Clay only where the build offers it (CLAY): elsewhere it is no connector.
  const found = catalogEntry(kind),
    entry = found?.kind === "clay" && !CLAY ? undefined : found;
  const done = async (connector: Connector, message: string) => {
    void qc.invalidateQueries({ queryKey: [id, "connectors"] });
    notify(message);
    navigate(paths.connection(connector.id), { replace: true });
  };
  if (made) return <Navigate to={paths.connection(made)} replace />;
  return (
    <Page width="narrow">
      <PageHeader
        breadcrumbs={[
          ...crumbs,
          { label: "New connector", to: paths.newConnector() },
          { label: entry?.title || "Connector" },
        ]}
        icon={entry && <SourceLogo source={catalogSlug(entry)} size={42} />}
        title={entry?.title || "Unknown connector"}
        subtitle={entry && catalogDescription(entry, OVER_HTTP)}
      />
      {!entry ? (
        <EmptyState
          icon={Cable}
          title="Foundry has no connector of that name"
          action={
            <ButtonLink to={paths.newConnector()}>All connectors</ButtonLink>
          }
        />
      ) : !canManage(role) ? (
        <EmptyState
          icon={Cable}
          title="An owner or admin adds data"
          text="Ask an owner or admin of this workspace to connect it."
        />
      ) : (
        <div className="dc-connect-page">
          <KindForm
            // A link to another kind, or another sign-in, starts afresh.
            key={`${kind} ${signIn}`}
            kind={entry.kind}
            teams={!!entry.teams}
            provider={entry.provider}
            signIn={signIn}
            onKind={(k) =>
              navigate(paths.newConnector(k, signIn), { replace: true })
            }
            onUnbind={() =>
              setParams(
                (p) => {
                  const next = new URLSearchParams(p);
                  next.delete("sign_in");
                  return next;
                },
                { replace: true },
              )
            }
            draft
            // Its setup goes on here; a reload goes on on its own page.
            onCreated={(c) =>
              // events-only: Clay's form ends on its own guide.
              c.kind === "events" &&
              setParams({ source: c.id }, { replace: true })
            }
            onDone={done}
          />
        </div>
      )}
    </Page>
  );
}
