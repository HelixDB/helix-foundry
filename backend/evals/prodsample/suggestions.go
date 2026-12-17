package prodsample

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"slices"

	"github.com/helixdb/helix-foundry/backend/automation/suggest"
	"github.com/helixdb/helix-foundry/backend/evals/suggestions"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Suggestions samples the suggestions eval: each live ontology's current
// version, read as the agent worker's suggester reads it (its schema and
// questions, the goal, title and connections of the generation that drafted
// it, and the sets it reads), through the same store calls. Its grade is by
// rule, so every case has gold (none absent): no person labels it. Versions
// whose types, links and questions read the same (every sample company's,
// whose stored drafts differ only in ids) count once.
//
// What the worker adds from the version's setup (heal findings, connections
// and sets it doesn't read) isn't read: each case is tagged no-setup.
func Suggestions(ctx context.Context, db *sql.DB, o Options) (Set, error) {
	if err := o.Check(); err != nil {
		return Set{}, err
	}
	ext, args := externalOrKey("o.created_by_user_id", "o.workspace_id", o.ExcludeDomains)
	q := `SELECT o.id, o.workspace_id, o.current_version_id, v.format, v.definition
		FROM foundry_ontologies o JOIN foundry_ontology_versions v ON v.id = o.current_version_id
		WHERE o.deleted_at IS NULL AND v.created_at >= ? AND ` + ext + `
		ORDER BY o.current_version_id`
	type row struct{ ontology, ws, version string }
	var read []row
	skipped := map[string]int{}
	err := readOnly(ctx, db, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, q, append([]any{o.Since}, args...)...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		seen := map[[32]byte]bool{}
		for rows.Next() {
			var r row
			var format string
			var def []byte
			if err := rows.Scan(&r.ontology, &r.ws, &r.version, &format, &def); err != nil {
				return err
			}
			v := suggest.VersionOf(model.OntologyFormat(format), def)
			// A version that can't be a case is left out before the pick, so
			// it takes no workspace's or the limit's place.
			switch {
			case len(v.Types) == 0:
				skipped["no_types"]++
				continue
			case caseInput(suggest.Input{Ontology: "-", Version: v}).Check() != nil:
				// A Definition v1 may name two links alike, which the eval's
				// agent-bundle input can't hold.
				skipped["unreadable"]++
				continue
			}
			h := sha256.Sum256(mustJSON(v))
			if seen[h] {
				skipped["same_version"]++
				continue
			}
			seen[h] = true
			read = append(read, r)
		}
		return rows.Err()
	})
	if err != nil {
		return Set{}, err
	}
	cs := make([]candidate, 0, len(read))
	for _, r := range read {
		cs = append(cs, candidate{id: r.version, workspace: r.ws, make: func(s *Set) error {
			var in suggest.Input
			var sample bool
			err := readOnly(ctx, db, func(tx *sql.Tx) error {
				var err error
				in, sample, err = suggestInput(ctx, foundrystore.InTx(tx, nil), r.ws, r.ontology, r.version)
				return err
			})
			switch {
			case errors.Is(err, foundrystore.ErrNotFound):
				s.skip("gone")
				return nil
			case err != nil:
				return err
			}
			c := caseInput(in)
			tags := []string{"prod", "gold:none-needed", "no-setup"}
			if sample {
				tags = append(tags, "sample")
			}
			if err := c.Check(); err != nil {
				s.skip("unreadable")
				return nil
			}
			s.Cases = append(s.Cases, Case{ID: caseID("suggestions", r.version), Prompt: c.Ontology,
				Tags: tags, Input: mustJSON(c), Gold: mustJSON(suggestions.Gold{})})
			return nil
		}})
	}
	return collect("suggestions", cs, o, skipped)
}

// caseInput is a suggester input as the suggestions eval's input.
func caseInput(in suggest.Input) suggestions.In {
	c := suggestions.In{Ontology: in.Ontology, Title: in.Title, Goal: in.Goal,
		Questions: in.Version.Questions, Sets: in.Sets, Agents: suggestions.AgentsOn}
	for _, t := range in.Version.Types {
		c.Types = append(c.Types, suggestions.Type{Name: t.Name, Description: t.Description})
	}
	for _, l := range in.Version.Links {
		c.Links = append(c.Links, suggestions.Link{Name: l.Name, From: l.From, To: l.To, Description: l.Description})
	}
	for _, cn := range in.Connectors {
		c.Connectors = append(c.Connectors, suggestions.Connector{Name: cn.Name, Kind: cn.Kind})
	}
	return c
}

// suggestInput is the worker's suggester input for a version, read through
// the same store calls (workers/foundry-agent-worker/suggestions.go), and
// whether the ontology is the sample company's.
func suggestInput(ctx context.Context, db foundrystore.Store, ws, ontologyID, versionID string) (suggest.Input, bool, error) {
	o, err := db.GetFoundryOntology(ctx, ws, ontologyID)
	if err != nil {
		return suggest.Input{}, false, err
	}
	v, err := db.GetOntologyVersion(ctx, ontologyID, versionID)
	if err != nil {
		return suggest.Input{}, false, err
	}
	in := suggest.Input{Ontology: o.Name, Version: suggest.VersionOf(v.Format, v.Definition)}
	var connectorIDs []string
	if v.GenerationID != nil {
		g, err := db.GetOntologyGeneration(ctx, ontologyID, *v.GenerationID)
		switch {
		case errors.Is(err, foundrystore.ErrNotFound):
		case err != nil:
			return suggest.Input{}, false, err
		default:
			if g.Goal != nil {
				in.Goal = *g.Goal
			}
			if g.Title != nil {
				in.Title = *g.Title
			}
			for _, t := range g.Input.Tables {
				if !slices.Contains(connectorIDs, t.ConnectorID) {
					connectorIDs = append(connectorIDs, t.ConnectorID)
				}
			}
		}
	}
	if len(connectorIDs) > 0 {
		connectors, err := db.ListConnectors(ctx, ws)
		if err != nil {
			return suggest.Input{}, false, err
		}
		for _, c := range connectors {
			if slices.Contains(connectorIDs, c.ID) {
				in.Connectors = append(in.Connectors, suggest.Connector{Name: c.Name, Kind: c.Kind})
			}
		}
	}
	scope, err := db.GetOntologyVersionScope(ctx, ontologyID, versionID)
	if err != nil {
		return suggest.Input{}, false, err
	}
	if len(scope) > 0 {
		sets, err := db.ListFoundryDocumentSets(ctx, ws)
		if err != nil {
			return suggest.Input{}, false, err
		}
		for _, set := range sets {
			if slices.Contains(scope, set.ID) {
				in.Sets = append(in.Sets, set.DisplayName())
			}
		}
	}
	return in, o.Name == SampleOntologyName, nil
}
