package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/integration"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// The leak matrix beyond the API's own responses (plan §14): the MCP tools, which Founder offers its model as they are,
// and the finding_opened trigger's check read what the API shows the viewer and nothing else. Each cell of the API's
// matrix is read again through the MCP tools running on the real API.

// anyone is the host's identity: it decides nothing, since the API decides what the viewer sees.
func anyone() *integration.Identity {
	return &integration.Identity{
		User: true, HasPermission: func(integration.Permission) bool { return true },
		Authorize: func(context.Context, any, integration.Grant, ...string) error { return nil },
		Allows:    func(string, string, integration.Grant) bool { return true },
		WithScope: func(ctx context.Context, _ string, _ bool) context.Context { return ctx },
	}
}

var onto = integration.OntologyInput{WorkspaceID: "ws-1", OntologyID: "ont-1"}

func TestFindingsLeakMatrixThroughTheMCPTools(t *testing.T) {
	cells := leakCells()
	for _, c := range cells {
		t.Run(c.name(), func(t *testing.T) {
			cl, ctx := leakWorld(t, c, false)
			svc := &integration.Service{Foundry: cl}
			id, call := anyone(), &integration.Call{}
			list, _, listErr := svc.ListFoundryFindings(ctx, id, call, integration.ListFoundryFindingsInput{OntologyInput: onto})
			require.NoError(t, listErr)
			got, _, getErr := svc.GetFoundryFinding(ctx, id, call, integration.GetFoundryFindingInput{OntologyInput: onto, Fingerprint: leakPrint})
			goals, _, goalsErr := svc.ListFoundryGoals(ctx, id, call, integration.ListFoundryGoalsInput{OntologyInput: onto})
			require.NoError(t, goalsErr)
			shown, err := json.Marshal([]any{list, goals, got})
			require.NoError(t, err)
			assert.Equal(t, c.hidden(), getErr != nil, "the finding is found exactly when they may see it")

			if c.hidden() {
				assert.NotContains(t, string(shown), leakWord, "nothing beyond reach shows in an MCP list, its run or the goals")
				assert.Empty(t, list.Findings)
				assert.Nil(t, list.LatestRun.Counts, "a partial grantee reads none of the run's counts")
				assert.Error(t, getErr)
				return
			}
			require.NoError(t, getErr)
			assert.Len(t, list.Findings, 1)
			assert.Contains(t, string(shown), leakWord, "the positive control: what they may see is shown")
			if c.grantee != "partial" {
				assert.NotNil(t, list.LatestRun.Counts, "whole viewers read the run's counts")
			} else {
				assert.Nil(t, list.LatestRun.Counts)
			}
		})
	}
}

// A lead whose proof reads the funding source a partial grantee lacks is refused them on every path: not listed, not
// found, not re-checked, not counted, not a trigger's to open; one who holds the source gets it.
func TestLeadOnAFundingSourceTheGranteeLacksIsRefused(t *testing.T) {
	const marker = "funding-source-marker"
	read := `{"query":{"start":{"type":"FundingRound","where":[{"prop":"` + marker + `","op":">","value":0}],"ids":null,"text":null},"return":{"count":{"distinct_at":null}}}}`
	for _, tc := range []struct {
		name  string
		whole bool
	}{{"the grantee lacks the funding source", false}, {"the grantee holds it", true}} {
		t.Run(tc.name, func(t *testing.T) {
			s, store, reader := findingsService(t)
			reader.whole = func(_, item string) bool { return tc.whole || !strings.Contains(item, marker) }
			f := leadFinding(t, "fp-lead", "g-hunt", "c-1")
			leaked(t, f, leakWord)
			beyond(t, f, read)
			store.add(f)
			cl, ctx := client(t, s, member)
			svc := &integration.Service{Foundry: cl}

			list, listErr := cl.ListFoundryFindings(ctx, &foundryv1.ListFoundryFindingsRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Kind: foundryv1.FoundryFindingKind_FOUNDRY_FINDING_KIND_LEAD})
			require.NoError(t, listErr)
			_, getErr := cl.GetFoundryFinding(ctx, &foundryv1.GetFoundryFindingRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Fingerprint: "fp-lead"})
			_, checkErr := cl.CheckFoundryFinding(ctx, &foundryv1.CheckFoundryFindingRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Fingerprint: "fp-lead"})
			sum, sumErr := cl.GetFoundryFindingsSummary(ctx, &foundryv1.GetFoundryFindingsSummaryRequest{WorkspaceId: "ws-1"})
			require.NoError(t, sumErr)
			mcp, _, mcpErr := svc.ListFoundryFindings(ctx, anyone(), &integration.Call{}, integration.ListFoundryFindingsInput{OntologyInput: onto, Kind: "lead"})
			require.NoError(t, mcpErr)
			var open int64
			for _, o := range sum.GetOntologies() {
				for _, n := range o.GetCounts() {
					open += n.GetOpen()
				}
			}
			if tc.whole {
				require.NoError(t, getErr)
				assert.Len(t, list.GetFindings(), 1)
				assert.Len(t, mcp.Findings, 1)
				assert.EqualValues(t, 1, open)
				return
			}
			assert.Equal(t, codes.NotFound, status.Code(getErr), "refused as one that isn't there")
			assert.Equal(t, codes.NotFound, status.Code(checkErr))
			assert.Empty(t, list.GetFindings())
			assert.Empty(t, mcp.Findings)
			assert.Zero(t, open)
			assert.Equal(t, int64(0), int64(len(store.calls)), "a refused re-check is not counted against them")
		})
	}
	_ = foundrymodel.FindingLead
}
