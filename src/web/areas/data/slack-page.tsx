import { useNavigate } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { Cable, Plus } from "lucide-react";
import { paths } from "../../paths";
import { RefreshFailed, canManage, useWorkspace } from "../../ui";
import {
  Button,
  ButtonLink,
  EmptyState,
  Page,
  PageHeader,
  Section,
  SkeletonText,
  SourceLogo,
} from "../../kit";
import { SlackTab } from "../workspace/slack";
import { connectorsQuery } from "./data-api";
import { connectionsIn } from "./model";
import { ConnectionsGrid, connectionRow } from "./overview";
import { errorText } from "../../api";

// /data/slack: Slack in one place. Its connections, which sync its
// channels into Foundry (owners and admins connect one at
// /data/new/slack), and Founder in Slack, Helix's own Slack app
// (../workspace/slack.tsx), which answers people there and which a Slack
// connection may read through. Slack's ways back to the site
// (/slack/installed, a local install's /settings/slack) land here.

export function SlackPage() {
  const { id, role, grantee } = useWorkspace(),
    manage = canManage(role),
    navigate = useNavigate();
  const connectors = useQuery({ ...connectorsQuery(id), enabled: !grantee }),
    rows = connectionsIn(connectors.data?.connectors || [], {
      category: "slack",
    }).map(connectionRow);
  return (
    <Page>
      <PageHeader
        breadcrumbs={
          grantee
            ? undefined
            : [{ label: "Connectors", to: paths.data() }, { label: "Slack" }]
        }
        icon={<SourceLogo source="slack" size={42} />}
        title="Slack"
        subtitle="Sync Slack’s channels into Foundry, and ask Founder from Slack."
        actions={
          manage && (
            <ButtonLink
              variant="primary"
              icon={Plus}
              to={paths.newConnector("slack")}
            >
              Connect Slack
            </ButtonLink>
          )
        }
      />
      {/* A grantee reads only Founder in Slack: connections aren't theirs. */}
      {!grantee && (
        <Section title="Connections" id="dc-slack-connections">
          {connectors.data && <RefreshFailed query={connectors} />}
          {connectors.isPending ? (
            <SkeletonText lines={2} />
          ) : !connectors.data ? (
            <EmptyState
              size="sm"
              title="Couldn’t load your connections"
              text={errorText(connectors.error)}
              action={
                <Button onClick={() => void connectors.refetch()}>Retry</Button>
              }
            />
          ) : !rows.length ? (
            <EmptyState
              size="sm"
              icon={Cable}
              title="Slack isn’t connected"
              text={
                manage
                  ? "Connect it to sync its channels’ messages, people and conversations into Foundry."
                  : "An owner or admin can connect it."
              }
            />
          ) : (
            <ConnectionsGrid
              rows={rows}
              onOpen={(c) => navigate(paths.connection(c.id))}
            />
          )}
        </Section>
      )}
      <Section title="Founder in Slack" id="dc-founder-slack">
        <div className="dc-slack-app">
          <SlackTab />
        </div>
      </Section>
    </Page>
  );
}
