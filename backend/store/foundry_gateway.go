package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/gateway"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// foundry_gateway.go stores what a customer's Helix Gateway pushes to a
// SharePoint Server connection (connector kind sharepoint_server;
// plans/SHAREPOINT_SERVER_PUSH.md): its documents and tombstones, its audience
// snapshots in parts, and its writes' client tokens. Package gateway holds
// every rule of a body; this file applies a checked one under the
// connection's connectors row lock (FOR UPDATE), the first statement of each
// write, so seqs taken under it are commit order. The sharepoint_server kind
// reads it back (GatewayRows, GatewaySeq, GatewaySnapshot), and the sync
// worker sweeps it (SweepGateway).

// ErrNotGatewaySource is a connector of another kind where a SharePoint
// Server connection is needed.
var ErrNotGatewaySource = errors.New("store: connector is not a SharePoint Server connection")

// ErrGatewayTokenReused is a client token a write of the connection already
// took with another body.
var ErrGatewayTokenReused = errors.New("store: client token already used for a different request")

// GatewayPausedError is a write to a connection a permanent failure paused:
// Reason is its schedule_paused.
type GatewayPausedError struct{ Reason string }

func (e *GatewayPausedError) Error() string {
	return "store: SharePoint Server connection is paused: " + e.Reason
}

// GatewayFullError is an upsert that would leave the connection holding
// Holds live documents, past Max.
type GatewayFullError struct{ Holds, Max int }

func (e *GatewayFullError) Error() string {
	return fmt.Sprintf("store: the upsert would hold %d documents, past %d", e.Holds, e.Max)
}

// GatewayStaleError is a snapshot part whose Generation is not above the
// last complete snapshot's, Held.
type GatewayStaleError struct{ Generation, Held int64 }

func (e *GatewayStaleError) Error() string {
	return fmt.Sprintf("store: snapshot %d is not newer than snapshot %d", e.Generation, e.Held)
}

// lockGateway takes connection w's row lock and ensures its
// foundry_gateway_sources row, returning its seq and whether a sync is due.
// ErrNotFound is no live connector with this id in the workspace,
// ErrNotGatewaySource one of another kind, *GatewayPausedError a paused one.
func (s *mysqlDB) lockGateway(ctx context.Context, workspaceID, connectorID string) (seq int64, err error) {
	var kind string
	var paused sql.NullString
	err = s.db.QueryRowContext(ctx, `SELECT kind, schedule_paused FROM connectors
WHERE id=? AND workspace_id=? AND deleted_at IS NULL FOR UPDATE`, connectorID, workspaceID).Scan(&kind, &paused)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, ErrNotFound
	case err != nil:
		return 0, fmt.Errorf("lock SharePoint Server connection %s: %w", connectorID, err)
	case kind != model.ConnectorKindSharePointServer:
		return 0, ErrNotGatewaySource
	case paused.Valid:
		return 0, &GatewayPausedError{Reason: paused.String}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT IGNORE INTO foundry_gateway_sources (connector_id, workspace_id) VALUES (?, ?)`,
		connectorID, workspaceID); err != nil {
		return 0, fmt.Errorf("add SharePoint Server connection %s: %w", connectorID, err)
	}
	err = s.db.QueryRowContext(ctx, `SELECT seq FROM foundry_gateway_sources WHERE connector_id=?`, connectorID).Scan(&seq)
	return seq, err
}

// replayGateway answers a write whose client token the connection already
// holds: its stored answer, marked replayed, for the same kind and body,
// ErrGatewayTokenReused for another; found is false for a new token.
func (s *mysqlDB) replayGateway(ctx context.Context, w model.FoundryGatewayWrite, kind string, answer any) (found bool, err error) {
	var storedKind, request string
	var stored []byte
	err = s.db.QueryRowContext(ctx, `SELECT kind, request_sha256, answer FROM foundry_gateway_writes
WHERE connector_id=? AND client_token=?`, w.ConnectorID, w.ClientToken).Scan(&storedKind, &request, &stored)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read the write of this client token: %w", err)
	case storedKind != kind || request != w.Request:
		return true, ErrGatewayTokenReused
	}
	if err := json.Unmarshal(stored, answer); err != nil {
		return true, fmt.Errorf("read the answer of this client token: %w", err)
	}
	return true, nil
}

// finishGateway records a write: the connection's new seq, the write's
// client token and answer, and, when it changed what a sync reads and no
// sync of the connection is due, one w.SyncAfter from now.
func (s *mysqlDB) finishGateway(ctx context.Context, w model.FoundryGatewayWrite, kind string, seq int64, answer any, changed bool) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE foundry_gateway_sources SET seq=? WHERE connector_id=?`, seq, w.ConnectorID); err != nil {
		return fmt.Errorf("number SharePoint Server connection %s writes: %w", w.ConnectorID, err)
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO foundry_gateway_writes (connector_id, client_token, kind, request_sha256, answer)
VALUES (?, ?, ?, ?, CAST(? AS JSON))`, w.ConnectorID, w.ClientToken, kind, w.Request, string(raw)); err != nil {
		return fmt.Errorf("record the write of this client token: %w", err)
	}
	if !changed {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE connectors SET next_sync_at=NOW(6) + INTERVAL ? MICROSECOND
WHERE id=? AND next_sync_at IS NULL`, w.SyncAfter.Microseconds(), w.ConnectorID); err != nil {
		return fmt.Errorf("schedule SharePoint Server connection %s: %w", w.ConnectorID, err)
	}
	return nil
}

// gatewayHeldSQL is whether Foundry holds the live document g's text: still
// pending, or in its set at its version. One whose text a sync published and
// whose set has since dropped it (over the cap) holds nothing: the
// handshake leaves it out, a push of it stores its text again, and it
// counts toward no cap, since the gateway, not seeing it, can't delete it.
const gatewayHeldSQL = `g.deleted_at IS NULL AND (g.text IS NOT NULL OR EXISTS (
  SELECT 1 FROM foundry_document_sets st JOIN foundry_documents d ON d.set_id = st.id
  WHERE st.connector_id = g.connector_id AND d.live_external_id = g.external_id AND d.source_version = g.version))`

// heldGatewayDocuments counts the live documents whose text the connection
// holds (gatewayHeldSQL).
func (s *mysqlDB) heldGatewayDocuments(ctx context.Context, connectorID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_gateway_documents g WHERE g.connector_id=? AND `+gatewayHeldSQL,
		connectorID).Scan(&n)
	return n, err
}

// gatewayHeld is what the connection holds of ids: each one's metadata and
// text's SHA-256, whether it is live (not a tombstone), and whether its text
// is held (gatewayHeldSQL).
type gatewayHeld struct {
	meta       gateway.Meta
	sha256     string
	live, held bool
}

// unchanged is whether pushing d changes nothing h holds: its text held, and
// its text and every field of its metadata the same. Its item above all: a
// file moved to a narrower permission scope under the same version must
// take it, or its readers would keep the broader one.
func (h gatewayHeld) unchanged(d gateway.Document) bool {
	m := h.meta
	return h.held && h.sha256 == d.SHA256() && m.Version == d.Version && m.Item == d.Item && m.Library == d.Library &&
		m.Title == d.Title && m.URL == d.URL && m.ModifiedAt.Equal(gatewayTime(d.ModifiedAt))
}

// gatewayTime is t as a DATETIME(6) keeps it.
func gatewayTime(t time.Time) time.Time { return t.UTC().Round(time.Microsecond) }

func (s *mysqlDB) gatewayHeldOf(ctx context.Context, connectorID string, ids []string) (map[string]gatewayHeld, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT g.external_id, g.version, g.library, g.title, COALESCE(g.url, ''), g.item, g.modified_at,
  g.sha256, g.deleted_at IS NULL, `+gatewayHeldSQL+`
FROM foundry_gateway_documents g
WHERE g.connector_id=? AND g.external_id IN (`+idPlaceholders(len(ids))+`)`, append([]any{connectorID}, toAnySlice(ids)...)...)
	if err != nil {
		return nil, fmt.Errorf("read SharePoint Server documents: %w", err)
	}
	defer rows.Close()
	held := map[string]gatewayHeld{}
	for rows.Next() {
		var id string
		var h gatewayHeld
		if err := rows.Scan(&id, &h.meta.Version, &h.meta.Library, &h.meta.Title, &h.meta.URL, &h.meta.Item, &h.meta.ModifiedAt,
			&h.sha256, &h.live, &h.held); err != nil {
			return nil, err
		}
		held[id] = h
	}
	return held, rows.Err()
}

// UpsertGatewayDocuments stores a checked batch of documents in one
// transaction under the connection's row lock: a client token it holds
// answers as its first write did (ErrGatewayTokenReused for another body);
// a document whose text and metadata a live row already has, its text held
// (gatewayHeldSQL; gatewayHeld.unchanged), is unchanged; every other takes the next seq
// and replaces its row, a tombstone's too, with its text pending. A batch
// that would leave more than maxDocuments documents held is
// *GatewayFullError, and writes nothing.
func (s *mysqlDB) UpsertGatewayDocuments(ctx context.Context, w model.FoundryGatewayWrite, docs []gateway.Document, maxDocuments int) (
	gateway.DocumentsAnswer, error) {
	var answer gateway.DocumentsAnswer
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		seq, err := tx.lockGateway(ctx, w.WorkspaceID, w.ConnectorID)
		if err != nil {
			return err
		}
		if found, err := tx.replayGateway(ctx, w, gateway.Documents.Kind(), &answer); found || err != nil {
			answer.Replayed = found
			return err
		}
		ids := make([]string, len(docs))
		for i, d := range docs {
			ids[i] = d.ExternalID
		}
		held, err := tx.gatewayHeldOf(ctx, w.ConnectorID, ids)
		if err != nil {
			return err
		}
		live, err := tx.heldGatewayDocuments(ctx, w.ConnectorID)
		if err != nil {
			return err
		}
		var changed []gateway.Document
		for _, d := range docs {
			h, ok := held[d.ExternalID]
			switch {
			case ok && h.unchanged(d):
				answer.Unchanged++
				continue
			case !ok || !h.held:
				live++
			}
			changed = append(changed, d)
		}
		if live > maxDocuments {
			return &GatewayFullError{Holds: live, Max: maxDocuments}
		}
		for _, d := range changed {
			seq++
			if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_gateway_documents
  (connector_id, external_id, seq, version, library, title, url, modified_at, item, sha256, text, deleted_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)
ON DUPLICATE KEY UPDATE seq=VALUES(seq), version=VALUES(version), library=VALUES(library), title=VALUES(title), url=VALUES(url),
  modified_at=VALUES(modified_at), item=VALUES(item), sha256=VALUES(sha256), text=VALUES(text), deleted_at=NULL`,
				w.ConnectorID, d.ExternalID, seq, d.Version, d.Library, d.Title, nullString(d.URL), gatewayTime(d.ModifiedAt), d.Item, d.SHA256(),
				[]byte(d.Text)); err != nil {
				return fmt.Errorf("store SharePoint Server document %q: %w", d.ExternalID, err)
			}
		}
		answer.Seq, answer.Stored, answer.Documents = seq, len(changed), live
		return tx.finishGateway(ctx, w, gateway.Documents.Kind(), seq, answer, len(changed) > 0)
	})
	return answer, err
}

// DeleteGatewayDocuments tombstones the connection's live documents of ids
// in one transaction under its row lock, each with the next seq, its text
// dropped; an id it doesn't hold live is absent. A client token it holds
// answers as its first write did.
func (s *mysqlDB) DeleteGatewayDocuments(ctx context.Context, w model.FoundryGatewayWrite, ids []string) (gateway.DeleteAnswer, error) {
	var answer gateway.DeleteAnswer
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		seq, err := tx.lockGateway(ctx, w.WorkspaceID, w.ConnectorID)
		if err != nil {
			return err
		}
		if found, err := tx.replayGateway(ctx, w, gateway.Deletes.Kind(), &answer); found || err != nil {
			answer.Replayed = found
			return err
		}
		held, err := tx.gatewayHeldOf(ctx, w.ConnectorID, ids)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if !held[id].live {
				answer.Absent++
				continue
			}
			seq++
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_gateway_documents SET seq=?, text=NULL, deleted_at=NOW(6)
WHERE connector_id=? AND external_id=?`, seq, w.ConnectorID, id); err != nil {
				return fmt.Errorf("delete SharePoint Server document %q: %w", id, err)
			}
			answer.Deleted++
		}
		if answer.Documents, err = tx.heldGatewayDocuments(ctx, w.ConnectorID); err != nil {
			return err
		}
		answer.Seq = seq
		return tx.finishGateway(ctx, w, gateway.Deletes.Kind(), seq, answer, answer.Deleted > 0)
	})
	return answer, err
}

// PutGatewayAudiencePart stores one checked part of a snapshot, body as
// the gateway sent it, in one transaction under the connection's row lock:
//   - a client token it holds answers as its first write did;
//   - a generation not above the last complete snapshot's is
//     *GatewayStaleError;
//   - the parts of older generations still arriving are deleted, and a part
//     whose number the generation already holds is replaced; one that says
//     another count of parts than the generation's is a *gateway.Refusal;
//   - the generation's last missing part assembles its parts
//     (gateway.Assemble) into the connection's snapshot and deletes them.
//     A snapshot Assemble refuses deletes them too, so the gateway sends the
//     generation again, and that refusal is returned with the deletion
//     committed.
func (s *mysqlDB) PutGatewayAudiencePart(ctx context.Context, w model.FoundryGatewayWrite, part gateway.AudiencePart, body []byte) (
	gateway.AudiencesAnswer, error) {
	var answer gateway.AudiencesAnswer
	var refused error
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		seq, err := tx.lockGateway(ctx, w.WorkspaceID, w.ConnectorID)
		if err != nil {
			return err
		}
		if found, err := tx.replayGateway(ctx, w, gateway.Audiences.Kind(), &answer); found || err != nil {
			answer.Replayed = found
			return err
		}
		var held sql.NullInt64
		if err := tx.db.QueryRowContext(ctx, `SELECT audience_generation FROM foundry_gateway_sources WHERE connector_id=?`,
			w.ConnectorID).Scan(&held); err != nil {
			return fmt.Errorf("read SharePoint Server snapshot: %w", err)
		}
		if held.Valid && part.Generation <= held.Int64 {
			return &GatewayStaleError{Generation: part.Generation, Held: held.Int64}
		}
		if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_gateway_audience_parts WHERE connector_id=? AND generation<?`,
			w.ConnectorID, part.Generation); err != nil {
			return fmt.Errorf("drop older snapshot parts: %w", err)
		}
		var other int
		if err := tx.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_gateway_audience_parts
WHERE connector_id=? AND generation=? AND parts<>?`, w.ConnectorID, part.Generation, part.Parts).Scan(&other); err != nil {
			return fmt.Errorf("read snapshot parts: %w", err)
		}
		if other > 0 {
			return &gateway.Refusal{Message: fmt.Sprintf("snapshot %d was sent in another number of parts than %d", part.Generation, part.Parts)}
		}
		if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_gateway_audience_parts (connector_id, generation, part, parts, body)
VALUES (?, ?, ?, ?, ?) ON DUPLICATE KEY UPDATE body=VALUES(body)`, w.ConnectorID, part.Generation, part.Part, part.Parts, body); err != nil {
			return fmt.Errorf("store snapshot part: %w", err)
		}
		answer = gateway.AudiencesAnswer{Generation: part.Generation, Parts: part.Parts}
		rows, err := tx.db.QueryContext(ctx, `SELECT body FROM foundry_gateway_audience_parts WHERE connector_id=? AND generation=? ORDER BY part`,
			w.ConnectorID, part.Generation)
		if err != nil {
			return fmt.Errorf("read snapshot parts: %w", err)
		}
		var bodies [][]byte
		for rows.Next() {
			var b []byte
			if err := rows.Scan(&b); err != nil {
				rows.Close()
				return err
			}
			bodies = append(bodies, b)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		answer.Received = len(bodies)
		if answer.Received == part.Parts {
			if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_gateway_audience_parts WHERE connector_id=? AND generation=?`,
				w.ConnectorID, part.Generation); err != nil {
				return fmt.Errorf("drop snapshot parts: %w", err)
			}
			snapshot, err := assembleParts(bodies)
			var raw []byte
			if err == nil {
				raw, err = gateway.EncodeSnapshot(snapshot)
			}
			var refusal *gateway.Refusal
			if errors.As(err, &refusal) {
				refused = err
				return nil
			}
			if err != nil {
				return err
			}
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_gateway_sources SET audience_generation=?, audiences=?, audiences_at=NOW(6)
WHERE connector_id=?`, part.Generation, raw, w.ConnectorID); err != nil {
				return fmt.Errorf("store SharePoint Server snapshot: %w", err)
			}
			answer.Complete = true
		}
		return tx.finishGateway(ctx, w, gateway.Audiences.Kind(), seq, answer, answer.Complete)
	})
	if err == nil && refused != nil {
		return gateway.AudiencesAnswer{}, refused
	}
	return answer, err
}

// assembleParts reads stored parts' bodies, each checked when it was
// stored, and assembles their snapshot.
func assembleParts(bodies [][]byte) (gateway.Snapshot, error) {
	parts := make([]gateway.AudiencePart, len(bodies))
	for i, b := range bodies {
		p, err := gateway.ParseAudiencePart(b)
		if err != nil {
			return gateway.Snapshot{}, err
		}
		parts[i] = p
	}
	return gateway.Assemble(parts)
}

// GatewayHandshake is what the connection holds, for a restarted gateway:
// its seq, each live document at the version it holds, either pending or
// at the version its set holds (a document a sync dropped, its text gone,
// is left out, to be pushed again), and its last complete snapshot. Its
// limits are the caller's. ErrNotFound is no live connector with this id in
// the workspace, ErrNotGatewaySource one of another kind.
func (s *mysqlDB) GatewayHandshake(ctx context.Context, workspaceID, connectorID string) (gateway.HandshakeAnswer, error) {
	answer := gateway.HandshakeAnswer{Documents: []gateway.Held{}}
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		var kind string
		err := tx.db.QueryRowContext(ctx, `SELECT kind FROM connectors WHERE id=? AND workspace_id=? AND deleted_at IS NULL`,
			connectorID, workspaceID).Scan(&kind)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return err
		case kind != model.ConnectorKindSharePointServer:
			return ErrNotGatewaySource
		}
		var generation sql.NullInt64
		var at sql.NullTime
		err = tx.db.QueryRowContext(ctx, `SELECT seq, audience_generation, audiences_at FROM foundry_gateway_sources WHERE connector_id=?`,
			connectorID).Scan(&answer.Seq, &generation, &at)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if generation.Valid && at.Valid {
			answer.Audiences = &gateway.SnapshotHeld{Generation: generation.Int64, ReceivedAt: at.Time.UTC()}
		}
		rows, err := tx.db.QueryContext(ctx, `SELECT g.external_id, g.version FROM foundry_gateway_documents g
WHERE g.connector_id=? AND `+gatewayHeldSQL+`
ORDER BY g.external_id`, connectorID)
		if err != nil {
			return fmt.Errorf("read SharePoint Server documents: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var h gateway.Held
			if err := rows.Scan(&h.ExternalID, &h.Version); err != nil {
				return err
			}
			answer.Documents = append(answer.Documents, h)
		}
		return rows.Err()
	})
	return answer, err
}

// GatewaySeq is the last seq a write of the connection took, 0 for none.
func (s *mysqlDB) GatewaySeq(ctx context.Context, connectorID string) (int64, error) {
	var seq int64
	err := s.db.QueryRowContext(ctx, `SELECT seq FROM foundry_gateway_sources WHERE connector_id=?`, connectorID).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return seq, err
}

// GatewayRows returns up to limit of the connection's rows with seq above
// after, in seq order: each live document with its text while pending, and
// each tombstone.
func (s *mysqlDB) GatewayRows(ctx context.Context, connectorID string, after int64, limit int) ([]gateway.Row, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT external_id, seq, version, library, title, COALESCE(url, ''), modified_at, item, text,
  deleted_at IS NOT NULL FROM foundry_gateway_documents WHERE connector_id=? AND seq>? ORDER BY seq LIMIT ?`, connectorID, after, limit)
	if err != nil {
		return nil, fmt.Errorf("read SharePoint Server documents: %w", err)
	}
	defer rows.Close()
	var out []gateway.Row
	for rows.Next() {
		var r gateway.Row
		var stored gateway.Stored
		var deleted bool
		if err := rows.Scan(&r.ExternalID, &r.Seq, &stored.Version, &stored.Library, &stored.Title, &stored.URL, &stored.ModifiedAt,
			&stored.Item, &stored.Pending, &deleted); err != nil {
			return nil, fmt.Errorf("scan SharePoint Server document: %w", err)
		}
		if !deleted {
			stored.ModifiedAt = stored.ModifiedAt.UTC()
			r.Stored = &stored
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GatewaySnapshot is the connection's last complete audience snapshot and
// when it completed; ok is false for none.
func (s *mysqlDB) GatewaySnapshot(ctx context.Context, connectorID string) (_ gateway.Snapshot, at time.Time, ok bool, _ error) {
	var raw []byte
	var completed sql.NullTime
	err := s.db.QueryRowContext(ctx, `SELECT audiences, audiences_at FROM foundry_gateway_sources WHERE connector_id=?`,
		connectorID).Scan(&raw, &completed)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (raw == nil || !completed.Valid) {
		return gateway.Snapshot{}, time.Time{}, false, nil
	}
	if err != nil {
		return gateway.Snapshot{}, time.Time{}, false, fmt.Errorf("read SharePoint Server snapshot: %w", err)
	}
	var snap gateway.Snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return gateway.Snapshot{}, time.Time{}, false, fmt.Errorf("read SharePoint Server snapshot: %w", err)
	}
	return snap, completed.Time.UTC(), true, nil
}

// GatewaySnapshotAt is when the connection's last complete audience
// snapshot completed, without reading it; ok is false for none.
func (s *mysqlDB) GatewaySnapshotAt(ctx context.Context, connectorID string) (time.Time, bool, error) {
	var completed sql.NullTime
	err := s.db.QueryRowContext(ctx, `SELECT audiences_at FROM foundry_gateway_sources WHERE connector_id=?`, connectorID).Scan(&completed)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return time.Time{}, false, nil
	case err != nil:
		return time.Time{}, false, fmt.Errorf("read SharePoint Server snapshot time: %w", err)
	}
	return completed.Time.UTC(), completed.Valid, nil
}

// ListGatewayDocumentItems is the item each pushed document of connectorIDs
// belongs to, by connector and external id: none for a connector of
// another kind.
func (s *mysqlDB) ListGatewayDocumentItems(ctx context.Context, connectorIDs []string) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	if len(connectorIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT connector_id, external_id, item FROM foundry_gateway_documents
WHERE connector_id IN (`+idPlaceholders(len(connectorIDs))+`)`, toAnySlice(connectorIDs)...)
	if err != nil {
		return nil, fmt.Errorf("read SharePoint Server items: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var connectorID, externalID, item string
		if err := rows.Scan(&connectorID, &externalID, &item); err != nil {
			return nil, err
		}
		if out[connectorID] == nil {
			out[connectorID] = map[string]string{}
		}
		out[connectorID][externalID] = item
	}
	return out, rows.Err()
}

// deletedGatewaySources are the SharePoint Server connections deleted.
const deletedGatewaySources = `SELECT id FROM connectors WHERE kind = 'sharepoint_server' AND deleted_at IS NOT NULL`

// SweepGateway tidies what gateways pushed, at most limit rows a statement,
// and returns how many rows it removed or cleared:
//   - of each live connection, the text of every document with seq at or
//     below its stored change cursor's (a sync published it), and its
//     tombstones there (a sync applied them);
//   - every row of a deleted connection, its send tokens included;
//   - writes older than gateway.Retention, and snapshot parts older than a
//     day (a snapshot the gateway never finished).
//
// It also schedules a sync of each live connection whose last complete
// snapshot is older than connector.MaxSnapshotAge and no sync is due of,
// once: a connection syncs only when its gateway writes, so one gone quiet
// would never read its stale snapshot, and its audiences would stay fresh
// for access.MaxAudienceAge. That sync's read records the stale snapshot as
// the connection's problem, after which access.MaxFailingAudienceAge
// applies; a problem recorded since the snapshot went stale schedules none.
func (s *mysqlDB) SweepGateway(ctx context.Context, now time.Time, limit int) (int, error) {
	if _, err := s.db.ExecContext(ctx, `UPDATE connectors c JOIN foundry_gateway_sources g ON g.connector_id = c.id
SET c.next_sync_at = ?
WHERE c.kind = 'sharepoint_server' AND c.deleted_at IS NULL AND c.schedule_paused IS NULL AND c.next_sync_at IS NULL
  AND g.audiences_at < ?
  AND NOT EXISTS (SELECT 1 FROM foundry_source_audiences a
    WHERE a.connector_id = c.id AND a.problem_at >= g.audiences_at + INTERVAL ? MICROSECOND)`,
		now.UTC(), now.Add(-connector.MaxSnapshotAge).UTC(), connector.MaxSnapshotAge.Microseconds()); err != nil {
		return 0, fmt.Errorf("schedule SharePoint Server connections with stale snapshots: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, change_cursor FROM connectors
WHERE kind = 'sharepoint_server' AND deleted_at IS NULL AND change_cursor IS NOT NULL`)
	if err != nil {
		return 0, fmt.Errorf("list SharePoint Server connections: %w", err)
	}
	cursors := map[string]int64{}
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return 0, err
		}
		var cursor struct {
			Seq int64 `json:"seq"`
		}
		if json.Unmarshal(raw, &cursor) == nil && cursor.Seq > 0 {
			cursors[id] = cursor.Seq
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	type statement struct {
		q    string
		args []any
	}
	var statements []statement
	for id, seq := range cursors {
		statements = append(statements,
			statement{`UPDATE foundry_gateway_documents SET text=NULL WHERE connector_id=? AND seq<=? AND text IS NOT NULL LIMIT ?`, []any{id, seq, limit}},
			statement{`DELETE FROM foundry_gateway_documents WHERE connector_id=? AND seq<=? AND deleted_at IS NOT NULL LIMIT ?`, []any{id, seq, limit}})
	}
	for _, table := range []string{"foundry_gateway_documents", "foundry_gateway_audience_parts", "foundry_gateway_writes", "foundry_gateway_sources"} {
		statements = append(statements, statement{`DELETE FROM ` + table + ` WHERE connector_id IN (` + deletedGatewaySources + `) LIMIT ?`, []any{limit}})
	}
	statements = append(statements,
		statement{`DELETE FROM foundry_event_source_tokens WHERE connector_id IN (` + deletedGatewaySources + `) LIMIT ?`, []any{limit}},
		statement{`DELETE FROM foundry_gateway_writes WHERE created_at < ? LIMIT ?`, []any{now.Add(-gateway.Retention).UTC(), limit}},
		statement{`DELETE FROM foundry_gateway_audience_parts WHERE created_at < ? LIMIT ?`, []any{now.Add(-24 * time.Hour).UTC(), limit}})
	swept := 0
	for _, st := range statements {
		res, err := s.db.ExecContext(ctx, st.q, st.args...)
		if err != nil {
			return swept, fmt.Errorf("sweep SharePoint Server pushes: %w", err)
		}
		n, _ := res.RowsAffected()
		swept += int(n)
	}
	return swept, nil
}
