package api

import (
	"context"

	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// auditNameReader reads a resource's name, by its workspace, its
// ontology (where it belongs to one) and its id; foundrystore.ErrNotFound
// when there is none.
type auditNameReader func(ctx context.Context, db foundrystore.ReadStore, workspaceID, ontologyID, id string) (string, error)

// auditNameBefore reads, by resource type, a resource's name before a call
// changes it: what an event names a deleted resource by, or one whose
// response doesn't name it. Only these types' entries name readBefore.
var auditNameBefore = map[audit.ResourceType]auditNameReader{
	audit.ResourceTypeConnector: func(ctx context.Context, db foundrystore.ReadStore, workspaceID, _, id string) (string, error) {
		c, err := db.GetConnector(ctx, workspaceID, id)
		if err != nil {
			return "", err
		}
		return c.Name, nil
	},
	audit.ResourceTypeDocumentSet: func(ctx context.Context, db foundrystore.ReadStore, workspaceID, _, id string) (string, error) {
		set, err := db.GetFoundryDocumentSet(ctx, workspaceID, id)
		if err != nil {
			return "", err
		}
		return set.Name, nil
	},
	audit.ResourceTypeWorkflow: func(ctx context.Context, db foundrystore.ReadStore, workspaceID, ontologyID, id string) (string, error) {
		w, err := db.GetFoundryWorkflow(ctx, ontologyID, id)
		switch {
		case err != nil:
			return "", err
		case w.WorkspaceID != workspaceID:
			return "", foundrystore.ErrNotFound
		}
		return w.Name, nil
	},
	audit.ResourceTypeDashboard: func(ctx context.Context, db foundrystore.ReadStore, workspaceID, _, id string) (string, error) {
		d, err := db.GetFoundryDashboard(ctx, workspaceID, id)
		if err != nil {
			return "", err
		}
		return d.Name, nil
	},
	audit.ResourceTypeAutomation: func(ctx context.Context, db foundrystore.ReadStore, workspaceID, _, id string) (string, error) {
		a, err := db.GetFoundryAutomation(ctx, workspaceID, id)
		if err != nil {
			return "", err
		}
		return a.Name, nil
	},
	audit.ResourceTypeTeam: func(ctx context.Context, db foundrystore.ReadStore, workspaceID, _, id string) (string, error) {
		// A workspace has few teams, and no read of one by its id.
		teams, err := db.ListFoundryTeams(ctx, workspaceID)
		if err != nil {
			return "", err
		}
		for _, t := range teams {
			if t.ID == id {
				return t.Name, nil
			}
		}
		return "", foundrystore.ErrNotFound
	},
}

// auditNameOf is the name ev's resource has before the call: "" when it
// can't be read (gone already, or the read failed), which the call never
// waits on and name_misses_total counts.
func (s *Service) auditNameOf(ctx context.Context, ev audit.Event) string {
	read := auditNameBefore[ev.Resource.Type]
	if read == nil || ev.WorkspaceID == "" || ev.Resource.ID == "" {
		auditNameMisses.WithLabelValues(ev.Resource.Type.Key()).Inc()
		return ""
	}
	name, err := read(ctx, s.deps.DB, ev.WorkspaceID, ev.OntologyID, ev.Resource.ID)
	if err != nil {
		auditNameMisses.WithLabelValues(ev.Resource.Type.Key()).Inc()
		return ""
	}
	return name
}
