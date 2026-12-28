package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/helixdb/helix-foundry/backend/data/gateway"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

var (
	_ Pushed           = (*sharepointServerKind)(nil)
	_ DocumentKind     = (*sharepointServerKind)(nil)
	_ Audienced        = (*sharepointServerKind)(nil)
	_ AudiencesStamped = (*sharepointServerKind)(nil)
)

const (
	// sharepointTable is a SharePoint Server connection's one table: a row
	// per live document its gateway pushed, keyed by external_id.
	sharepointTable = "documents"
	// SharePointStream is its stream: each document's Markdown, in the set
	// "Documents".
	SharePointStream = "documents"
	// sharepointPage is how many rows one read of the store returns: each
	// may carry up to foundry.documents.max_bytes of pending text.
	sharepointPage = 25
	// MaxSnapshotAge is how old a gateway's last complete audience snapshot
	// may be when a sync reads it: an older one is a problem on the
	// connection, and its audiences go stale (access.MaxFailingAudienceAge).
	MaxSnapshotAge = 24 * time.Hour
)

// GatewayPushes is what the sharepoint_server kind reads of what a
// connection's gateway pushed; Foundry's store implements it.
type GatewayPushes interface {
	// GatewaySeq is the last seq a write of the connection took, 0 for none.
	GatewaySeq(ctx context.Context, connectorID string) (int64, error)
	// GatewayRows returns up to limit rows with seq above after, in seq
	// order: live documents, with their text while pending, and tombstones.
	GatewayRows(ctx context.Context, connectorID string, after int64, limit int) ([]gateway.Row, error)
	// GatewaySnapshot is the last complete audience snapshot and when it
	// completed; ok is false for none.
	GatewaySnapshot(ctx context.Context, connectorID string) (gateway.Snapshot, time.Time, bool, error)
	// GatewaySnapshotAt is when the last complete snapshot completed,
	// without reading it; ok is false for none.
	GatewaySnapshotAt(ctx context.Context, connectorID string) (time.Time, bool, error)
}

// SharePointServerSettings are a SharePoint Server connection's: what its
// documents are, for people and Foundry's agent (its set's description).
// It has no credential: its gateway pushes with the connection's send
// tokens.
type SharePointServerSettings struct {
	Description string `json:"description"`
}

// errGatewayUnwired is a sync asked of a catalog built without the store
// (Catalog.WithGatewayPushes).
var errGatewayUnwired = errors.New("connector: this catalog's sharepoint_server kind discovers but cannot sync")

// sharepointServerKind is on-premises SharePoint (2016, 2019, Subscription
// Edition) as the customer's Helix Gateway pushes it
// (plans/SHAREPOINT_SERVER_PUSH.md): Foundry never dials the farm. Its rows
// are Helix's own, so it is Pushed: a change read takes the writes above the
// cursor's seq in seq order, a full read every live document. A document's
// row is its metadata, and its Markdown a document of the one stream,
// SharePointStream, under the zero Keep: the door keeps a connection at
// foundry.documents.max_per_stream live documents, so no read meets the cap.
// Its audiences are the gateway's last complete snapshot, and a document's
// item is the permission scope it was pushed with.
type sharepointServerKind struct{ pushes GatewayPushes }

func (k *sharepointServerKind) Name() string        { return "sharepoint_server" }
func (k *sharepointServerKind) DisplayName() string { return "SharePoint Server" }

// Hint is empty: there is no credential. Send tokens show their own prefix.
func (k *sharepointServerKind) Hint(string) string { return "" }

// Prepare takes a description, trimmed and at most 1,000 characters, and
// nothing else; no credential.
func (k *sharepointServerKind) Prepare(src Source) (json.RawMessage, error) {
	if src.Secret != "" {
		return nil, invalid("a SharePoint Server connection takes no key: its Helix Gateway sends with a send token")
	}
	var s SharePointServerSettings
	if len(bytes.TrimSpace(src.Settings)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(src.Settings))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&s); err != nil {
			return nil, invalid("a SharePoint Server connection takes a description, and no other settings")
		}
	}
	s.Description = strings.TrimSpace(s.Description)
	if n := utf8.RuneCountInString(s.Description); n > maxEventsDescription {
		return nil, invalid("a description holds at most %d characters; this one holds %d", maxEventsDescription, n)
	}
	return encodeJSON(s), nil
}

// sharepointColumns are the documents table's columns: url is null where
// the gateway sent none.
var sharepointColumns = []Column{
	{Name: "external_id", Type: "string"}, {Name: "version", Type: "string"}, {Name: "library", Type: "string"},
	{Name: "title", Type: "string"}, {Name: "url", Type: "string", Nullable: true}, {Name: "modified_at", Type: "string"},
	{Name: "item", Type: "string"},
}

// Discover lists the one table. It reads nothing, so it never fails.
func (k *sharepointServerKind) Discover(context.Context, Source) (Discovery, error) {
	return Discovery{Tables: []Table{{Name: sharepointTable, Columns: sharepointColumns, PrimaryKey: []string{"external_id"}}}}, nil
}

// Streams is the one stream, its set "Documents" described by the
// connection's description.
func (k *sharepointServerKind) Streams(src Source) []Stream {
	var s SharePointServerSettings
	_ = json.Unmarshal(orEmpty(src.Settings), &s) // stored by Prepare
	description := s.Description
	if description == "" {
		description = "Files of on-premises SharePoint document libraries, converted to Markdown by the customer's Helix Gateway."
	}
	return []Stream{{Name: SharePointStream, Table: sharepointTable, Title: "Documents", Description: description, Format: Markdown}}
}

func (k *sharepointServerKind) Capture(_ Source, table string) Capture {
	if table == sharepointTable {
		return CaptureEvents
	}
	return CaptureFull
}

// gatewayCursor is where a change read starts: the seq of the last write
// the table holds.
type gatewayCursor struct {
	Seq *int64 `json:"seq"`
}

func readGatewayCursor(cursor json.RawMessage) (int64, error) {
	var c gatewayCursor
	if err := json.Unmarshal(cursor, &c); err != nil || c.Seq == nil || *c.Seq < 0 {
		return 0, fmt.Errorf("read SharePoint Server cursor %s: not {\"seq\": n}", cursor)
	}
	return *c.Seq, nil
}

// Start is the connection's seq: a full read writes every live document,
// any it reads that a later write changed are written again by the next
// change read.
func (k *sharepointServerKind) Start(ctx context.Context, src Source, _ []Table) (Start, error) {
	if k.pushes == nil {
		return Start{}, errGatewayUnwired
	}
	seq, err := k.pushes.GatewaySeq(ctx, src.ConnectorID)
	if err != nil {
		return Start{}, err
	}
	return Start{Cursor: encodeJSON(gatewayCursor{Seq: &seq})}, nil
}

// Sync is SyncDocuments with no stream on: rows only.
func (k *sharepointServerKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	return k.SyncDocuments(ctx, src, table, w, noDocuments{})
}

// SyncDocuments writes a row for every live document and offers each to
// docs: written with its pending text when Want says yes, dropped when its
// text is gone (a sync published it, and its document has left the set
// since), so the handshake leaves it out and the gateway pushes it again.
func (k *sharepointServerKind) SyncDocuments(ctx context.Context, src Source, table Table, w RowWriter, docs DocumentWriter) (Table, error) {
	if k.pushes == nil {
		return Table{}, errGatewayUnwired
	}
	if docs == nil {
		docs = noDocuments{}
	}
	err := k.walk(ctx, src.ConnectorID, 0, -1, func(r gateway.Row) error {
		if r.Stored == nil {
			return nil
		}
		if err := w.WriteJSON(sharepointRow(r.ExternalID, r.Stored.Meta)); err != nil {
			return err
		}
		return offerDocument(ctx, docs, r)
	})
	return table, err
}

// walk calls fn with the connection's rows with seq above after, in seq
// order, through seq through (none past it; every row for a negative
// through), a page at a time.
func (k *sharepointServerKind) walk(ctx context.Context, connectorID string, after, through int64, fn func(gateway.Row) error) error {
	for {
		rows, err := k.pushes.GatewayRows(ctx, connectorID, after, sharepointPage)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if through >= 0 && r.Seq > through {
				return nil
			}
			if err := fn(r); err != nil {
				return err
			}
			after = r.Seq
		}
		if len(rows) < sharepointPage {
			return nil
		}
	}
}

// offerDocument offers a live row's document to docs.
func offerDocument(ctx context.Context, docs DocumentWriter, r gateway.Row) error {
	m := r.Stored.Meta
	if !docs.Want(SharePointStream, r.ExternalID, m.Version) {
		return nil
	}
	if r.Stored.Pending == nil {
		return docs.Drop(SharePointStream, r.ExternalID)
	}
	return docs.Put(ctx, SharePointStream, Document{ExternalID: r.ExternalID, Version: m.Version, At: m.ModifiedAt,
		Title: m.Title, URL: m.URL, Text: r.Stored.Pending})
}

// sharepointRow is a live document's row: its metadata, url null for none.
func sharepointRow(externalID string, m gateway.Meta) []byte {
	var link any
	if m.URL != "" {
		link = m.URL
	}
	return encodeJSON(map[string]any{
		"external_id": externalID, "version": m.Version, "library": m.Library, "title": m.Title, "url": link,
		"modified_at": m.ModifiedAt.UTC().Format(time.RFC3339Nano), "item": m.Item,
	})
}

// Changes writes every write above the cursor up to the connection's seq
// when it begins: an upsert's row and document, a tombstone's delete,
// which removes its document. It returns the last seq it read, or the
// cursor when none waits.
func (k *sharepointServerKind) Changes(ctx context.Context, src Source, _ []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	if k.pushes == nil {
		return nil, errGatewayUnwired
	}
	after, err := readGatewayCursor(cursor)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCursorExpired, err)
	}
	through, err := k.pushes.GatewaySeq(ctx, src.ConnectorID)
	if err != nil {
		return nil, err
	}
	last := after
	err = k.walk(ctx, src.ConnectorID, after, through, func(r gateway.Row) error {
		last = r.Seq
		if r.Stored == nil {
			return w.Delete(sharepointTable, map[string]any{"external_id": r.ExternalID})
		}
		if err := w.UpsertJSON(sharepointTable, sharepointRow(r.ExternalID, r.Stored.Meta)); err != nil {
			return err
		}
		return offerDocument(ctx, w, r)
	})
	if err != nil {
		return nil, err
	}
	return encodeJSON(gatewayCursor{Seq: &last}), nil
}

// Backlog is some when a write took a seq past the cursor's, none otherwise.
func (k *sharepointServerKind) Backlog(ctx context.Context, src Source, cursor json.RawMessage) (Backlog, error) {
	if k.pushes == nil {
		return BacklogNone, errGatewayUnwired
	}
	after, err := readGatewayCursor(cursor)
	if err != nil {
		return BacklogNone, err
	}
	seq, err := k.pushes.GatewaySeq(ctx, src.ConnectorID)
	if err != nil || seq <= after {
		return BacklogNone, err
	}
	return BacklogSome, nil
}

// Audiences are the gateway's last complete snapshot: its people by email
// (a guest a Person's Guest) and each item everyone's or its members'. None
// yet, or one older than MaxSnapshotAge, is a refusal, which the syncer
// records as the connection's problem.
func (k *sharepointServerKind) Audiences(ctx context.Context, src Source) (Audiences, error) {
	if k.pushes == nil {
		return Audiences{}, errGatewayUnwired
	}
	snap, at, ok, err := k.pushes.GatewaySnapshot(ctx, src.ConnectorID)
	switch {
	case err != nil:
		return Audiences{}, err
	case !ok:
		return Audiences{}, refused(nil, "the Helix Gateway has not sent who can see what yet: check that its sync to Helix Foundry is on")
	case time.Since(at) > MaxSnapshotAge:
		return Audiences{}, refused(nil, "the Helix Gateway last sent who can see what on %s: check that it is running", at.Format("2 January 2006 15:04 UTC"))
	}
	a := Audiences{People: map[Email]Person{}, Items: map[string]Audience{}}
	for _, p := range snap.People {
		if e, ok := ParseEmail(p.Email); ok {
			a.People[e] = Person{Guest: p.Guest}
		}
	}
	for _, item := range snap.Items {
		if item.Everyone {
			a.Items[item.ID] = EveryoneAudience()
			continue
		}
		members := make([]Email, 0, len(item.Members))
		for _, m := range item.Members {
			if e, ok := ParseEmail(m); ok {
				members = append(members, e)
			}
		}
		a.Items[item.ID] = MembersAudience(members...)
	}
	return a, nil
}

// AudiencesChangedAt is when the gateway's last complete snapshot
// completed: a sync reads a snapshot newer than its last read at once.
func (k *sharepointServerKind) AudiencesChangedAt(ctx context.Context, src Source) (time.Time, bool, error) {
	if k.pushes == nil {
		return time.Time{}, false, errGatewayUnwired
	}
	return k.pushes.GatewaySnapshotAt(ctx, src.ConnectorID)
}

// ItemOfDocument is the permission scope the gateway pushed the document
// with, which the ref's reader read from Foundry's store.
func (k *sharepointServerKind) ItemOfDocument(doc access.DocumentRef) (string, bool) {
	return doc.Item, doc.Stream == SharePointStream && doc.Item != ""
}

// TableRows is the zero rule: the documents table keys its rows by file,
// not scope, so only full readers read it.
func (k *sharepointServerKind) TableRows(string) access.RowRule { return access.RowRule{} }
