package api

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/connector"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/ports"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// A deleted connection's tables and documents are no subgraph grantee's,
// though the current load still holds them, as they are no source
// grantee's and no workspace grantee's
// (sourceaccess.TestWorkspaceGrantReadsOnlyLiveConnectors). Everything runs
// on the store (the test MySQL server) through the served API: the current
// load's subgraph support reads Slack's messages table and its Conversations
// set, and the helpdesk's tickets; core reads the helpdesk's accounts. Slack
// lists Bob in #general (C1) alone; #leadership (C2) is private to Ada.
func TestDeletedConnectionLeavesNothingToASubgraphGrantee(t *testing.T) {
	ctx := context.Background()
	const owner, bob, sam = "user-1", "user-bob", "user-sam"

	type visibility struct {
		Sources []string `json:"sources"`
		Rows    []struct {
			Source   string   `json:"source"`
			Prefixes []string `json:"prefixes"`
		} `json:"rows"`
		Documents json.RawMessage `json:"documents"`
	}
	type world struct {
		client              foundryv1.FoundryServiceClient
		asOwner             context.Context
		ws, ontology        string
		slack, helpdesk     string
		messages, tickets   string // the engine's source ids
		general, leadership string // Conversations documents
		sees                func(userID string) visibility
		read                func(userID string) (*foundryv1.ReadFoundryGraphResponse, error)
	}
	// slackOnly has support read Slack alone, not the tickets too.
	setup := func(t *testing.T, slackOnly bool) world {
		t.Helper()
		db, st := auditTxStore(t)
		exec := func(query string, args ...any) {
			t.Helper()
			_, err := db.Exec(query, args...)
			require.NoError(t, err, query)
		}
		w := world{ws: id.New(), slack: id.New(), helpdesk: id.New(), general: id.New(), leadership: id.New()}
		exec(`INSERT INTO workspaces (id) VALUES (?)`, w.ws)
		for _, c := range []struct{ id, kind string }{{w.slack, "slack"}, {w.helpdesk, "postgres"}} {
			require.NoError(t, st.CreateConnector(ctx, &foundrymodel.Connector{ID: c.id, WorkspaceID: w.ws, Kind: c.kind, Name: c.kind,
				Config: json.RawMessage(`{}`), SecretCiphertext: []byte{1}, SecretKeyID: "k1", SecretHint: "…1"}))
		}
		w.messages, w.tickets = ontologyagent.TableSourceID(w.slack, "messages"), ontologyagent.TableSourceID(w.helpdesk, "tickets")
		o := &foundrymodel.FoundryOntology{ID: id.New(), WorkspaceID: w.ws, Name: "Support", ProjectID: id.New(), TenantID: id.New(), ClientToken: id.New()}
		require.NoError(t, st.CreateFoundryOntology(ctx, o))
		w.ontology = o.ID

		gen := &foundrymodel.OntologyGeneration{ID: id.New(), WorkspaceID: w.ws, OntologyID: o.ID}
		for _, tb := range []access.TableRef{{ConnectorID: w.slack, Table: "messages"}, {ConnectorID: w.helpdesk, Table: "tickets"}, {ConnectorID: w.helpdesk, Table: "accounts"}} {
			exec(`INSERT INTO connector_tables (id, connector_id, workspace_id, table_name, columns, primary_key, foreign_keys,
  s3_key, row_count, sync_id, synced_at, change_seq) VALUES (?, ?, ?, ?, '[]', '[]', '[]', ?, 1, ?, NOW(6), 1)`,
				id.New(), tb.ConnectorID, w.ws, tb.Table, "snapshots/"+id.New(), id.New())
			gen.Input.Tables = append(gen.Input.Tables, foundrymodel.OntologyGenerationTable{ConnectorID: tb.ConnectorID, Table: tb.Table, SyncID: id.New()})
		}
		require.NoError(t, st.EnqueueOntologyGeneration(ctx, gen, 10))

		conversations := id.New()
		exec(`INSERT INTO foundry_document_sets (id, workspace_id, connector_id, stream, name, description, live_key)
VALUES (?, ?, ?, 'conversations', 'Conversations', '', 1)`, conversations, w.ws, w.slack)
		for doc, channel := range map[string]string{w.general: "C1", w.leadership: "C2"} {
			exec(`INSERT INTO foundry_documents (id, workspace_id, set_id, external_id, source_version, source_at, name, media_type,
  size_bytes, sha256, status, s3_key, uploaded_at) VALUES (?, ?, ?, ?, '1|v', NOW(6), ?, 'text/markdown', 1, ?, 'uploaded', ?, NOW(6))`,
				doc, w.ws, conversations, channel+":2026-12-01", channel, fmt.Sprintf("%064s", doc), "documents/"+doc)
		}

		bind := func(mapping, source, typ string) string {
			return fmt.Sprintf("[mappings.%[1]s]\nsource = %[2]q\n[mappings.%[1]s.bind.it]\ntype = %[3]q\nprops = { name = \"name\" }\nmissing = \"create\"\n", mapping, source, typ)
		}
		tickets := bind("tickets", w.tickets, "Message")
		if slackOnly {
			tickets = ""
		}
		def, err := json.Marshal(ontologyagent.Definition{Format: "agent_bundle", Status: ontologyagent.StatusDone, OntologyTOML: `
[subgraphs.core]
description = "Accounts."
[subgraphs.support]
description = "Conversations and tickets."
[types.Account]
subgraph = "core"
description = "A customer."
props = { id = "string", name = "string" }
key = ["id"]
[types.Message]
subgraph = "support"
description = "A message."
props = { id = "string", name = "string" }
key = ["id"]
`, MappingsTOML: bind("accounts", ontologyagent.TableSourceID(w.helpdesk, "accounts"), "Account") + bind("messages", w.messages, "Message") +
			tickets + fmt.Sprintf("[extractions.days]\ndocuments = [%q]\n[extractions.days.types.Message]\nprops = [\"name\"]\n", conversations)})
		require.NoError(t, err)
		v := &foundrymodel.OntologyVersion{ID: id.New(), WorkspaceID: w.ws, OntologyID: o.ID, Source: foundrymodel.OntologySourceGenerated,
			Format: foundrymodel.OntologyFormatAgentBundle, GenerationID: &gen.ID, Definition: def, DocumentSetIDs: &[]string{conversations},
			Subgraphs: []foundrymodel.OntologyVersionSubgraph{{Name: "core", Types: 1}, {Name: "support", Types: 1}}}
		require.NoError(t, st.CreateOntologyVersion(ctx, v))
		load := id.New()
		exec(`INSERT INTO foundry_loads (id, workspace_id, ontology_id, version_id, status, origin, finished_at) VALUES (?, ?, ?, ?, 'ready', 'user', NOW(6))`,
			load, w.ws, o.ID, v.ID)
		exec(`INSERT INTO foundry_load_access (load_id) VALUES (?)`, load)
		exec(`UPDATE foundry_ontologies SET current_load_id=?, current_version_id=? WHERE id=?`, load, v.ID, o.ID)
		for _, doc := range []string{w.general, w.leadership} {
			exec(`INSERT INTO foundry_load_documents (load_id, document_id, set_id) VALUES (?, ?, ?)`, load, doc, conversations)
		}

		email := func(raw string) connector.Email {
			e, ok := connector.ParseEmail(raw)
			require.True(t, ok)
			return e
		}
		people := map[connector.Email]connector.Person{email("ada@example.com"): {}, email("bob@example.com"): {}, email("sam@example.com"): {}}
		require.NoError(t, st.ReplaceSourceAudiences(ctx, w.ws, w.slack, time.Now(), connector.Audiences{People: people, Items: map[string]connector.Audience{
			"C1": connector.MembersAudience(email("ada@example.com"), email("bob@example.com"), email("sam@example.com")),
			"C2": connector.MembersAudience(email("ada@example.com"))}}))

		s, _ := accessService(t)
		s.deps.DB = st
		s.deps.Cfg.Foundry.Ontology.SplitSubgraphs = true
		s.deps.People = memberPeople{owner: {Role: ports.RoleOwner, RawAccess: true}, bob: {Role: ports.RoleMember, Email: "bob@example.com"},
			sam: {Role: ports.RoleMember, Email: "sam@example.com"}}
		read := &fakeFoundryRead{result: `{"asked_at":"2026-12-22","results":[{"ok":{"kind":"view","ontology_toml":"","mappings_toml":"","partial":["Message"]}}]}`}
		s.deps.FoundryRead = read
		conn, as := served(t, s)
		w.client = foundryv1.NewFoundryServiceClient(conn)
		w.asOwner = as(ports.Actor{Source: ports.SourceUser, UserID: owner, WorkspaceID: w.ws})

		user := func(id string) *foundryv1.FoundryPrincipal {
			return principalToProto(access.Principal{Kind: access.PrincipalUser, ID: id})
		}
		// Bob holds the subgraph; Sam, the control, the same by source grants.
		_, err = w.client.SetFoundryAccessGrants(w.asOwner, &foundryv1.SetFoundryAccessGrantsRequest{WorkspaceId: w.ws, Principal: user(bob),
			SubgraphGrants: &foundryv1.FoundrySubgraphGrantList{Refs: []*foundryv1.FoundrySubgraphRef{{OntologyId: o.ID, Subgraph: "support"}}}})
		require.NoError(t, err)
		_, err = w.client.SetFoundryAccessGrants(w.asOwner, &foundryv1.SetFoundryAccessGrantsRequest{WorkspaceId: w.ws, Principal: user(sam),
			Targets: []*foundryv1.FoundryAccessTarget{{Kind: foundryv1.FoundryAccessTarget_KIND_CONNECTOR, ConnectorId: w.slack},
				{Kind: foundryv1.FoundryAccessTarget_KIND_TABLE, ConnectorId: w.helpdesk, Table: "tickets"}}})
		require.NoError(t, err)

		w.read = func(userID string) (*foundryv1.ReadFoundryGraphResponse, error) {
			return w.client.ReadFoundryGraph(as(ports.Actor{Source: ports.SourceUser, UserID: userID, WorkspaceID: w.ws}),
				&foundryv1.ReadFoundryGraphRequest{WorkspaceId: w.ws, OntologyId: w.ontology, LoadId: load, ReadsJson: `[{"entity":{"type":"Message","id":"m-1"}}]`})
		}
		// sees is the visibility the agent is sent for userID's read.
		w.sees = func(userID string) visibility {
			t.Helper()
			read.requests = nil
			_, err := w.read(userID)
			require.NoError(t, err)
			require.NotEmpty(t, read.requests)
			raw := read.requests[len(read.requests)-1].GetVisibilityJson()
			t.Logf("%s: %s", userID, raw)
			var v visibility
			require.NoError(t, json.Unmarshal([]byte(raw), &v))
			return v
		}
		return w
	}
	t.Run("Slack", func(t *testing.T) {
		w := setup(t, false)
		for _, who := range []string{bob, sam} {
			before := w.sees(who)
			require.Equal(t, []string{w.tickets}, before.Sources, "%s: Slack's messages never whole", who)
			require.Len(t, before.Rows, 1)
			require.Equal(t, []string{"C1:"}, before.Rows[0].Prefixes, "%s: #general's rows alone", who)
			require.Contains(t, string(before.Documents), w.general)
			require.NotContains(t, string(before.Documents), w.leadership)
		}
		_, err := w.client.DeleteConnector(w.asOwner, &foundryv1.DeleteConnectorRequest{WorkspaceId: w.ws, Id: w.slack})
		require.NoError(t, err)

		control := w.sees(sam)
		assert.Equal(t, []string{w.tickets}, control.Sources, "a source grant of the deleted connection gives nothing")
		after := w.sees(bob)
		assert.NotContains(t, after.Sources, w.messages, "the deleted Slack's messages, whole: every channel's, #leadership's included")
		assert.NotEqual(t, `"all"`, string(after.Documents), "every channel's days, #leadership's included")
		assert.NotContains(t, string(after.Documents), w.leadership, "#leadership's day")
	})
	t.Run("Slack, all the subgraph reads, against the preview", func(t *testing.T) {
		w := setup(t, true)
		got, err := w.client.PreviewFoundryAccessChange(w.asOwner, &foundryv1.PreviewFoundryAccessChangeRequest{WorkspaceId: w.ws,
			Change: &foundryv1.FoundryAccessChange{Change: &foundryv1.FoundryAccessChange_DeleteConnector{DeleteConnector: w.slack}}})
		require.NoError(t, err)
		var bobs []*foundryv1.FoundryAccessLoss
		for _, l := range got.GetLosses() {
			if l.GetPrincipal().GetId() == bob {
				bobs = append(bobs, l)
			}
		}
		t.Logf("access:preview's losses for Bob: %v", bobs)
		require.Len(t, bobs, 1, "the owner is told Bob stops reading the ontology")
		require.False(t, bobs[0].GetKeepsPart())
		_, err = w.client.DeleteConnector(w.asOwner, &foundryv1.DeleteConnectorRequest{WorkspaceId: w.ws, Id: w.slack})
		require.NoError(t, err)
		_, err = w.read(bob)
		assert.Equal(t, codes.NotFound, status.Code(err), "as the preview said: %v", err)
	})
	t.Run("a connection with no permissions of its own", func(t *testing.T) {
		w := setup(t, false)
		_, err := w.client.DeleteConnector(w.asOwner, &foundryv1.DeleteConnectorRequest{WorkspaceId: w.ws, Id: w.helpdesk})
		require.NoError(t, err)
		assert.NotContains(t, w.sees(sam).Sources, w.tickets, "a source grant of the deleted connection gives nothing")
		assert.NotContains(t, w.sees(bob).Sources, w.tickets, "nor does a subgraph's")
	})
}
