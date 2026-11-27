package foundryautomationworker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/integration"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// tellsOnDecisions emails its owner whenever a decision opens in the Sales graph.
var tellsOnDecisions = spec(`[{"from":"start","to":"mail"}]`,
	node("start", "trigger", `{"kind":"finding_opened","ontology_id":"ont1","finding_kind":"decision"}`), node("mail", "notify", `{"message":""}`))

// ownersView is what the API answers the owner's session of one finding: the
// owner sees it, or not (NOT_FOUND, as a finding a partial grantee's admit
// refuses), or the call fails.
type ownersView struct {
	integration.FoundryBackendAPI
	hidden map[string]bool
	fail   map[string]error
	asked  []string
}

func (v *ownersView) GetFoundryFinding(_ context.Context, r *foundryv1.GetFoundryFindingRequest, _ ...grpc.CallOption) (*foundryv1.FoundryFindingResponse, error) {
	v.asked = append(v.asked, r.GetFingerprint())
	if err := v.fail[r.GetFingerprint()]; err != nil {
		return nil, err
	}
	if v.hidden[r.GetFingerprint()] {
		return nil, status.Error(codes.NotFound, "finding not found")
	}
	return &foundryv1.FoundryFindingResponse{Finding: &foundryv1.FoundryFinding{Fingerprint: r.GetFingerprint()}}, nil
}

type findingWatch struct {
	f    fixture
	a    *model.FoundryAutomation
	view *ownersView
}

func newFindingWatch(t *testing.T, raw json.RawMessage) *findingWatch {
	t.Helper()
	f := newFixture(t)
	a := f.watching("auto1", raw, model.FoundryAutomationCursor{At: f.task.now().Add(-time.Hour)})
	f.db.watched = []*model.FoundryAutomation{a}
	view := &ownersView{hidden: map[string]bool{}, fail: map[string]error{}}
	f.host.service.Foundry = view
	return &findingWatch{f: f, a: a, view: view}
}

// found is a finding row the store finds, first seen minutes after the cursor.
func (w *findingWatch) found(fingerprint, status, kind, family, goal string, minute int) model.FoundryAutomationEnded {
	return model.FoundryAutomationEnded{
		Cursor:  model.FoundryAutomationCursor{At: w.a.Cursor.At.Add(time.Duration(minute) * time.Minute), ID: fingerprint},
		Outcome: status,
		Finding: &model.FoundryAutomationFinding{OntologyID: "ont1", Fingerprint: fingerprint, Kind: kind, Family: family, GoalID: goal,
			ActionKind: map[bool]string{true: "fix"}[kind == "decision"]},
	}
}

func (w *findingWatch) poll(rows ...model.FoundryAutomationEnded) {
	w.f.db.ended = rows
	w.f.task.watch(context.Background())
}

// A finding the owner may not see fires nothing, tells nothing and is not
// asked about twice: the cursor moves past it with the rest.
func TestFindingOpenedSkipsWhatItsOwnerCannotSee(t *testing.T) {
	w := newFindingWatch(t, tellsOnDecisions)
	w.view.hidden["secret"] = true
	w.poll(w.found("secret", "new", "decision", "volume", "", 1))
	fire := w.f.lastFire(t)
	assert.Nil(t, fire.Run, "no run, so nothing of it is said anywhere")
	advance := fire.Advance.(model.FoundryCursorAdvance)
	assert.Equal(t, "secret", advance.To.ID, "the cursor moves past it")
	assert.Equal(t, *w.a.Cursor, advance.From)
	assert.Equal(t, []string{"secret"}, w.view.asked)
}

// Of several, the visible one fires and the hidden ones are passed, the cursor
// at the last one looked at, and the run's event and output carry ids and
// enums alone.
func TestFindingOpenedFiresForTheVisibleOnesWithIdsAndEnums(t *testing.T) {
	w := newFindingWatch(t, tellsOnDecisions)
	w.view.hidden["h1"], w.view.hidden["h2"] = true, true
	w.poll(w.found("h1", "new", "decision", "volume", "", 1), w.found("seen", "new", "decision", "trend", "goal1", 2),
		w.found("h2", "new", "decision", "mix", "", 3))
	fire := w.f.lastFire(t)
	require.NotNil(t, fire.Run)
	assert.Equal(t, "finding_opened:seen", fire.Run.TriggerKey)
	assert.Equal(t, "h2", fire.Advance.(model.FoundryCursorAdvance).To.ID)

	var event model.FoundryAutomationEvent
	require.NoError(t, json.Unmarshal(fire.Run.TriggerEvent, &event))
	assert.Equal(t, &model.FoundryAutomationFinding{OntologyID: "ont1", Fingerprint: "seen", Kind: "decision", Family: "trend", ActionKind: "fix", GoalID: "goal1"}, event.Finding)
	assert.Zero(t, event.Count, "no number")
	var out map[string]any
	require.NoError(t, json.Unmarshal(fire.TriggerOutput, &out))
	assert.Equal(t, "A new decision finding opened in its ontology.", out["summary"])
	assert.NotContains(t, out, "count")
	assert.NotContains(t, string(fire.Run.TriggerEvent), "h1", "what the owner can't see is never named")
	assert.NotContains(t, string(fire.Run.TriggerEvent), "h2")
}

// A finding that is no longer open, or isn't of the trigger's kind, family or
// goal, fires nothing and moves the cursor, without asking for access.
func TestFindingOpenedFilters(t *testing.T) {
	w := newFindingWatch(t, spec(`[{"from":"start","to":"mail"}]`,
		node("start", "trigger", `{"kind":"finding_opened","ontology_id":"ont1","finding_kind":"lead","family":"hunt","goal_id":"goal1"}`),
		node("mail", "notify", `{"message":""}`)))
	w.poll(
		w.found("dismissed", "dismissed", "lead", "hunt", "goal1", 1),
		w.found("stale", "stale", "lead", "hunt", "goal1", 2),
		w.found("insight", "new", "insight", "hunt", "goal1", 3),
		w.found("other-family", "new", "lead", "trend", "goal1", 4),
		w.found("other-goal", "new", "lead", "hunt", "goal2", 5))
	fire := w.f.lastFire(t)
	assert.Nil(t, fire.Run)
	assert.Equal(t, "other-goal", fire.Advance.(model.FoundryCursorAdvance).To.ID)
	assert.Empty(t, w.view.asked, "none matched, so none was asked about")

	w.a.Cursor = &model.FoundryAutomationCursor{At: w.a.Cursor.At, ID: ""}
	w.poll(w.found("acknowledged", "acknowledged", "lead", "hunt", "goal1", 6))
	require.NotNil(t, w.f.lastFire(t).Run, "an acknowledged lead of the goal fires")
}

// A call that fails otherwise stops the look at that finding: what came before
// is passed, and it is asked about again next tick, never skipped. With
// nothing before it, the automation only looks.
func TestFindingOpenedRetriesAFailedAccessCheck(t *testing.T) {
	w := newFindingWatch(t, tellsOnDecisions)
	w.view.fail["flaky"] = status.Error(codes.Unavailable, "graph reads are not available")
	touched := len(w.f.db.touched)
	w.poll(w.found("flaky", "new", "decision", "volume", "", 1), w.found("after", "new", "decision", "volume", "", 2))
	assert.Empty(t, w.f.db.fires, "nothing fired and the cursor didn't move")
	assert.Len(t, w.f.db.touched, touched+1)
	assert.Equal(t, []string{"flaky"}, w.view.asked, "the ones after it wait")

	w.poll(w.found("fine", "new", "decision", "volume", "", 0), w.found("flaky", "new", "decision", "volume", "", 1))
	fire := w.f.lastFire(t)
	require.NotNil(t, fire.Run)
	assert.Equal(t, "fine", fire.Advance.(model.FoundryCursorAdvance).To.ID, "stopped at the one that failed")
}

// An owner whose session is refused fires nothing and keeps their cursor.
func TestFindingOpenedWithAnOwnerWhoLostAccess(t *testing.T) {
	w := newFindingWatch(t, tellsOnDecisions)
	w.f.host.err = status.Error(codes.PermissionDenied, "not a member")
	w.poll(w.found("f1", "new", "decision", "volume", "", 1))
	assert.Empty(t, w.f.db.fires)
	assert.Empty(t, w.view.asked)
	assert.Len(t, w.f.db.touched, 1)
}

// One look asks about at most findingsExamined findings; the rest wait.
func TestFindingOpenedLooksAtABatch(t *testing.T) {
	w := newFindingWatch(t, tellsOnDecisions)
	var rows []model.FoundryAutomationEnded
	for i := range findingsExamined + 5 {
		rows = append(rows, w.found(strings.Repeat("a", 3)+string(rune('A'+i)), "new", "decision", "volume", "", i+1))
	}
	w.poll(rows...)
	assert.Len(t, w.view.asked, findingsExamined)
	assert.Equal(t, rows[findingsExamined-1].Cursor, w.f.lastFire(t).Advance.(model.FoundryCursorAdvance).To)
}
