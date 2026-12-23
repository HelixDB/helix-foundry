package store_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/connector"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	foundryplan "github.com/helixdb/helix-foundry/backend/plan"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/syncer"
)

// A REST definition whose tables' names change by case alone, end to end on
// MySQL, which matches names whatever their case: the next sync holds both
// tables under their new names with what it read, and the one after keeps them.
func TestRESTRenameByCaseKeepsTheTables(t *testing.T) {
	ctx := context.Background()
	rows := `{"id":1},{"id":2}`
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tickets" {
			fmt.Fprintf(w, `{"data":[%s]}`, rows)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":7}]}`)
	}))
	t.Cleanup(server.Close)
	original := http.DefaultTransport
	transport := original.(*http.Transport).Clone()
	transport.DialTLSContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&tls.Dialer{Config: server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	http.DefaultTransport = transport
	t.Cleanup(func() {
		http.DefaultTransport = original
		transport.CloseIdleConnections()
	})

	db := newTestStore(t)
	ws, connectorID := id26("RCR-WS"), id26("RCR-CONN")
	createWorkspace(t, ws)
	keys, err := secretbox.NewKeyring("k1", map[string][]byte{"k1": bytes.Repeat([]byte{1}, 32)})
	require.NoError(t, err)
	sealed, keyID, err := keys.Seal([]byte("token"), connector.SecretContext(connectorID))
	require.NoError(t, err)
	catalog := connector.NewCatalog(connector.DefaultEndpoints(), connector.Guard{AllowPrivate: true}, connector.S3Options{}, connector.EventsOptions{})
	kind, err := catalog.Kind("rest")
	require.NoError(t, err)
	const definition = `{"url":"https://helpdesk.example","auth":"bearer",
"root":{"name":"Tickets","path":"/tickets","rows":"data","key":["id"]},
"child":{"name":"Messages","path":"/tickets/{id}/messages","rows":"data","key":["id"]}}`
	settings, err := kind.Prepare(connector.Source{Settings: json.RawMessage(definition), Secret: "token"})
	require.NoError(t, err)
	require.NoError(t, db.CreateConnector(ctx, &model.Connector{ID: connectorID, WorkspaceID: ws, Kind: "rest", Name: "Helpdesk",
		Config: settings, SecretCiphertext: sealed, SecretKeyID: keyID, SecretHint: "…"}))
	plans := config.DefaultPlans()
	for i := range plans {
		plans[i].Kinds = append(plans[i].Kinds, "rest")
	}
	planCatalog, err := foundryplan.NewCatalog(plans, nil)
	require.NoError(t, err)
	bucket := &syncBucket{objects: map[string][]byte{}}
	s := &syncer.Syncer{
		DB: db, Catalog: catalog, Keys: keys, PlanCatalog: planCatalog, Refresh: db, Snapshots: bucket, MaxRows: 100, MaxBytes: 1 << 20, TempDir: t.TempDir(),
		Documents: bucket, MaxDocumentBytes: 1 << 20, MaxPDFBytes: 3 << 20, MaxPerStream: 1000, PurgeGrace: time.Hour,
		MonthBudget: func(time.Time) model.FoundryGraphBudget { return noBudget },
	}
	// synced runs a sync to its end and returns the tables held after it,
	// each with its rows, and the tables it says it changed.
	synced := func(tag string) (held map[string]int64, changed []string) {
		t.Helper()
		require.NoError(t, db.EnqueueConnectorSync(ctx, &model.ConnectorSync{ID: id26("RCR-" + tag), ConnectorID: connectorID, WorkspaceID: ws, Mode: model.ConnectorSyncFull}))
		claimed, err := db.ClaimConnectorSync(ctx, syncWorker, time.Minute, 1)
		require.NoError(t, err)
		require.NotNil(t, claimed)
		res, err := s.Run(ctx, claimed)
		require.NoError(t, err)
		require.NoError(t, db.FinishConnectorSync(ctx, claimed.ID, syncWorker, model.ConnectorSyncOutcome{Status: model.ConnectorSyncSucceeded, RowsSynced: &res.Rows}))
		tables, err := db.ListConnectorTables(ctx, ws, connectorID)
		require.NoError(t, err)
		held = map[string]int64{}
		for _, tbl := range tables {
			held[tbl.TableName] = tbl.RowCount
			assert.Contains(t, bucket.objects, tbl.S3Key)
		}
		return held, res.Changed
	}

	held, changed := synced("FIRST")
	assert.Equal(t, map[string]int64{"Tickets": 2, "Messages": 2}, held)
	assert.ElementsMatch(t, []string{"Tickets", "Messages"}, changed)

	settings, err = kind.Prepare(connector.Source{Settings: json.RawMessage(strings.NewReplacer("Tickets", "tickets", "Messages", "messages").Replace(definition)), Secret: "token"})
	require.NoError(t, err)
	require.NoError(t, db.UpdateConnector(ctx, ws, connectorID, model.ConnectorUpdate{Config: settings,
		SecretCiphertext: sealed, SecretKeyID: keyID, SecretHint: "…"}))
	rows += `,{"id":3}`
	held, changed = synced("RENAMED")
	assert.Equal(t, map[string]int64{"tickets": 3, "messages": 3}, held)
	assert.ElementsMatch(t, []string{"tickets", "messages"}, changed)

	held, changed = synced("AGAIN")
	assert.Equal(t, map[string]int64{"tickets": 3, "messages": 3}, held)
	assert.Empty(t, changed, "nothing changed since")
}
