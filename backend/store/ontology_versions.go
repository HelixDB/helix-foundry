package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

const ontologyVersionColumns = `id, workspace_id, ontology_id, version, format, definition, source, generation_id, document_set_ids,
       subgraphs, created_by_user_id, created_at`

// CreateOntologyVersion stores v as its ontology's next version and sets
// v.Version. ErrPlanLive means a plan of the ontology is running or holding,
// whose steps alone write its versions meanwhile; ErrNotFound that the
// ontology is gone.
func (s *mysqlDB) CreateOntologyVersion(ctx context.Context, v *model.OntologyVersion) (err error) {
	if s.root == nil {
		return fmt.Errorf("ontology version insert requires a root database connection")
	}
	tx, err := s.root.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin ontology version insert: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	// Under the ontology's lock, as every writer of its versions, a running
	// or holding plan keeps a person's version out (ErrPlanLive).
	var live string
	if err = tx.QueryRowContext(ctx, `SELECT id FROM foundry_ontologies WHERE id=? AND workspace_id=? AND deleted_at IS NULL FOR UPDATE`,
		v.OntologyID, v.WorkspaceID).Scan(&live); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrNotFound
		}
		return err
	}
	running, err := (&mysqlDB{db: tx}).ontologyPlanRunning(ctx, v.OntologyID)
	if err != nil {
		return err
	}
	if running {
		err = ErrPlanLive
		return err
	}
	if err = insertOntologyVersion(ctx, tx, v); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit ontology version: %w", err)
	}
	return nil
}

// insertOntologyVersion numbers v after its ontology's highest version and
// inserts it with its scope. The row lock on that version serializes two
// writers. Every new version has a scope, which keeps only live sets of the
// workspace, in the order given and once each: a set deleted since it was
// picked holds nothing, and an id a revision's routes made up names none.
// v.DocumentSetIDs is set to what is stored. A version of no known format,
// or without a scope, is ErrInvalidOutcome: it is refused whenever it is sent.
//
// It is the only writer of a version's row, so it also stores the subgraphs
// an agent draft's ontology.toml declares (model.OntologySubgraphs; NULL
// for none, for a file that does not read and for a Definition v1), however
// the version was made, with the digest and sources its draft view reports
// for each (model.MergeDraftSubgraphs; none for a hand-written version),
// and sets v.Subgraphs to them.
func insertOntologyVersion(ctx context.Context, tx *sql.Tx, v *model.OntologyVersion) error {
	if v.Format != model.OntologyFormatFoundryV1 && v.Format != model.OntologyFormatAgentBundle {
		return invalidOutcome("ontology version %s has format %q", v.ID, v.Format)
	}
	if v.DocumentSetIDs == nil {
		return invalidOutcome("ontology version %s has no document scope", v.ID)
	}
	var live string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM foundry_ontologies WHERE id=? AND workspace_id=? AND deleted_at IS NULL FOR UPDATE`, v.OntologyID, v.WorkspaceID).Scan(&live); err != nil {
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		return err
	}
	scope := []string{}
	if picked := *v.DocumentSetIDs; len(picked) > 0 {
		rows, err := tx.QueryContext(ctx, `SELECT s.id FROM foundry_document_sets s
WHERE s.workspace_id=? AND s.live_key=1 AND s.id IN (`+idPlaceholders(len(picked))+`) AND`+foundrySetOwnerLive,
			append([]any{v.WorkspaceID}, toAnySlice(picked)...)...)
		if err != nil {
			return fmt.Errorf("read ontology version scope: %w", err)
		}
		live := map[string]bool{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			live[id] = true
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range picked {
			if live[id] && !slices.Contains(scope, id) {
				scope = append(scope, id)
			}
		}
	}
	stored, err := json.Marshal(scope)
	if err != nil {
		return err
	}
	var subgraphs []model.OntologyVersionSubgraph
	var declared sql.NullString
	if v.Format == model.OntologyFormatAgentBundle {
		var def struct {
			OntologyTOML string          `json:"ontology_toml"`
			Draft        json.RawMessage `json:"draft"`
		}
		// A definition that is not JSON fails the insert below; a file that
		// does not read is the ontology agent's to refuse, and declares none here.
		if json.Unmarshal(v.Definition, &def) == nil {
			subgraphs, _ = model.OntologySubgraphs(def.OntologyTOML)
			subgraphs = model.MergeDraftSubgraphs(subgraphs, def.Draft)
		}
	}
	if subgraphs != nil {
		raw, err := json.Marshal(subgraphs)
		if err != nil {
			return err
		}
		declared = sql.NullString{String: string(raw), Valid: true}
	}
	var next int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) + 1 FROM foundry_ontology_versions
WHERE ontology_id=? FOR UPDATE`, v.OntologyID).Scan(&next); err != nil {
		return fmt.Errorf("next ontology version: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO foundry_ontology_versions (id, workspace_id, ontology_id, version, format, definition, source, generation_id,
  document_set_ids, subgraphs, created_by_user_id)
VALUES (?, ?, ?, ?, ?, CAST(? AS JSON), ?, ?, CAST(? AS JSON), CAST(? AS JSON), ?)`,
		v.ID, v.WorkspaceID, v.OntologyID, next, string(v.Format), string(v.Definition), string(v.Source), v.GenerationID,
		string(stored), declared, v.CreatedByUserID); err != nil {
		if isDuplicateKey(err) {
			return ErrConflict
		}
		return fmt.Errorf("insert ontology version: %w", err)
	}
	v.Version, v.DocumentSetIDs, v.Subgraphs = next, &scope, subgraphs
	return nil
}

// GetOntologyVersionSubgraphs returns the subgraphs a version of the
// ontology declares, in name order, reading nothing else of it; nil for a
// version that declares none. ErrNotFound means the ontology has no such
// version.
func (s *mysqlDB) GetOntologyVersionSubgraphs(ctx context.Context, ontologyID, versionID string) ([]model.OntologyVersionSubgraph, error) {
	var raw sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT subgraphs FROM foundry_ontology_versions WHERE id=? AND ontology_id=?`,
		versionID, ontologyID).Scan(&raw); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	subgraphs, err := decodeOntologySubgraphs(raw)
	if err != nil {
		return nil, fmt.Errorf("ontology version %s: %w", versionID, err)
	}
	return subgraphs, nil
}

// GetOntologyVersionScope returns the document sets a version of the
// ontology reads: its stored scope, or for a legacy version (NULL) the
// ontology's live sets, oldest first, which is what the
// workspace-foundry-documents step stores for it. ErrNotFound means the
// ontology has no such version.
func (s *mysqlDB) GetOntologyVersionScope(ctx context.Context, ontologyID, versionID string) ([]string, error) {
	sources, err := s.GetOntologyVersionSources(ctx, ontologyID, versionID)
	if err != nil {
		return nil, err
	}
	return sources.DocumentSetIDs, nil
}

// GetOntologyVersionSources returns the generation that drafted a version
// of the ontology and the document sets it reads (as
// GetOntologyVersionScope), never reading its definition. ErrNotFound
// means the ontology has no such version.
func (s *mysqlDB) GetOntologyVersionSources(ctx context.Context, ontologyID, versionID string) (*model.OntologyVersionSources, error) {
	versions, err := s.ListOntologyVersionSources(ctx, []string{versionID})
	if err != nil {
		return nil, err
	}
	v, ok := versions[versionID]
	if !ok || v.OntologyID != ontologyID {
		return nil, ErrNotFound
	}
	return v, nil
}

// ListOntologyVersionSources returns, by id, the sources of those of the
// versions that exist, never reading their definitions; naming none reads
// nothing. It is one read, and one more of the live sets of the ontologies
// of legacy versions (GetOntologyVersionScope) when any is one.
func (s *mysqlDB) ListOntologyVersionSources(ctx context.Context, versionIDs []string) (map[string]*model.OntologyVersionSources, error) {
	if len(versionIDs) == 0 {
		return map[string]*model.OntologyVersionSources{}, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, ontology_id, generation_id, document_set_ids, subgraphs FROM foundry_ontology_versions
WHERE id IN (`+idPlaceholders(len(versionIDs))+`)`, toAnySlice(versionIDs)...)
	if err != nil {
		return nil, err
	}
	legacy := map[string][]*model.OntologyVersionSources{}
	out, err := mapRows(rows, func(row rowScanner) (string, *model.OntologyVersionSources, error) {
		var versionID string
		var generation, scope, subgraphs sql.NullString
		v := &model.OntologyVersionSources{}
		if err := row.Scan(&versionID, &v.OntologyID, &generation, &scope, &subgraphs); err != nil {
			return "", nil, err
		}
		if generation.Valid {
			v.GenerationID = &generation.String
		}
		stored, err := decodeDocumentSetIDs(scope)
		if err != nil {
			return "", nil, fmt.Errorf("ontology version %s: %w", versionID, err)
		}
		if stored != nil {
			v.DocumentSetIDs = *stored
		} else {
			v.DocumentSetIDs = []string{}
			legacy[v.OntologyID] = append(legacy[v.OntologyID], v)
		}
		if v.Subgraphs, err = decodeOntologySubgraphs(subgraphs); err != nil {
			return "", nil, fmt.Errorf("ontology version %s: %w", versionID, err)
		}
		return versionID, v, nil
	})
	if err != nil || len(legacy) == 0 {
		return out, err
	}
	sets, err := s.db.QueryContext(ctx, `SELECT ontology_id, id FROM foundry_document_sets
WHERE ontology_id IN (`+idPlaceholders(len(legacy))+`) AND live_key=1 ORDER BY created_at, id`,
		toAnySlice(slices.Collect(maps.Keys(legacy)))...)
	if err != nil {
		return nil, err
	}
	defer sets.Close()
	for sets.Next() {
		var ontologyID, setID string
		if err := sets.Scan(&ontologyID, &setID); err != nil {
			return nil, err
		}
		for _, v := range legacy[ontologyID] {
			v.DocumentSetIDs = append(v.DocumentSetIDs, setID)
		}
	}
	return out, sets.Err()
}

// GetOntologyVersionMappings returns an agent draft's mappings.toml without
// reading the rest of its definition, which runs to megabytes; "" for a
// Definition v1. ErrNotFound means the ontology has no such version.
func (s *mysqlDB) GetOntologyVersionMappings(ctx context.Context, ontologyID, versionID string) (string, error) {
	var format string
	var raw sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT format, JSON_EXTRACT(definition, '$.mappings_toml') FROM foundry_ontology_versions
WHERE id=? AND ontology_id=?`, versionID, ontologyID).Scan(&format, &raw); err != nil {
		if err == sql.ErrNoRows {
			return "", ErrNotFound
		}
		return "", err
	}
	var mappings string
	if model.OntologyFormat(format) != model.OntologyFormatAgentBundle || !raw.Valid {
		return "", nil
	}
	if err := json.Unmarshal([]byte(raw.String), &mappings); err != nil {
		return "", fmt.Errorf("ontology version %s mappings: %w", versionID, err)
	}
	return mappings, nil
}

// decodeDocumentSetIDs reads a version's stored scope: nil for NULL (a
// legacy version), else its ids.
func decodeDocumentSetIDs(raw sql.NullString) (*[]string, error) {
	if !raw.Valid {
		return nil, nil
	}
	ids := []string{}
	if err := json.Unmarshal([]byte(raw.String), &ids); err != nil {
		return nil, fmt.Errorf("decode document_set_ids: %w", err)
	}
	return &ids, nil
}

// decodeOntologySubgraphs reads a version's stored subgraphs: nil for NULL
// (it declares none).
func decodeOntologySubgraphs(raw sql.NullString) ([]model.OntologyVersionSubgraph, error) {
	if !raw.Valid {
		return nil, nil
	}
	var subgraphs []model.OntologyVersionSubgraph
	if err := json.Unmarshal([]byte(raw.String), &subgraphs); err != nil {
		return nil, fmt.Errorf("decode subgraphs: %w", err)
	}
	return subgraphs, nil
}

// GetOntologyVersion returns one of an ontology's versions.
func (s *mysqlDB) GetOntologyVersion(ctx context.Context, ontologyID, id string) (*model.OntologyVersion, error) {
	return scanOntologyVersion(s.db.QueryRowContext(ctx, "SELECT "+ontologyVersionColumns+`
FROM foundry_ontology_versions WHERE id=? AND ontology_id=?`, id, ontologyID))
}

// GetCurrentOntologyVersion returns the version the ontology points at;
// ErrNotFound when none.
func (s *mysqlDB) GetCurrentOntologyVersion(ctx context.Context, ontologyID string) (*model.OntologyVersion, error) {
	return scanOntologyVersion(s.db.QueryRowContext(ctx, `
SELECT v.id, v.workspace_id, v.ontology_id, v.version, v.format, v.definition, v.source, v.generation_id, v.document_set_ids,
       v.subgraphs, v.created_by_user_id, v.created_at
FROM foundry_ontologies o JOIN foundry_ontology_versions v ON v.id = o.current_version_id AND v.ontology_id = o.id
WHERE o.id=?`, ontologyID))
}

// ListOntologyVersions returns an ontology's versions, newest first, without
// their definitions: an agent draft can run to megabytes.
func (s *mysqlDB) ListOntologyVersions(ctx context.Context, ontologyID string, limit int) ([]*model.OntologyVersion, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, workspace_id, ontology_id, version, format, NULL, source, generation_id, document_set_ids, subgraphs, created_by_user_id,
       created_at
FROM foundry_ontology_versions WHERE ontology_id=? ORDER BY version DESC LIMIT ?`, ontologyID, limit)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanOntologyVersion)
}

// NewestFinishedOntologyVersion is the id of an ontology's newest finished
// version, the one a subgraph plan is made over; "" when it has none. A
// draft that stopped early (its definition's status isn't done) is no
// finished version: no step can build on it, so a plan starts from the
// finished one before it. A hand-written version is finished as it is.
func (s *mysqlDB) NewestFinishedOntologyVersion(ctx context.Context, ontologyID string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM foundry_ontology_versions
WHERE ontology_id=? AND (format<>? OR JSON_UNQUOTE(JSON_EXTRACT(definition, '$.status'))='done') ORDER BY version DESC LIMIT 1`,
		ontologyID, string(model.OntologyFormatAgentBundle)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// SetCurrentOntologyVersion points the workspace's live ontology at
// versionID if it still points at expected (nil: no version), and in the
// same transaction, under the ontology's lock, drops the review decisions
// that version doesn't take (pruneFoundryReviewDecisions). ErrConflict means
// another change won or the ontology is deleted.
//
// It then reads the ontology's current load at the version, in place, when
// the two differ only in subgraph membership, for by (the user who asked,
// nil for none): the returned move says so, or why the load was kept at its
// version, and is nil when there was nothing to move or to say
// (moveCurrentFoundryLoad). A version already current is made current again,
// which changes nothing but brings along a load that fell behind: one that
// was being written at another version when the version was made current.
// A call for an ontology no version of which declares subgraphs returns no
// move, and writes what it always wrote.
func (s *mysqlDB) SetCurrentOntologyVersion(ctx context.Context, workspaceID, ontologyID, versionID string, expected, by *string) (
	move *model.FoundryLoadMove, err error) {
	err = s.withTx(ctx, func(tx *mysqlDB) error {
		o, err := tx.lockLiveFoundryOntology(ctx, workspaceID, ontologyID)
		if err == ErrNotFound {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if !sameVersion(o.CurrentVersionID, expected) {
			return ErrConflict
		}
		if o.CurrentVersionID == nil || *o.CurrentVersionID != versionID {
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_ontologies SET current_version_id=? WHERE id=?`, versionID, ontologyID); err != nil {
				return err
			}
			if err := tx.pruneFoundryReviewDecisions(ctx, ontologyID, versionID); err != nil {
				return fmt.Errorf("prune review decisions: %w", err)
			}
		}
		move, err = tx.moveCurrentFoundryLoad(ctx, o, versionID, by)
		return err
	})
	if err != nil {
		// Nothing was committed: no move happened.
		return nil, err
	}
	return move, nil
}

func scanOntologyVersion(scanner rowScanner) (*model.OntologyVersion, error) {
	var v model.OntologyVersion
	var format, source string
	var definition, generationID, scope, subgraphs, createdBy sql.NullString
	if err := scanner.Scan(&v.ID, &v.WorkspaceID, &v.OntologyID, &v.Version, &format, &definition, &source, &generationID, &scope,
		&subgraphs, &createdBy, &v.CreatedAt); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var err error
	if v.DocumentSetIDs, err = decodeDocumentSetIDs(scope); err != nil {
		return nil, fmt.Errorf("ontology version %s: %w", v.ID, err)
	}
	if v.Subgraphs, err = decodeOntologySubgraphs(subgraphs); err != nil {
		return nil, fmt.Errorf("ontology version %s: %w", v.ID, err)
	}
	v.Format, v.Source = model.OntologyFormat(format), model.OntologySource(source)
	if definition.Valid {
		v.Definition = []byte(definition.String)
	}
	if generationID.Valid {
		v.GenerationID = &generationID.String
	}
	if createdBy.Valid {
		v.CreatedByUserID = &createdBy.String
	}
	return &v, nil
}
