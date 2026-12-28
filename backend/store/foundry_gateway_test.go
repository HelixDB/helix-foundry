package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/data/gateway"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// gatewaySource stores SharePoint Server connection SP-<tag> of workspace
// workspaceID, which it creates if need be.
func gatewaySource(t *testing.T, db store.Store, workspaceID, tag string) *model.Connector {
	t.Helper()
	createWorkspace(t, workspaceID)
	c := &model.Connector{ID: id26("SP-" + tag), WorkspaceID: workspaceID, Kind: model.ConnectorKindSharePointServer, Name: "Farm " + tag,
		Config: json.RawMessage(`{"description":""}`), SecretCiphertext: []byte("sealed"), SecretKeyID: "k1", Pushed: true}
	require.NoError(t, db.CreateConnector(context.Background(), c))
	return c
}

// gatewayWrite is a write to c with client token <token>, padded to 16 characters.
func gatewayWrite(c *model.Connector, token, body string) model.FoundryGatewayWrite {
	return model.FoundryGatewayWrite{WorkspaceID: c.WorkspaceID, ConnectorID: c.ID, ClientToken: fmt.Sprintf("%-16s", token),
		Request: gateway.Request([]byte(body)), SyncAfter: time.Minute}
}

func gatewayDoc(id, version, text string) gateway.Document {
	return gateway.Document{ExternalID: id, Version: version, Library: "Shared Documents", Title: id + ".docx", URL: "https://sp.corp.example/" + id,
		ModifiedAt: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC), Item: "scope:" + id, Text: text}
}

func gatewayRows(t *testing.T, db store.Store, c *model.Connector) map[string]string {
	t.Helper()
	rows, err := db.GatewayRows(context.Background(), c.ID, 0, 1000)
	require.NoError(t, err)
	out := map[string]string{}
	for _, r := range rows {
		switch {
		case r.Stored == nil:
			out[r.ExternalID] = fmt.Sprintf("%d tombstone", r.Seq)
		case r.Stored.Pending == nil:
			out[r.ExternalID] = fmt.Sprintf("%d %s published", r.Seq, r.Stored.Version)
		default:
			out[r.ExternalID] = fmt.Sprintf("%d %s %s", r.Seq, r.Stored.Version, r.Stored.Pending)
		}
	}
	return out
}

func TestGatewayDocuments(t *testing.T) {
	ctx := context.Background()
	db := newTestStore(t)
	c := gatewaySource(t, db, id26("WS-GW"), "A")

	// Each changed document takes the next seq, its text pending, and the
	// first write schedules a sync; an unchanged one takes nothing.
	answer, err := db.UpsertGatewayDocuments(ctx, gatewayWrite(c, "t1", "b1"), []gateway.Document{gatewayDoc("a", "1", "# A"), gatewayDoc("b", "1", "# B")}, 3)
	require.NoError(t, err)
	assert.Equal(t, gateway.DocumentsAnswer{Seq: 2, Stored: 2, Documents: 2}, answer)
	assert.Equal(t, map[string]string{"a": "1 1 # A", "b": "2 1 # B"}, gatewayRows(t, db, c))
	stored, err := db.GetConnector(ctx, c.WorkspaceID, c.ID)
	require.NoError(t, err)
	require.NotNil(t, stored.NextSyncAt, "a write schedules the connection's sync")

	answer, err = db.UpsertGatewayDocuments(ctx, gatewayWrite(c, "t2", "b2"), []gateway.Document{gatewayDoc("a", "1", "# A"), gatewayDoc("b", "2", "# B2")}, 3)
	require.NoError(t, err)
	assert.Equal(t, gateway.DocumentsAnswer{Seq: 3, Stored: 1, Unchanged: 1, Documents: 2}, answer)

	// A replay answers as the first write did; the token with another body
	// is refused, as is another kind of write under it.
	again, err := db.UpsertGatewayDocuments(ctx, gatewayWrite(c, "t2", "b2"), []gateway.Document{gatewayDoc("z", "1", "# Z")}, 3)
	require.NoError(t, err)
	assert.Equal(t, gateway.DocumentsAnswer{Seq: 3, Stored: 1, Unchanged: 1, Documents: 2, Replayed: true}, again)
	_, err = db.UpsertGatewayDocuments(ctx, gatewayWrite(c, "t2", "other"), []gateway.Document{gatewayDoc("z", "1", "# Z")}, 3)
	assert.ErrorIs(t, err, store.ErrGatewayTokenReused)
	_, err = db.DeleteGatewayDocuments(ctx, gatewayWrite(c, "t2", "b2"), []string{"a"})
	assert.ErrorIs(t, err, store.ErrGatewayTokenReused)

	// The cap counts live documents after the write, and refuses all of it.
	_, err = db.UpsertGatewayDocuments(ctx, gatewayWrite(c, "t3", "b3"), []gateway.Document{gatewayDoc("c", "1", "# C"), gatewayDoc("d", "1", "# D")}, 3)
	var full *store.GatewayFullError
	require.ErrorAs(t, err, &full)
	assert.Equal(t, store.GatewayFullError{Holds: 4, Max: 3}, *full)
	assert.Len(t, gatewayRows(t, db, c), 2, "a refused batch writes nothing")

	// A tombstone takes a seq and drops the text; an id not held is absent;
	// pushing it again makes it live.
	deleted, err := db.DeleteGatewayDocuments(ctx, gatewayWrite(c, "t4", "b4"), []string{"b", "nope"})
	require.NoError(t, err)
	assert.Equal(t, gateway.DeleteAnswer{Seq: 4, Deleted: 1, Absent: 1, Documents: 1}, deleted)
	deleted, err = db.DeleteGatewayDocuments(ctx, gatewayWrite(c, "t5", "b5"), []string{"b"})
	require.NoError(t, err)
	assert.Equal(t, gateway.DeleteAnswer{Seq: 4, Absent: 1, Documents: 1}, deleted, "a tombstone is not held live")
	assert.Equal(t, map[string]string{"a": "1 1 # A", "b": "4 tombstone"}, gatewayRows(t, db, c))
	answer, err = db.UpsertGatewayDocuments(ctx, gatewayWrite(c, "t6", "b6"), []gateway.Document{gatewayDoc("b", "3", "# B3")}, 3)
	require.NoError(t, err)
	assert.Equal(t, gateway.DocumentsAnswer{Seq: 5, Stored: 1, Documents: 2}, answer)
	rows, err := db.GatewayRows(ctx, c.ID, 1, 1)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "b", rows[0].ExternalID, "rows read after a seq, in seq order, a page at a time")
	assert.Equal(t, gateway.Meta{Version: "3", Library: "Shared Documents", Title: "b.docx", URL: "https://sp.corp.example/b", Item: "scope:b",
		ModifiedAt: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}, rows[0].Stored.Meta)
	seq, err := db.GatewaySeq(ctx, c.ID)
	require.NoError(t, err)
	assert.EqualValues(t, 5, seq)

	// Items are told by connector and external id.
	items, err := db.ListGatewayDocumentItems(ctx, []string{c.ID, id26("OTHER")})
	require.NoError(t, err)
	assert.Equal(t, map[string]map[string]string{c.ID: {"a": "scope:a", "b": "scope:b"}}, items)

	// The handshake lists what is pending or held by the set; a document
	// whose text a sync published and that the set no longer holds is left
	// out, so the gateway pushes it again.
	_, err = testDB.Exec(`UPDATE foundry_gateway_documents SET text=NULL WHERE connector_id=?`, c.ID)
	require.NoError(t, err)
	set := id26("FS-GW")
	_, err = testDB.Exec(`INSERT INTO foundry_document_sets (id, workspace_id, connector_id, stream, name, live_key) VALUES (?, ?, ?, 'documents', 'Documents', 1)`,
		set, c.WorkspaceID, c.ID)
	require.NoError(t, err)
	_, err = testDB.Exec(`INSERT INTO foundry_documents (id, workspace_id, set_id, external_id, source_version, source_at, name, media_type,
  size_bytes, sha256, status, s3_key, uploaded_at) VALUES (?, ?, ?, 'a', '1', NOW(6), 'a.docx', 'text/markdown', 3, ?, 'uploaded', 'k', NOW(6))`,
		id26("FD-GW"), c.WorkspaceID, set, fmt.Sprintf("%064d", 0))
	require.NoError(t, err)
	hand, err := db.GatewayHandshake(ctx, c.WorkspaceID, c.ID)
	require.NoError(t, err)
	assert.Equal(t, gateway.HandshakeAnswer{Seq: 5, Documents: []gateway.Held{{ExternalID: "a", Version: "1"}}}, hand)

	// That document (b) counts toward no cap, since the gateway can't see it
	// to delete it, and pushing it again stores its text, though its
	// version and text are what the row has.
	_, err = db.UpsertGatewayDocuments(ctx, gatewayWrite(c, "t9", "b9"), []gateway.Document{gatewayDoc("c", "1", "# C")}, 1)
	require.ErrorAs(t, err, &full)
	assert.Equal(t, store.GatewayFullError{Holds: 2, Max: 1}, *full)
	answer, err = db.UpsertGatewayDocuments(ctx, gatewayWrite(c, "t10", "b10"), []gateway.Document{gatewayDoc("a", "1", "# A"), gatewayDoc("b", "3", "# B3")}, 2)
	require.NoError(t, err)
	assert.Equal(t, gateway.DocumentsAnswer{Seq: 6, Stored: 1, Unchanged: 1, Documents: 2}, answer)
	assert.Equal(t, map[string]string{"a": "1 1 published", "b": "6 3 # B3"}, gatewayRows(t, db, c))

	// A document moved to a narrower permission scope under the same version
	// and text takes it: its readers must not keep the broader one.
	narrowed := gatewayDoc("a", "1", "# A")
	narrowed.Item = "scope:narrow"
	answer, err = db.UpsertGatewayDocuments(ctx, gatewayWrite(c, "t11", "b11"), []gateway.Document{narrowed}, 2)
	require.NoError(t, err)
	assert.Equal(t, gateway.DocumentsAnswer{Seq: 7, Stored: 1, Documents: 2}, answer)
	items, err = db.ListGatewayDocumentItems(ctx, []string{c.ID})
	require.NoError(t, err)
	assert.Equal(t, "scope:narrow", items[c.ID]["a"])
	answer, err = db.UpsertGatewayDocuments(ctx, gatewayWrite(c, "t12", "b12"), []gateway.Document{narrowed}, 2)
	require.NoError(t, err)
	assert.Equal(t, gateway.DocumentsAnswer{Seq: 7, Unchanged: 1, Documents: 2}, answer, "the same metadata again changes nothing")

	// Writes and the handshake refuse what isn't a live connection of the
	// workspace's of this kind, or a paused one.
	_, err = db.GatewayHandshake(ctx, id26("WS-OTHER"), c.ID)
	assert.ErrorIs(t, err, store.ErrNotFound)
	events := eventSource(t, db, c.WorkspaceID, "GW")
	_, err = db.UpsertGatewayDocuments(ctx, gatewayWrite(events, "t7", "b7"), []gateway.Document{gatewayDoc("a", "1", "# A")}, 3)
	assert.ErrorIs(t, err, store.ErrNotGatewaySource)
	_, err = db.GatewayHandshake(ctx, c.WorkspaceID, events.ID)
	assert.ErrorIs(t, err, store.ErrNotGatewaySource)
	_, err = testDB.Exec(`UPDATE connectors SET schedule_paused='the sync failed' WHERE id=?`, c.ID)
	require.NoError(t, err)
	_, err = db.DeleteGatewayDocuments(ctx, gatewayWrite(c, "t8", "b8"), []string{"a"})
	var paused *store.GatewayPausedError
	require.ErrorAs(t, err, &paused)
	assert.Equal(t, "the sync failed", paused.Reason)
}

func audiencePart(t *testing.T, generation int64, n, of int, people, items string) (gateway.AudiencePart, []byte) {
	t.Helper()
	body := []byte(fmt.Sprintf(`{"client_token":"6f1d0a4e-0000-4000-8000-%012d","generation":%d,"part":%d,"parts":%d,"people":[%s],"items":[%s]}`,
		generation*1000+int64(of*10+n), generation, n, of, people, items))
	p, err := gateway.ParseAudiencePart(body)
	require.NoError(t, err)
	return p, body
}

func TestGatewayAudiences(t *testing.T) {
	ctx := context.Background()
	db := newTestStore(t)
	c := gatewaySource(t, db, id26("WS-GWA"), "A")
	put := func(p gateway.AudiencePart, body []byte) (gateway.AudiencesAnswer, error) {
		w := gatewayWrite(c, "", string(body))
		w.ClientToken = p.ClientToken
		return db.PutGatewayAudiencePart(ctx, w, p, body)
	}
	_, _, ok, err := db.GatewaySnapshot(ctx, c.ID)
	require.NoError(t, err)
	assert.False(t, ok, "no snapshot yet")

	// A snapshot completes with its last missing part, in any order.
	two, twoBody := audiencePart(t, 5, 2, 2, `{"email":"grace@corp.example"}`, `{"id":"hr","members":["grace@corp.example","ada@corp.example"]}`)
	answer, err := put(two, twoBody)
	require.NoError(t, err)
	assert.Equal(t, gateway.AudiencesAnswer{Generation: 5, Received: 1, Parts: 2}, answer)
	one, oneBody := audiencePart(t, 5, 1, 2, `{"email":"ada@corp.example"}`, `{"id":"root","everyone":true}`)
	answer, err = put(one, oneBody)
	require.NoError(t, err)
	assert.Equal(t, gateway.AudiencesAnswer{Generation: 5, Received: 2, Parts: 2, Complete: true}, answer)
	snap, at, ok, err := db.GatewaySnapshot(ctx, c.ID)
	require.NoError(t, err)
	require.True(t, ok)
	assert.WithinDuration(t, time.Now(), at, time.Minute)
	assert.Equal(t, int64(5), snap.Generation)
	assert.Len(t, snap.People, 2)
	assert.Equal(t, []string{"ada@corp.example", "grace@corp.example"}, snap.Items[1].Members)
	replayed, err := put(one, oneBody)
	require.NoError(t, err)
	assert.True(t, replayed.Replayed && replayed.Complete)

	// A generation not above the last complete one is stale.
	stale, staleBody := audiencePart(t, 5, 1, 1, ``, ``)
	_, err = put(stale, staleBody)
	var staleErr *store.GatewayStaleError
	require.ErrorAs(t, err, &staleErr)
	assert.Equal(t, store.GatewayStaleError{Generation: 5, Held: 5}, *staleErr)

	// A part that says another count than its generation's is refused; a
	// newer generation's part drops an older one's unfinished parts.
	six, sixBody := audiencePart(t, 6, 1, 3, ``, ``)
	_, err = put(six, sixBody)
	require.NoError(t, err)
	odd, oddBody := audiencePart(t, 6, 2, 2, ``, ``)
	_, err = put(odd, oddBody)
	var refusal *gateway.Refusal
	require.ErrorAs(t, err, &refusal)
	seven, sevenBody := audiencePart(t, 7, 1, 2, ``, ``)
	_, err = put(seven, sevenBody)
	require.NoError(t, err)
	var parts int
	require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_gateway_audience_parts WHERE connector_id=?`, c.ID).Scan(&parts))
	assert.Equal(t, 1, parts, "generation 6's part is gone")

	// A snapshot its parts can't make is refused, and its parts dropped, so
	// the gateway sends the generation again; the last snapshot stays.
	bad, badBody := audiencePart(t, 7, 2, 2, ``, `{"id":"x","members":["eve@corp.example"]}`)
	_, err = put(bad, badBody)
	require.ErrorAs(t, err, &refusal)
	assert.Contains(t, refusal.Message, "not among its people")
	require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_gateway_audience_parts WHERE connector_id=?`, c.ID).Scan(&parts))
	assert.Zero(t, parts)
	snap, _, _, err = db.GatewaySnapshot(ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(5), snap.Generation)
	hand, err := db.GatewayHandshake(ctx, c.WorkspaceID, c.ID)
	require.NoError(t, err)
	require.NotNil(t, hand.Audiences)
	assert.Equal(t, int64(5), hand.Audiences.Generation)
}

func TestSweepGateway(t *testing.T) {
	ctx := context.Background()
	db := newTestStore(t)
	live := gatewaySource(t, db, id26("WS-GWS"), "LIVE")
	gone := gatewaySource(t, db, id26("WS-GWS"), "GONE")
	for _, c := range []*model.Connector{live, gone} {
		_, err := db.UpsertGatewayDocuments(ctx, gatewayWrite(c, "t1", "b1"), []gateway.Document{gatewayDoc("a", "1", "# A"), gatewayDoc("b", "1", "# B")}, 10)
		require.NoError(t, err)
	}
	_, err := db.DeleteGatewayDocuments(ctx, gatewayWrite(live, "t2", "b2"), []string{"b"})
	require.NoError(t, err)
	_, err = db.UpsertGatewayDocuments(ctx, gatewayWrite(live, "t3", "b3"), []gateway.Document{gatewayDoc("c", "1", "# C")}, 10)
	require.NoError(t, err)
	_, err = testDB.Exec(`INSERT INTO foundry_event_source_tokens (id, workspace_id, connector_id, hash, prefix, created_by) VALUES (?, ?, ?, ?, 'hx_ev_x', 'u')`,
		id26("TOK-GWS"), gone.WorkspaceID, gone.ID, fmt.Sprintf("%064d", 1))
	require.NoError(t, err)
	// A sync stored cursor 3: a's text published, b's tombstone applied, c's still pending.
	_, err = testDB.Exec(`UPDATE connectors SET change_cursor=CAST('{"seq":3}' AS JSON) WHERE id=?`, live.ID)
	require.NoError(t, err)
	require.NoError(t, db.DeleteConnector(ctx, gone.WorkspaceID, gone.ID))
	_, err = testDB.Exec(`UPDATE foundry_gateway_writes SET created_at=NOW(6) - INTERVAL 8 DAY WHERE client_token LIKE 't1%' AND connector_id=?`, live.ID)
	require.NoError(t, err)

	swept, err := db.SweepGateway(ctx, time.Now(), 500)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"a": "1 1 published", "c": "4 1 # C"}, gatewayRows(t, db, live))
	assert.Empty(t, gatewayRows(t, db, gone))
	for table, want := range map[string]int{"foundry_gateway_writes": 2, "foundry_gateway_sources": 1, "foundry_event_source_tokens": 0} {
		var n int
		require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&n))
		assert.Equal(t, want, n, table)
	}
	assert.Positive(t, swept)
	again, err := db.SweepGateway(ctx, time.Now(), 500)
	require.NoError(t, err)
	assert.Zero(t, again, "a second sweep finds nothing")

	// A connection whose snapshot is over a day old, and syncs only when its
	// gateway writes, gets a sync, once: the sync records the stale snapshot
	// as its problem, which schedules no other. A fresh one gets none.
	stale := gatewaySource(t, db, id26("WS-GWS"), "STALE")
	fresh := gatewaySource(t, db, id26("WS-GWS"), "FRESH")
	for c, age := range map[*model.Connector]time.Duration{stale: 25 * time.Hour, fresh: time.Hour} {
		_, err = testDB.Exec(`INSERT INTO foundry_gateway_sources (connector_id, workspace_id, audience_generation, audiences, audiences_at)
VALUES (?, ?, 1, '{}', NOW(6) - INTERVAL ? SECOND)`, c.ID, c.WorkspaceID, int(age.Seconds()))
		require.NoError(t, err)
	}
	due := func(c *model.Connector) bool {
		stored, err := db.GetConnector(ctx, c.WorkspaceID, c.ID)
		require.NoError(t, err)
		return stored.NextSyncAt != nil
	}
	require.False(t, due(stale))
	_, err = db.SweepGateway(ctx, time.Now(), 500)
	require.NoError(t, err)
	assert.True(t, due(stale), "a stale snapshot schedules a sync")
	assert.False(t, due(fresh), "a fresh snapshot schedules none")
	_, err = testDB.Exec(`UPDATE connectors SET next_sync_at=NULL WHERE id=?`, stale.ID)
	require.NoError(t, err)
	_, err = testDB.Exec(`INSERT INTO foundry_source_audiences (connector_id, workspace_id, problem, problem_at) VALUES (?, ?, 'stale', NOW(6))`,
		stale.ID, stale.WorkspaceID)
	require.NoError(t, err)
	_, err = db.SweepGateway(ctx, time.Now(), 500)
	require.NoError(t, err)
	assert.False(t, due(stale), "a problem recorded since it went stale schedules none")

	// A SharePoint Server connection's token authenticates, as an API source's does.
	_, err = testDB.Exec(`INSERT INTO foundry_event_source_tokens (id, workspace_id, connector_id, hash, prefix, created_by) VALUES (?, ?, ?, ?, 'hx_ev_x', 'u')`,
		id26("TOK-GWL"), live.WorkspaceID, live.ID, fmt.Sprintf("%064d", 2))
	require.NoError(t, err)
	token, err := db.ValidateFoundryEventSourceToken(ctx, fmt.Sprintf("%064d", 2))
	require.NoError(t, err)
	assert.Equal(t, live.ID, token.ConnectorID)
	_, err = db.EventSendState(ctx, live.WorkspaceID, live.ID)
	assert.True(t, errors.Is(err, store.ErrNotEventSource), "its token sends no pieces: %v", err)
}
