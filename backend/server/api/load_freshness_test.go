package api

import (
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// Billing's current load holds Stripe's customers and Payroll DB's people:
// the agent's key reads Stripe, so it is told how fresh Stripe is and nothing
// of Payroll DB, which the host's caller sees beside it. user-9 reads General's
// documents alone, so it is told of no connector.
func TestFoundryLoadConnectors(t *testing.T) {
	s, store := accessService(t)
	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)

	held := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	newest := held.Add(6 * time.Hour)
	failedAt := newest.Add(time.Hour)
	inputs := store.inputs["ont-1"]
	defer func() { store.inputs["ont-1"] = inputs }()
	payroll := access.TableRef{ConnectorID: "conn-2", Table: "salaries"}
	store.inputs["ont-1"] = foundrymodel.FoundryLoadInputs{LoadID: inputs.LoadID, VersionID: inputs.VersionID,
		Inputs: access.Inputs{Tables: []access.TableRef{stripeCustomers, payroll}, Sets: inputs.Inputs.Sets}}
	store.loadSources = map[string][]foundrymodel.FoundryLoadSource{"load-1": {
		{ConnectorID: "conn-1", Table: "customers", SyncID: "sync-held", SyncedAt: held},
		{ConnectorID: "conn-2", Table: "salaries", SyncID: "sync-pay", SyncedAt: held},
		{ConnectorID: "conn-gone", Table: "old", SyncID: "sync-old", SyncedAt: held},
	}}
	every := 3600
	paused := "the database refused the password for db.internal"
	store.rows = map[string]*foundrymodel.Connector{
		"conn-1": {ID: "conn-1", WorkspaceID: "ws-1", Kind: "stripe", Name: "Stripe", SecretHint: "sk_live…4f2a",
			Config: []byte(`{"account":"acct_secret"}`), SyncEverySeconds: &every, NextSyncAt: &failedAt},
		"conn-2": {ID: "conn-2", WorkspaceID: "ws-1", Kind: "postgres", Name: "Payroll DB", SchedulePaused: &paused},
	}
	store.tables = []*foundrymodel.ConnectorTable{
		{ConnectorID: "conn-1", WorkspaceID: "ws-1", TableName: "customers", SyncedAt: newest},
		{ConnectorID: "conn-1", WorkspaceID: "ws-1", TableName: "charges", SyncedAt: held},
		{ConnectorID: "conn-2", WorkspaceID: "ws-1", TableName: "salaries", SyncedAt: held},
	}
	why := "Stripe rejected the key sk_live_secret"
	store.syncs = []*foundrymodel.ConnectorSync{
		{ID: "sync-held", ConnectorID: "conn-1", WorkspaceID: "ws-1", Status: foundrymodel.ConnectorSyncSucceeded, FinishedAt: &newest},
		{ID: "sync-new", ConnectorID: "conn-1", WorkspaceID: "ws-1", Status: foundrymodel.ConnectorSyncFailed, Error: &why, FinishedAt: &failedAt},
	}
	get := &foundryv1.GetFoundryLoadRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Id: "load-1"}

	t.Run("a grantee, of the tables it reads", func(t *testing.T) {
		got, err := client.GetFoundryLoad(as(agent), get)
		if err != nil {
			t.Fatal(err)
		}
		load := got.GetLoad()
		if len(load.GetSources()) != 1 || load.GetSources()[0].GetTable() != "customers" || !load.GetSources()[0].GetSyncedAt().AsTime().Equal(held) {
			t.Fatalf("sources %+v", load.GetSources())
		}
		if len(load.GetConnectors()) != 1 {
			t.Fatalf("connectors %+v", load.GetConnectors())
		}
		c := load.GetConnectors()[0]
		if c.GetConnectorId() != "conn-1" || c.GetName() != "Stripe" || c.GetKind() != "stripe" ||
			!c.GetSyncedAt().AsTime().Equal(newest) || c.GetLastSyncId() != "sync-new" ||
			c.GetLastSyncStatus() != foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_FAILED ||
			!c.GetLastSyncFinishedAt().AsTime().Equal(failedAt) || c.GetProblem() != "failed" ||
			!c.GetNextSyncAt().AsTime().Equal(failedAt) || c.GetSyncEverySeconds() < int64(every) || c.GetPushed() {
			t.Fatalf("%+v", c)
		}
		raw := protojson.Format(got)
		for _, secret := range []string{"sk_live", "acct_secret", "rejected", "Payroll", "conn-2", "salaries", "db.internal", "conn-gone"} {
			if strings.Contains(raw, secret) {
				t.Fatalf("a grantee is told %q: %s", secret, raw)
			}
		}
		// The list keeps to the load's sources, and says nothing of how fresh they are.
		loads, err := client.ListFoundryLoads(as(agent), &foundryv1.ListFoundryLoadsRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
		if err != nil || len(loads.GetLoads()) != 1 || len(loads.GetLoads()[0].GetSources()) != 1 || loads.GetLoads()[0].GetConnectors() != nil {
			t.Fatalf("%+v, %v", loads, err)
		}
	})
	t.Run("a grantee reading no table", func(t *testing.T) {
		got, err := client.GetFoundryLoad(as(member), get)
		if err != nil {
			t.Fatal(err)
		}
		if got.GetLoad().GetSources() != nil || got.GetLoad().GetConnectors() != nil {
			t.Fatalf("%+v", got.GetLoad())
		}
	})
	t.Run("the host's caller, of every live connector", func(t *testing.T) {
		got, err := client.GetFoundryLoad(as(person), get)
		if err != nil {
			t.Fatal(err)
		}
		connectors := got.GetLoad().GetConnectors()
		if len(got.GetLoad().GetSources()) != 3 || len(connectors) != 2 || connectors[0].GetConnectorId() != "conn-1" ||
			connectors[1].GetConnectorId() != "conn-2" {
			t.Fatalf("%+v", got.GetLoad())
		}
		pay := connectors[1]
		if pay.GetProblem() != "paused" || pay.GetLastSyncId() != "" || !pay.GetSyncedAt().AsTime().Equal(held) || pay.GetNextSyncAt() != nil {
			t.Fatalf("%+v", pay)
		}
	})
}

func TestConnectorProblem(t *testing.T) {
	broken, paused, why := "member_left", "key rejected", "timed out"
	for name, tc := range map[string]struct {
		c    foundrymodel.Connector
		sync *foundrymodel.ConnectorSync
		want string
	}{
		"never synced": {want: ""},
		"succeeded":    {sync: &foundrymodel.ConnectorSync{Status: foundrymodel.ConnectorSyncSucceeded}, want: ""},
		"running":      {sync: &foundrymodel.ConnectorSync{Status: foundrymodel.ConnectorSyncRunning, Attempts: 2}, want: ""},
		"queued first": {sync: &foundrymodel.ConnectorSync{Status: foundrymodel.ConnectorSyncQueued}, want: ""},
		"retrying":     {sync: &foundrymodel.ConnectorSync{Status: foundrymodel.ConnectorSyncQueued, Attempts: 1, Error: &why}, want: "retrying"},
		"failed":       {sync: &foundrymodel.ConnectorSync{Status: foundrymodel.ConnectorSyncFailed}, want: "failed"},
		"cancelled":    {sync: &foundrymodel.ConnectorSync{Status: foundrymodel.ConnectorSyncCancelled}, want: ""},
		"paused": {c: foundrymodel.Connector{SchedulePaused: &paused},
			sync: &foundrymodel.ConnectorSync{Status: foundrymodel.ConnectorSyncFailed}, want: "paused"},
		"needs signing in": {c: foundrymodel.Connector{SchedulePaused: &paused, Account: &foundrymodel.ConnectorAccount{Broken: &broken}},
			want: "needs_sign_in"},
		"signed in": {c: foundrymodel.Connector{Account: &foundrymodel.ConnectorAccount{}}, want: ""},
	} {
		if got := connectorProblem(&tc.c, tc.sync); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
