package draftplan

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"google.golang.org/grpc/codes"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// MaxDocumentSets is the most document sets a generation reads: a
// workspace's cap on the sets it creates, which the agent's turn is sized
// for. A workspace that inherited more from its ontologies picks among them.
const MaxDocumentSets = 20

// Store is what resolving a draft's sources reads: the workspace's
// connectors, their synced tables, its document sets and documents, and a
// plan step's base generation. The backend's store is one.
type Store interface {
	ListConnectors(ctx context.Context, workspaceID string) ([]*model.Connector, error)
	// GetConnectorName answers the name of the workspace's connector, deleted
	// or not; store.ErrNotFound when it has none.
	GetConnectorName(ctx context.Context, workspaceID, id string) (string, error)
	ListConnectorTables(ctx context.Context, workspaceID, connectorID string) ([]*model.ConnectorTable, error)
	ListFoundryDocumentSets(ctx context.Context, workspaceID string) ([]*model.FoundryDocumentSet, error)
	// ListFoundryDocumentsByID answers the documents with the ids, deleted
	// or not, by id; an id with no document is absent.
	ListFoundryDocumentsByID(ctx context.Context, workspaceID string, ids []string) (map[string]*model.FoundryDocument, error)
	// CountReadableFoundryTextDocuments counts the uploaded documents of the
	// sets a generation stages as text.
	CountReadableFoundryTextDocuments(ctx context.Context, workspaceID string, setIDs []string) (int, error)
	GetOntologyGeneration(ctx context.Context, ontologyID, id string) (*model.OntologyGeneration, error)
}

// SourceError is a source a draft can't read, in the words to show, with
// the code the API answers it with: NotFound for a connector or set that
// isn't there, InvalidArgument for one chosen the wrong way,
// FailedPrecondition for one with nothing to read yet. GenerateOntology
// answers it as it is; a plan step holds refused with its message.
type SourceError struct {
	Code    codes.Code
	Message string
}

func (e *SourceError) Error() string { return e.Message }

// refuse is a SourceError.
func refuse(code codes.Code, format string, args ...any) error {
	return &SourceError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// EventSourceTable is the events table a draft reads of the API source c
// (structured mode), once a sync has given it rows: a sync over no batches
// publishes an empty table, so a table alone is not enough, as the draft
// needs rows to map. Without rows it is FailedPrecondition; a failed read
// of the tables is an error of its own.
//
//	table, err := EventSourceTable(ctx, db, source) // {ConnectorID: source.ID, Table: "events", SyncID: …}
func EventSourceTable(ctx context.Context, db Store, c *model.Connector) (model.OntologyGenerationTable, error) {
	tables, err := db.ListConnectorTables(ctx, c.WorkspaceID, c.ID)
	if err != nil {
		return model.OntologyGenerationTable{}, fmt.Errorf("list connector %s tables: %w", c.ID, err)
	}
	i := slices.IndexFunc(tables, func(t *model.ConnectorTable) bool { return t.TableName == "events" && t.RowCount > 0 })
	if i < 0 {
		return model.OntologyGenerationTable{}, refuse(codes.FailedPrecondition,
			"the API source %q has no pieces in its table yet: send some, and wait for its first sync (about a minute)", c.Name)
	}
	return model.OntologyGenerationTable{ConnectorID: c.ID, Table: tables[i].TableName, SyncID: tables[i].SyncID}, nil
}

// EventSourceSet is the id of the set a draft reads of the API source c
// (extraction mode), of the workspace's sets: its own set of pieces as
// Markdown documents (stream connector.EventsStream), once the source has a
// text field and a sync has made a document of a piece. A source's set
// appears with its first document, and a sync after its text field is
// cleared empties it. Either missing is FailedPrecondition; settings that
// don't read are an error of their own.
//
//	setID, err := EventSourceSet(source, sets) // the source's "<name> / Pieces" set
func EventSourceSet(c *model.Connector, sets []*model.FoundryDocumentSet) (string, error) {
	var stored struct {
		TextField string `json:"text_field"`
	}
	if err := json.Unmarshal(c.Config, &stored); err != nil {
		return "", fmt.Errorf("read API source %s settings: %w", c.ID, err)
	}
	if stored.TextField == "" {
		return "", refuse(codes.FailedPrecondition, "the API source %q has no text field: choose the field that holds each piece's text "+
			"on its page in Foundry, then wait for its next sync", c.Name)
	}
	i := slices.IndexFunc(sets, func(set *model.FoundryDocumentSet) bool {
		return set.Owner != nil && set.Owner.ConnectorID == c.ID && set.Owner.Stream == connector.EventsStream
	})
	if i < 0 || sets[i].Documents == 0 {
		return "", refuse(codes.FailedPrecondition,
			"the API source %q has no pieces as documents yet: send some, and wait for its next sync (about a minute)", c.Name)
	}
	return sets[i].ID, nil
}

// DraftSet is the set of sets with the id, as a draft reads one by its id: a
// set that isn't there is NotFound, and an API source's set of pieces
// InvalidArgument, since a draft reads it only through its source, in
// extraction mode, so it is read once and only with a mode.
//
//	set, err := DraftSet(sets, "set_contracts")
func DraftSet(sets []*model.FoundryDocumentSet, id string) (*model.FoundryDocumentSet, error) {
	i := slices.IndexFunc(sets, func(set *model.FoundryDocumentSet) bool { return set.ID == id })
	switch {
	case i < 0:
		return nil, refuse(codes.NotFound, "document set %s not found", id)
	case sets[i].Owner != nil && model.TakesPieces(sets[i].Owner.ConnectorKind):
		return nil, refuse(codes.InvalidArgument,
			"document set %s holds the API source %s's pieces: choose that source in event_sources with mode extraction", id, sets[i].Owner.ConnectorID)
	}
	return sets[i], nil
}

// ReadSets are the ids of the sets, of the workspace's sets in their order,
// that wanted names: a set deleted since is left out, and each is named
// once. More than MaxDocumentSets is InvalidArgument.
//
//	ReadSets(sets /* a, b, c */, []string{"c", "a", "gone"}) // ["a", "c"]
func ReadSets(sets []*model.FoundryDocumentSet, wanted []string) ([]string, error) {
	var out []string
	for _, set := range sets {
		if slices.Contains(wanted, set.ID) {
			out = append(out, set.ID)
		}
	}
	if len(out) > MaxDocumentSets {
		return nil, refuse(codes.InvalidArgument, "a generation reads at most %d document sets; choose fewer", MaxDocumentSets)
	}
	return out, nil
}
