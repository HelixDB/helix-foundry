package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// ErrOntologyNotFound means a subgraph grant or an ontology limit names an
// ontology that is not live in the workspace. It is not ErrNotFound, which a grants save reads as
// a connector or document set that isn't the workspace's.
var ErrOntologyNotFound = errors.New("store: ontology not found")

// ListFoundryAccessSubgraphGrants returns the workspace's subgraph grants as
// stored, of principals when it names any (all of them otherwise), oldest
// first. Nothing is expanded here: what a row gives is read from the
// version of its ontology's current load.
func (s *mysqlDB) ListFoundryAccessSubgraphGrants(ctx context.Context, workspaceID string,
	principals []access.Principal) ([]model.FoundryAccessSubgraphGrant, error) {
	query := `SELECT id, principal_kind, principal_id, ontology_id, subgraph, created_by_user_id, created_at
FROM foundry_access_subgraph_grants WHERE workspace_id=?`
	args := []any{workspaceID}
	if len(principals) > 0 {
		query += ` AND (principal_kind, principal_id) IN (` + strings.TrimSuffix(strings.Repeat("(?, ?), ", len(principals)), ", ") + `)`
		for _, p := range principals {
			args = append(args, p.Kind.String(), p.ID)
		}
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.FoundryAccessSubgraphGrant
	for rows.Next() {
		g := model.FoundryAccessSubgraphGrant{WorkspaceID: workspaceID}
		var kind string
		var by sql.NullString
		if err := rows.Scan(&g.ID, &kind, &g.Principal.ID, &g.Ref.OntologyID, &g.Ref.Subgraph, &by, &g.CreatedAt); err != nil {
			return nil, err
		}
		if g.Principal.Kind, err = access.ParsePrincipalKind(kind); err != nil {
			return nil, err
		}
		if by.Valid {
			g.CreatedByUserID = &by.String
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// SetFoundryAccessSubgraphGrants replaces principal's subgraph grants in the
// workspace with refs, a ref named twice stored once. Every ontology refs
// name must be the workspace's and not deleted, checked under its row's lock
// (ErrOntologyNotFound otherwise, writing nothing); whether its current load's version has the subgraph is not
// checked here, since a row that names none expands to nothing. Grants kept
// keep their id and creation. Giving a member or a team any restricts that
// member or the team's members in the same transaction, as source grants do,
// and taking them away leaves them restricted. The call's audit event is
// staged in the same transaction (a second stage of it, after
// SetFoundryAccessGrants in one transaction, writes the same row).
//
// It is apart from SetFoundryAccessGrants, whose signature a host calls.
// An invalid subgraph name (model.ValidSubgraphName) is a caller's mistake
// and refused before anything is read.
func (s *mysqlDB) SetFoundryAccessSubgraphGrants(ctx context.Context, workspaceID string, principal access.Principal,
	refs []model.SubgraphRef, byUserID *string) error {
	for _, r := range refs {
		if r.OntologyID == "" || !model.ValidSubgraphName(r.Subgraph) {
			return fmt.Errorf("store: a subgraph grant of ontology %q names %q, which is no subgraph name", r.OntologyID, r.Subgraph)
		}
	}
	refs = slices.Compact(slices.SortedFunc(slices.Values(refs), compareSubgraphRefs))
	return s.inTx(ctx, func(tx *mysqlDB) error {
		if err := tx.workspaces.Lock(ctx, tx.db, workspaceID); err != nil {
			return err
		}
		// Staged first: every statement below commits or rolls back with it.
		if err := tx.stageAudit(ctx, audit.Ref{}); err != nil {
			return err
		}
		ontologies := make([]string, 0, len(refs))
		for _, r := range refs {
			ontologies = append(ontologies, r.OntologyID)
		}
		if ontologies = slices.Compact(ontologies); len(ontologies) > 0 {
			// Not deleted, rather than live_key, which a deleted ontology
			// keeps while its loads drain; and locked, after the workspace
			// as every write that takes both does, so a delete either
			// commits first (its deleted_at read here) or waits for this
			// save, then deletes what it wrote: no grant outlives its
			// ontology.
			rows, err := tx.db.QueryContext(ctx, `SELECT id FROM foundry_ontologies WHERE workspace_id=? AND deleted_at IS NULL AND id IN (`+
				idPlaceholders(len(ontologies))+`) FOR SHARE`, append([]any{workspaceID}, toAnySlice(ontologies)...)...)
			if err != nil {
				return err
			}
			live, err := scanStrings(rows)
			if err != nil {
				return err
			}
			if len(live) != len(ontologies) {
				return ErrOntologyNotFound
			}
		}
		held, err := tx.ListFoundryAccessSubgraphGrants(ctx, workspaceID, []access.Principal{principal})
		if err != nil {
			return err
		}
		var dropped []string
		kept := make(map[model.SubgraphRef]bool, len(held))
		for _, g := range held {
			if _, found := slices.BinarySearchFunc(refs, g.Ref, compareSubgraphRefs); found {
				kept[g.Ref] = true
			} else {
				dropped = append(dropped, g.ID)
			}
		}
		if len(dropped) > 0 {
			if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_access_subgraph_grants WHERE id IN (`+idPlaceholders(len(dropped))+`)`,
				toAnySlice(dropped)...); err != nil {
				return err
			}
		}
		if len(refs) == 0 {
			return nil
		}
		// Only the new ones, and not INSERT IGNORE, which would skip a row the
		// table's checks refuse (a principal of no kind or id) without a word:
		// the workspace's lock keeps another save from adding one meanwhile.
		var rows []string
		var args []any
		for _, r := range refs {
			if kept[r] {
				continue
			}
			rows = append(rows, "(?, ?, ?, ?, ?, ?, ?)")
			args = append(args, id.New(), workspaceID, principal.Kind.String(), principal.ID, r.OntologyID, r.Subgraph, byUserID)
		}
		if len(rows) > 0 {
			if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_access_subgraph_grants
 (id, workspace_id, principal_kind, principal_id, ontology_id, subgraph, created_by_user_id)
VALUES `+strings.Join(rows, ", "), args...); err != nil {
				return err
			}
		}
		switch principal.Kind {
		case access.PrincipalUser:
			return tx.SetFoundryMemberRestricted(ctx, workspaceID, principal.ID, true, byUserID)
		case access.PrincipalTeam:
			return tx.restrictFoundryTeamMembers(ctx, workspaceID, principal.ID, byUserID)
		}
		return nil
	})
}

// compareSubgraphRefs orders refs by ontology, then subgraph.
func compareSubgraphRefs(a, b model.SubgraphRef) int {
	return cmp.Or(cmp.Compare(a.OntologyID, b.OntologyID), cmp.Compare(a.Subgraph, b.Subgraph))
}

// ListFoundryCurrentLoadVersions returns, by ontology, the version of the
// servable current load of each of ontologyIDs that is live in the
// workspace; one with no such load (or not live, or another workspace's) is
// left out, and naming none reads nothing. It is the one read a subgraph
// grant's expansion makes of every ontology it names on each request, so it
// reads no load's inputs (ListFoundryCurrentLoadInputs does). A load moved in
// place keeps its version_id current.
func (s *mysqlDB) ListFoundryCurrentLoadVersions(ctx context.Context, workspaceID string, ontologyIDs []string) (map[string]string, error) {
	out := map[string]string{}
	if len(ontologyIDs) == 0 {
		return out, nil
	}
	ids := slices.Compact(slices.Sorted(slices.Values(ontologyIDs)))
	rows, err := s.db.QueryContext(ctx, `SELECT o.id, l.version_id FROM foundry_ontologies o
JOIN foundry_loads l ON l.id = o.current_load_id
WHERE o.workspace_id=? AND o.deleted_at IS NULL AND l.status IN ('ready', 'partial') AND o.id IN (`+idPlaceholders(len(ids))+`)`,
		append([]any{workspaceID}, toAnySlice(ids)...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ontologyID, versionID string
		if err := rows.Scan(&ontologyID, &versionID); err != nil {
			return nil, err
		}
		out[ontologyID] = versionID
	}
	return out, rows.Err()
}

// ListFoundryOntologySplits returns, by ontology, what Settings › Access
// says of the subgraphs of each of ontologyIDs that is live in the workspace
// with a servable current load (one without is left out, and naming none
// reads nothing): whether that load's version declares subgraphs, and the
// current version's number when it declares them and the load isn't at it.
// It reads no version's definition, so the page reads a split version's
// files (sourceaccess.VersionClaims) only for an ontology that has one.
func (s *mysqlDB) ListFoundryOntologySplits(ctx context.Context, workspaceID string, ontologyIDs []string) (map[string]model.FoundryOntologySplits, error) {
	out := map[string]model.FoundryOntologySplits{}
	if len(ontologyIDs) == 0 {
		return out, nil
	}
	ids := slices.Compact(slices.Sorted(slices.Values(ontologyIDs)))
	rows, err := s.db.QueryContext(ctx, `SELECT o.id, COALESCE(JSON_LENGTH(lv.subgraphs), 0) > 0,
  COALESCE(cv.id <> l.version_id AND COALESCE(JSON_LENGTH(cv.subgraphs), 0) > 0, FALSE), COALESCE(cv.version, 0)
FROM foundry_ontologies o
JOIN foundry_loads l ON l.id = o.current_load_id
JOIN foundry_ontology_versions lv ON lv.id = l.version_id
LEFT JOIN foundry_ontology_versions cv ON cv.id = o.current_version_id
WHERE o.workspace_id=? AND o.deleted_at IS NULL AND l.status IN ('ready', 'partial') AND o.id IN (`+idPlaceholders(len(ids))+`)`,
		append([]any{workspaceID}, toAnySlice(ids)...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ontologyID string
		var split model.FoundryOntologySplits
		var ahead bool
		var version int
		if err := rows.Scan(&ontologyID, &split.LoadSplit, &ahead, &version); err != nil {
			return nil, err
		}
		if ahead {
			split.SplitVersion = version
		}
		out[ontologyID] = split
	}
	return out, rows.Err()
}

// holdsFoundryGrant reports whether a principal that principals picks holds
// any grant in the workspace: a source grant or a subgraph grant. principals
// is a condition over principal_kind and principal_id, with args its
// parameters; it is read once per grant table. Every check of "holds any
// grant" (lifting a restriction, a team's members, a directory team's) goes
// through it, so a principal holding only subgraph grants holds.
func (s *mysqlDB) holdsFoundryGrant(ctx context.Context, workspaceID, principals string, args ...any) (bool, error) {
	bound := make([]any, 0, 2*(len(args)+1))
	for range 2 {
		bound = append(append(bound, workspaceID), args...)
	}
	var holds bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM foundry_access_grants WHERE workspace_id=? AND (`+principals+`))
 OR EXISTS (SELECT 1 FROM foundry_access_subgraph_grants WHERE workspace_id=? AND (`+principals+`))`, bound...).Scan(&holds)
	return holds, err
}
