package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/findings"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundryreadv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundryread/v1"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// subjectAnswers answers a lead's per-subject reads as the hunt's criteria
// find a subject that fits, was passed on and raised after.
func subjectAnswers(passed bool) func(string) string {
	ent := `{"type":"Company","id":"c-9","name":"Nine"}`
	rows := func(cells ...string) string {
		return `{"ok":{"kind":"query","result":{"kind":"rows","rows":[{"cells":[` + strings.Join(cells, ",") + `],"edges":[]}],"total":1}}}`
	}
	return func(item string) string {
		switch {
		case strings.Contains(item, `"measures"`):
			return `{"ok":` + findingsPlan + `}`
		case strings.Contains(item, `"count"`):
			return ""
		case strings.Contains(item, "sector"):
			return rows(ent, `"c9.example"`, `"2022-01-01"`)
		case strings.Contains(item, "deal_for"):
			if !passed {
				return `{"ok":{"kind":"query","result":{"kind":"rows","rows":[],"total":0}}}`
			}
			return rows(ent, `"2023-04-11"`)
		case strings.Contains(item, "raised"):
			return rows(ent, `"2025-02-03"`)
		}
		return ""
	}
}

func TestCheckFoundryLead(t *testing.T) {
	s, store, reader := goalsService(t)
	c, ctx := client(t, s, fOwner)
	made, err := createGoal(c, ctx, hunt(huntCriteria("Company", "devtools")))
	require.NoError(t, err)
	goal := made.GetGoal().GetId()
	store.add(leadFinding(t, "fp-lead", goal, "c-9"))
	check := func() (*foundryv1.CheckFoundryFindingResponse, error) {
		return c.CheckFoundryFinding(ctx, &foundryv1.CheckFoundryFindingRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Fingerprint: "fp-lead"})
	}

	t.Run("a lead that still fits holds", func(t *testing.T) {
		reader.answer = subjectAnswers(true)
		got, err := check()
		require.NoError(t, err)
		assert.True(t, got.GetHolds())
		assert.Equal(t, "fp-lead", got.GetFinding().GetFingerprint())
		var subject int
		for _, q := range reader.requests {
			assert.NotEqual(t, foundryreadv1.ReadLane_READ_LANE_ADMIT, q.GetLane())
			if strings.Contains(q.GetReadsJson(), `"ids":["c-9"]`) {
				subject++
			}
		}
		assert.Positive(t, subject, "the criteria's own reads, of this subject")
	})
	t.Run("one whose anchor stopped holding no longer does", func(t *testing.T) {
		store.calls = nil
		reader.answer = subjectAnswers(false)
		got, err := check()
		require.NoError(t, err)
		assert.False(t, got.GetHolds())
		require.NotEmpty(t, got.GetChanges())
		assert.NotEmpty(t, got.GetChanges()[0].GetText())
	})
	t.Run("a hunt whose criteria moved on retires it", func(t *testing.T) {
		store.goals[goal].Kind = foundrymodel.GoalHunt{CriteriaJSON: store.goals[goal].Kind.(foundrymodel.GoalHunt).CriteriaJSON, Rev: 2}
		got, err := check()
		require.NoError(t, err)
		assert.False(t, got.GetHolds())
		assert.Contains(t, got.GetChanges()[0].GetText(), "criteria")
	})
	t.Run("a goal archived or gone can't be checked against", func(t *testing.T) {
		store.goals[goal].Archived = true
		_, err := check()
		assert.Equal(t, "FOUNDRY_FINDING_GOAL_GONE", reasonOf(err))
		store.goals[goal].Archived = false
	})
	t.Run("a load that changed under the check is retried", func(t *testing.T) {
		reader.answer = subjectAnswers(true)
		store.loadID = "load-other"
		_, err := check()
		assert.Equal(t, codes.Unavailable, status.Code(err))
		store.loadID = "load-1"
	})
}

// A finding of the sample company is read on its anchor day, so Analyst, Explorer
// and Decisions agree on today; any other on today's.
func TestCheckAsksOnTheAnchorDay(t *testing.T) {
	s, store, reader := findingsService(t)
	store.add(insight(t, "fp-i", "Customer"))
	c, ctx := client(t, s, fOwner)
	asked := func() string {
		store.calls = nil
		store.callErr = nil
		_, err := c.CheckFoundryFinding(ctx, &foundryv1.CheckFoundryFindingRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Fingerprint: "fp-i"})
		require.NoError(t, err)
		return reader.requests[len(reader.requests)-1].GetAskedAt()
	}
	assert.Equal(t, time.Now().UTC().Format(time.DateOnly), asked())
	store.sample = true
	assert.Equal(t, "2026-10-27", asked())
}

// Every kind of body a finding has reaches the client as its own message.
func TestFindingBodies(t *testing.T) {
	s, store, _ := findingsService(t)
	change := finding(t, "fp-c", foundrymodel.FindingChange, findings.Change{Before: "e1", After: "e2", Dir: foundrymodel.DirDown, Claims: []findings.ClaimID{"c1"}}, "Customer")
	change.Challenge, change.Origin = foundrymodel.ChallengeChallenged, foundrymodel.OriginAgent
	store.add(change)
	emerging := finding(t, "fp-e", foundrymodel.FindingEmerging, findings.Emerging{Claims: []findings.ClaimID{"c1"}, Since: findings.MustDay("2026-09-01"), Loads: 4, Dir: foundrymodel.DirUp}, "Customer")
	emerging.Family = foundrymodel.FamilyLongTrend
	store.add(emerging)
	succeeded := leadFinding(t, "fp-l", "g1", "c-9")
	success := findings.ClaimID("c1")
	succeeded.Body = mustBody(t, findings.Lead{Goal: "g1", Subject: findings.EntityRef{Type: "Company", ID: "c-9"}, CriteriaRev: 3, Alt: 1,
		Match: []findings.ClaimID{"c1"}, Gap: []findings.ClaimID{"c1"}, Success: &success})
	store.add(succeeded)
	c, ctx := client(t, s, fOwner)
	got, err := c.ListFoundryFindings(ctx, &foundryv1.ListFoundryFindingsRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
	require.NoError(t, err)
	require.Len(t, got.GetFindings(), 3)
	ch := got.GetFindings()[0]
	assert.Equal(t, foundryv1.FoundryFindingChallenge_FOUNDRY_FINDING_CHALLENGE_CHALLENGED, ch.GetChallenge())
	assert.Equal(t, foundryv1.FoundryFindingOrigin_FOUNDRY_FINDING_ORIGIN_AGENT, ch.GetOrigin())
	assert.Equal(t, foundryv1.FoundryFindingDirection_FOUNDRY_FINDING_DIRECTION_DOWN, ch.GetChange().GetDir())
	assert.Equal(t, "e1", ch.GetChange().GetBefore())
	assert.Equal(t, "e2", ch.GetChange().GetAfter())
	em := got.GetFindings()[1].GetEmerging()
	assert.Equal(t, "2026-09-01", em.GetSince())
	assert.EqualValues(t, 4, em.GetLoads())
	assert.Equal(t, foundryv1.FoundryFindingFamily_FOUNDRY_FINDING_FAMILY_LONG_TREND, got.GetFindings()[1].GetFamily())
	lead := got.GetFindings()[2].GetLead()
	assert.EqualValues(t, 3, lead.GetCriteriaRev())
	assert.EqualValues(t, 1, lead.GetAlt())
	assert.Equal(t, "c1", lead.GetSuccess())
	assert.Equal(t, "c-9", lead.GetSubject().GetId())
}

func TestStaleWords(t *testing.T) {
	for reason, want := range map[foundrymodel.FindingStaleReason]string{
		foundrymodel.StaleDataChanged{Claim: "c1", Before: "5", After: "0"}: "was 5, now 0",
		foundrymodel.StaleTimePassed{}:                                      "day has passed",
		foundrymodel.StaleSchemaGone{}:                                      "no longer has",
		foundrymodel.StaleFlipped{Flip: "margin of c1"}:                     "margin of c1",
		foundrymodel.StaleGoalChanged{}:                                     "criteria changed",
		foundrymodel.StaleSubjectGone{}:                                     "no longer in the load",
		foundrymodel.StaleActed{}:                                           "acted on",
		foundrymodel.StaleCrowdedOut{}:                                      "no longer holds",
	} {
		var text []string
		for _, seg := range lostWords(reason) {
			text = append(text, seg.GetText())
		}
		assert.Contains(t, strings.Join(text, ""), want, reason.Code())
	}
}

func TestFindingsRequestsNeedAWorkspace(t *testing.T) {
	s, _, _ := findingsService(t)
	ctx := asActor(fOwner)
	_, err := s.GetFoundryFindingsSettings(ctx, &foundryv1.GetFoundryFindingsSettingsRequest{})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	_, err = s.UpdateFoundryFindingsSettings(ctx, &foundryv1.UpdateFoundryFindingsSettingsRequest{})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	_, err = s.ListFoundryFindings(ctx, &foundryv1.ListFoundryFindingsRequest{})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestFindingSegments(t *testing.T) {
	_, err := segmentsProto(json.RawMessage(`[{"text":"a","value":"b"}]`))
	assert.Error(t, err, "a segment is text or a value")
	_, err = segmentsProto(json.RawMessage(`[{}]`))
	assert.Error(t, err)
	_, err = segmentsProto(json.RawMessage(`{`))
	assert.Error(t, err)
	got, err := segmentsProto(nil)
	assert.NoError(t, err)
	assert.Empty(t, got)
	_, err = targetsProto(json.RawMessage(`{`))
	assert.Error(t, err)
}
