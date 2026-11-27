package model

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestFindingStatusNames(t *testing.T) {
	for want, s := range map[string]FindingStatus{
		"new": FindingNew{}, "acknowledged": FindingAcknowledged{}, "accepted": FindingAccepted{Option: "o"},
		"dismissed": FindingDismissed{Why: DismissalMeasured{}}, "stale": FindingStale{Reason: StaleActed{}, Was: FindingNew{}},
	} {
		require.Equal(t, want, s.Name())
	}
	var open []FindingOpen = []FindingOpen{FindingNew{}, FindingAcknowledged{}, FindingAccepted{}}
	require.Len(t, open, 3)
	var _ FindingDismissal = DismissalLead{Reason: DismissNotAFit}
}

func TestFamiliesAndKinds(t *testing.T) {
	require.Len(t, FindingFamilies, 17)
	for _, f := range FindingFamilies {
		require.True(t, f.Valid(), f)
	}
	require.False(t, FindingFamily("made_up").Valid())
	require.Len(t, FindingKinds, 5)
	require.Len(t, FindingDismissReasons, 3)
	require.Len(t, HypDropReasons, 11)
}

func TestStaleReasonRoundTrip(t *testing.T) {
	since := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	for _, r := range []FindingStaleReason{
		StaleNotRefound{}, StaleNotMeasurable{}, StaleNotRechecked{Since: since}, StaleDataChanged{Claim: "c1", Before: "1", After: "2"},
		StaleTimePassed{}, StaleSchemaGone{}, StaleUnreadable{}, StaleFlipped{Flip: "margin"}, StaleCrowdedOut{}, StaleGoalChanged{},
		StaleGoalArchived{}, StaleSubjectGone{}, StaleActed{},
	} {
		back, err := ParseFindingStaleReason(r.Code(), r.Detail())
		require.NoError(t, err, r.Code())
		require.Equal(t, r, back)
	}
	_, err := ParseFindingStaleReason("made_up", nil)
	require.Error(t, err)
	_, err = ParseFindingStaleReason("data_changed", json.RawMessage(`{`))
	require.Error(t, err)
	_, err = ParseFindingStaleReason("not_rechecked", json.RawMessage(`{"since":"soon"}`))
	require.Error(t, err)
}

func TestSkipCodes(t *testing.T) {
	for want, s := range map[string]FindingSkip{
		"too_broad": SkipTooBroad{Count: 9}, "throttled": SkipThrottled{}, "contended": SkipContended{}, "busy": SkipBusy{},
		"overlapped": SkipOverlapped{}, "budget": SkipBudget{}, "not_planned": SkipNotPlanned{}, "failed": SkipFailed{ReadCode: "hub"},
		"idle": SkipIdle{}, "unchanged": SkipUnchanged{},
	} {
		require.Equal(t, want, s.Code())
	}
}

func TestHypStatesAndTests(t *testing.T) {
	now := time.Now()
	for want, s := range map[string]HypState{
		"watching": HypWatching{}, "emerging": HypEmerging{Finding: "f", At: now}, "dropped": HypDropped{Reason: DropFaded, At: now}, "dismissed": HypDismissed{At: now},
	} {
		require.Equal(t, want, s.Name())
	}
	for _, test := range []HypTest{
		SeriesTrend{Series: "s", Dir: DirUp},
		SeriesShift{Series: "s", Dir: DirDown, Before: HypLevel{Median: 0.25, N: 30}, Buckets: true},
		WatchTest{Spec: json.RawMessage(`{"reads":[]}`)},
	} {
		raw, err := HypTestJSON(test)
		require.NoError(t, err)
		back, err := ParseHypTest(test.Kind(), raw)
		require.NoError(t, err)
		require.Equal(t, test, back)
	}
	for _, kind := range []string{"series_trend", "series_shift", "watch"} {
		_, err := ParseHypTest(kind, json.RawMessage(`[`))
		require.Error(t, err, kind)
	}
	_, err := ParseHypTest("made_up", json.RawMessage(`{}`))
	require.Error(t, err)
}

func TestGoalKinds(t *testing.T) {
	var kinds = []FindingGoalKind{GoalUnmeasured{}, GoalMetric{Pointer: "/count", Target: &GoalTarget{Value: "1", Direction: GoalIncrease}}, GoalHunt{Rev: 2}}
	require.Len(t, kinds, 3)
}
