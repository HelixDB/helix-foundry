package foundryaskworker

import (
	"slices"
	"testing"

	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// A restricted member (a user, not a key) whose only grant is its team's
// grant of billing asks through what billing gives at the current load:
// the worker reads the member's teams at the attempt, so the visibility is
// billing's table alone and its pick of billing is asked as its own, while
// a pick of core, which no grant of the member or its team gives, routes
// from core instead of being asked as held. Leaving the team, the member
// holds nothing of the load and the question fails as no longer granted.
func TestASubgraphMemberAsksThroughItsTeam(t *testing.T) {
	member := access.Principal{Kind: access.PrincipalUser, ID: "user-7"}
	team := access.Principal{Kind: access.PrincipalTeam, ID: "team-billing"}
	setup := func(t *testing.T) (*harness, *model.FoundryQuestion) {
		t.Helper()
		h, q := billingGrantee(t)
		h.task.runner.cfg.Foundry.Ontology.SplitSubgraphs = true
		q.Grantee = &member
		h.store.teams = map[string][]string{member.ID: {team.ID}}
		for i := range h.store.subgraphGrants {
			h.store.subgraphGrants[i].Principal = team
		}
		return h, q
	}
	for _, tc := range []struct {
		name  string
		pick  string
		scope string
	}{
		{name: "its team's subgraph", pick: "billing", scope: `{"only":["billing"]}`},
		{name: "a subgraph no grant of its gives", pick: "core", scope: `{"route":{"start":["core"]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, q := setup(t)
			q.Scope = pick(t, tc.pick)
			if settled := h.run(t, q); len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
				t.Fatalf("settled %+v", settled)
			}
			req := askedWithin(t, h)
			if req.Visibility == nil || !slices.Equal(req.Visibility.Sources, []string{engine.TableSourceID("conn-1", "customers")}) ||
				len(req.Visibility.Sets) != 0 {
				t.Fatalf("visibility %+v", req.Visibility)
			}
			if got := askedScope(t, h); got != tc.scope {
				t.Fatalf("scope %s, want %s", got, tc.scope)
			}
		})
	}
	t.Run("off the team", func(t *testing.T) {
		h, q := setup(t)
		h.store.teams = nil
		settled := h.run(t, q)
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionFailed {
			t.Fatalf("settled %+v", settled)
		}
		if len(h.agent.calls()) != 0 {
			t.Fatalf("the agent was asked %d times for a member holding nothing", len(h.agent.calls()))
		}
	})
}
