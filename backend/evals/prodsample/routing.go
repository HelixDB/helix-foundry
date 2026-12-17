package prodsample

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/helixdb/helix-foundry/backend/evals/founderrouting"
)

// FounderRouting samples the founder-routing eval: the first message of each
// person's live Founder chat on the site (the eval's request is the site's;
// a Slack turn's prompt differs, and its text is deleted on a schedule), as
// the turn saw it (who sent it, by their role, and
// the page they were on, named as the turn named it). Its first request has
// no history, as the eval's has none, so only first messages are faithful.
// Every case is labelled by a person: which first moves are right is a
// judgement no row records, and production's own choice is never gold.
func FounderRouting(ctx context.Context, db *sql.DB, o Options) (Set, error) {
	if err := o.Check(); err != nil {
		return Set{}, err
	}
	ext, args := external("th.user_id", o.ExcludeDomains)
	q := `SELECT th.id, th.workspace_id, th.user_id, t.input, t.page_context,
			COALESCE(m.role, ''), r.user_id IS NOT NULL
		FROM foundry_agent_threads th
		JOIN foundry_agent_turns t ON t.thread_id = th.id AND t.kind = 'message' AND t.surface = 'site' AND NOT t.read_only
		LEFT JOIN workspace_members m ON m.workspace_id = th.workspace_id AND m.user_id = th.user_id AND m.deleted_at IS NULL
		LEFT JOIN foundry_restricted_members r ON r.workspace_id = th.workspace_id AND r.user_id = th.user_id
		WHERE th.kind = 'chat' AND th.deleted_at IS NULL AND th.created_at >= ? AND ` + ext + `
		AND t.created_at = (SELECT MIN(t2.created_at) FROM foundry_agent_turns t2
			WHERE t2.thread_id = th.id AND t2.kind = 'message')
		ORDER BY th.id, t.id`
	type row struct {
		id, ws, msg, role string
		page              []byte
		restricted        bool
	}
	var read []row
	skipped := map[string]int{}
	err := readOnly(ctx, db, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, q, append([]any{o.Since}, args...)...)
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for rows.Next() {
			var r row
			var user string
			if err := rows.Scan(&r.id, &r.ws, &user, &r.msg, &r.page, &r.role, &r.restricted); err != nil {
				_ = rows.Close()
				return err
			}
			if seen[r.id] || strings.TrimSpace(r.msg) == "" {
				skipped["blank_or_repeat"]++
				continue
			}
			seen[r.id] = true
			read = append(read, r)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return Set{}, err
	}
	var cs []candidate
	for _, r := range read {
		asker, ok := askerOf(r.role, r.restricted)
		if !ok {
			skipped["no_role"]++
			continue
		}
		cs = append(cs, candidate{id: r.id, workspace: r.ws, make: func(s *Set) error {
			page, tags, err := pageOf(ctx, db, r.page)
			if err != nil {
				return err
			}
			in := founderrouting.In{Message: r.msg, Asker: asker, Page: page}
			s.ToLabel = append(s.ToLabel, Row{ID: caseID("founder-routing", r.id), Prompt: r.msg,
				Tags: append([]string{"prod", string(asker)}, tags...), Input: mustJSON(in)})
			return nil
		}})
	}
	return collect("founder-routing", cs, o, skipped)
}

// askerOf is who a member is to the eval: their role, a restricted member
// being a grantee only while their role is member (an owner or admin reads
// the whole view, as access's callerOf has it); false for a person no
// longer a member.
func askerOf(role string, restricted bool) (founderrouting.Asker, bool) {
	switch founderrouting.Asker(role) {
	case founderrouting.Owner, founderrouting.Admin:
		return founderrouting.Asker(role), true
	case founderrouting.Member:
		if restricted {
			return founderrouting.Grantee, true
		}
		return founderrouting.Member, true
	}
	return "", false
}

// pageOf is a turn's page context as the eval's Page, named as the worker
// names it (read only for a picked case), and tags saying what the page was;
// nil for no page. A page whose ontology or dashboard is gone keeps its id
// without a name.
func pageOf(ctx context.Context, db *sql.DB, raw []byte) (*founderrouting.Page, []string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, []string{"no-page"}, nil
	}
	var pc struct {
		OntologyID    string `json:"ontology_id"`
		LoadID        string `json:"load_id"`
		DashboardID   string `json:"dashboard_id"`
		NewAutomation bool   `json:"new_automation"`
		TimeZone      string `json:"time_zone"`
		ReviewCardID  string `json:"review_card_id"`
	}
	if err := json.Unmarshal(raw, &pc); err != nil {
		return nil, nil, err
	}
	p := founderrouting.Page{OntologyID: pc.OntologyID, LoadID: pc.LoadID, DashboardID: pc.DashboardID,
		CreatingAutomation: pc.NewAutomation, TimeZone: pc.TimeZone}
	tags := []string{"page"}
	err := readOnly(ctx, db, func(tx *sql.Tx) error {
		if p.OntologyID != "" {
			var name string
			switch err := tx.QueryRowContext(ctx, `SELECT name FROM foundry_ontologies WHERE id = ? AND deleted_at IS NULL`, p.OntologyID).Scan(&name); {
			case errors.Is(err, sql.ErrNoRows):
				tags = append(tags, "ontology-gone")
			case err != nil:
				return err
			default:
				p.OntologyName = name
				if name == SampleOntologyName {
					tags = append(tags, "sample")
				}
			}
		}
		if p.DashboardID != "" {
			switch err := tx.QueryRowContext(ctx, `SELECT name FROM foundry_dashboards WHERE id = ?`, p.DashboardID).Scan(&p.DashboardName); {
			case errors.Is(err, sql.ErrNoRows):
				tags = append(tags, "dashboard-gone")
			case err != nil:
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if pc.ReviewCardID != "" {
		// The eval's page has no review card: the case is the message on its
		// ontology's page.
		tags = append(tags, "review-card-dropped")
	}
	if p == (founderrouting.Page{TimeZone: p.TimeZone}) {
		tags = []string{"no-page"}
	}
	return &p, tags, nil
}
