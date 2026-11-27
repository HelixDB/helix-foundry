package findings

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func storedOf(c Candidate, kind model.FindingKind) Stored {
	fp, _ := Fingerprint(c)
	return Stored{Fingerprint: fp, Kind: kind, Origin: c.Origin.Name(), Status: model.FindingNew{}, Proof: c.Proof, Body: c.Body,
		Identity: "count|Invoice", TimeDep: map[EvidenceID]bool{}, LastMeasured: today}
}

func TestDetectorCheck(t *testing.T) {
	f := Stored{Status: model.FindingNew{}, LastMeasured: today.Add(-3), TimeDep: map[EvidenceID]bool{}}
	require.Equal(t, Lost{model.StaleNotMeasurable{}}, DetectorCheck(f, false, true, true, Opens{}, 0, nil, today).Event)
	seen := DetectorCheck(f, true, true, true, Keeps{}, 0.4, nil, today)
	require.Equal(t, Seen{Strength: Keeps{}, Magnitude: 0.4}, seen.Event)
	require.Equal(t, Lost{model.StaleNotRefound{}}, DetectorCheck(f, true, true, false, Opens{}, 0, nil, today).Event)
	require.Nil(t, DetectorCheck(f, true, false, false, Opens{}, 0, nil, today).Event, "skipped: no event")

	t.Run("a time-dependent finding must be gone twice", func(t *testing.T) {
		td := f
		td.TimeDep = map[EvidenceID]bool{"e1": true}
		first := DetectorCheck(td, true, true, false, Opens{}, 0, nil, today)
		require.Nil(t, first.Event)
		require.True(t, first.GoneOnce)
		td.GoneOnce = true
		require.Equal(t, Lost{model.StaleNotRefound{}}, DetectorCheck(td, true, true, false, Opens{}, 0, nil, today).Event)
	})
	t.Run("unmeasured for over a week", func(t *testing.T) {
		old := f
		old.LastMeasured = today.Add(-8)
		r := DetectorCheck(old, true, false, false, Opens{}, 0, nil, today)
		require.Equal(t, Lost{model.StaleNotRechecked{Since: old.LastMeasured.Time()}}, r.Event)
		old.GoneOnce = true
		require.True(t, DetectorCheck(f, true, false, false, Opens{}, 0, nil, today).GoneOnce == false)
	})
	t.Run("by age", func(t *testing.T) {
		_, stale := StaleByAge(Stored{Kind: model.FindingInsight, LastMeasured: today.Add(-7)}, today)
		require.False(t, stale)
		_, stale = StaleByAge(Stored{Kind: model.FindingInsight, LastMeasured: today.Add(-8)}, today)
		require.True(t, stale)
		_, stale = StaleByAge(Stored{Kind: model.FindingLead, LastMeasured: today.Add(-10)}, today)
		require.False(t, stale, "a lead gets 14 days")
		_, stale = StaleByAge(Stored{Kind: model.FindingLead, LastMeasured: today.Add(-15)}, today)
		require.True(t, stale)
	})
	require.True(t, Stored{Status: model.FindingAccepted{}}.Open())
	require.False(t, Stored{Status: model.FindingDismissed{}}.Open())
}

func answers(c Candidate, counts ...int) map[EvidenceID]Outcome {
	out := map[EvidenceID]Outcome{}
	i := 0
	for _, ev := range c.Proof.Evidence {
		if _, live := ev.At.(AtLive); !live {
			continue
		}
		out[ev.ID] = Answered{Answer: countAnswer(counts[i])}
		i++
	}
	return out
}

func TestAgentCheck(t *testing.T) {
	c, _ := volumeCase(t)
	f := storedOf(c, model.FindingInsight)
	t.Run("claims still true", func(t *testing.T) {
		r, need, err := AgentCheck(f, answers(c, 565), nil)
		require.NoError(t, err)
		require.Empty(t, need)
		require.IsType(t, Seen{}, r.Event)
		require.NotNil(t, r.Proof)
		require.Equal(t, NumInt(565), r.Proof.Evidence[1].Resolved["/result/count"], "the proof is replaced by the fresh answers")
	})
	t.Run("a schema that lost a type", func(t *testing.T) {
		r, _, err := AgentCheck(f, map[EvidenceID]Outcome{"e2": Failed{Code: "invalid"}}, nil)
		require.NoError(t, err)
		require.Equal(t, Lost{model.StaleSchemaGone{}}, r.Event)
	})
	t.Run("transient failures are kept, three in a row are unreadable", func(t *testing.T) {
		now := map[EvidenceID]Outcome{"e2": Failed{Code: "budget"}}
		r, _, err := AgentCheck(f, now, nil)
		require.NoError(t, err)
		require.Nil(t, r.Event)
		require.Equal(t, 1, r.Failures)
		f.Failures = 2
		r, _, _ = AgentCheck(f, now, nil)
		require.Equal(t, Lost{model.StaleUnreadable{}}, r.Event)
		f.Failures = 0
		for _, code := range []string{"too_broad", "throttled", "contended", "busy", "hub", "overlapped"} {
			r, _, _ := AgentCheck(f, map[EvidenceID]Outcome{"e2": Failed{Code: code}}, nil)
			require.Nil(t, r.Event, code)
		}
	})
	t.Run("an answer that makes a claim false", func(t *testing.T) {
		r, need, err := AgentCheck(f, answers(c, 420), nil)
		require.NoError(t, err)
		require.Empty(t, need)
		lost, ok := r.Event.(Lost)
		require.True(t, ok)
		require.IsType(t, model.StaleDataChanged{}, lost.Reason)
	})
	t.Run("time passed: it held at the original day", func(t *testing.T) {
		td := f
		td.TimeDep = map[EvidenceID]bool{"e2": true}
		r, need, err := AgentCheck(td, answers(c, 420), nil)
		require.NoError(t, err)
		require.Equal(t, []EvidenceID{"e2"}, need, "the original answers are wanted")
		require.Nil(t, r.Event)
		r, need, err = AgentCheck(td, answers(c, 420), answers(c, 560))
		require.NoError(t, err)
		require.Empty(t, need)
		require.Equal(t, Lost{model.StaleTimePassed{}}, r.Event)
		r, _, _ = AgentCheck(td, answers(c, 420), answers(c, 415))
		require.IsType(t, model.StaleDataChanged{}, r.Event.(Lost).Reason, "false then too")
	})
	t.Run("not replayed, or a failure nobody expects", func(t *testing.T) {
		_, _, err := AgentCheck(f, map[EvidenceID]Outcome{}, nil)
		require.Error(t, err)
		_, _, err = AgentCheck(f, map[EvidenceID]Outcome{"e2": Failed{Code: "weird"}}, nil)
		require.Error(t, err)
	})
	t.Run("recorded baselines are not replayed", func(t *testing.T) {
		_, _, err := AgentCheck(f, answers(c, 565), nil)
		require.NoError(t, err)
	})
}

func TestDecisionCheck(t *testing.T) {
	c, _ := decisionCase(t)
	d := c.Body.(Decision)
	_, flipped := DecisionCheck(d, c.Proof)
	require.False(t, flipped, "its premise still carries the predicate and its margin holds")

	// the impact read, replayed, no longer shows the predicate lost: the premise is gone
	gone := c.Proof
	gone.Evidence = slices.Clone(c.Proof.Evidence)
	for i, ev := range gone.Evidence {
		if ev.ID == "i1" {
			setAnswer(t, &ev, json.RawMessage(`{"kind":"impact","opened":[],"resolved":[],"gained":[],"lost":[]}`))
			gone.Evidence[i] = ev
		}
	}
	lost, flipped := DecisionCheck(d, gone)
	require.True(t, flipped, "removing the premise ends nothing now")
	require.Equal(t, model.StaleFlipped{Flip: "premise of late_payer"}, lost.Reason)

	// an impact read that is no longer in the proof, or is another change's, is no verification either
	missing := c.Proof
	missing.Evidence = slices.DeleteFunc(slices.Clone(c.Proof.Evidence), func(e Evidence) bool { return e.ID == "i1" })
	_, flipped = DecisionCheck(d, missing)
	require.True(t, flipped)

	// a threshold margin that changed sign: the claim it rests on no longer holds
	moved := c.Proof
	moved.Evidence = append([]Evidence{}, c.Proof.Evidence...)
	i := liveIndex(c)
	moved.Evidence[i] = func() Evidence { e := moved.Evidence[i]; setAnswer(t, &e, countAnswer(420)); return e }()
	lost, flipped = DecisionCheck(d, moved)
	require.True(t, flipped)
	require.Contains(t, lost.Reason.(model.StaleFlipped).Flip, "margin")
}

func TestLeadCheck(t *testing.T) {
	base := newLeadFixture(t, "c1", "acme.io")
	stored := Stored{Kind: model.FindingLead, Body: base.lead(t).Body, Status: model.FindingNew{}, LastMeasured: today}
	run := func(lf *leadFixture, rev uint32, exists bool, original map[EvidenceID]Outcome) Recheck {
		r, err := LeadCheck(LeadCheckIn{Criteria: lf.crit, Rev: rev, Stored: stored, In: lf.input(), SubjectExists: exists, Original: original})
		require.NoError(t, err)
		return r
	}
	t.Run("still a lead", func(t *testing.T) {
		r := run(newLeadFixture(t, "c1", "acme.io"), 3, true, nil)
		seen := r.Event.(Seen)
		require.Equal(t, MustDay("2025-02-03"), *seen.SuccessOn)
		require.NotNil(t, r.Proof)
	})
	t.Run("the criteria moved on", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		lf.answers["thesis.0"] = rowsAnswer(0)
		require.Equal(t, Lost{model.StaleGoalChanged{}}, run(lf, 4, true, nil).Event)
	})
	t.Run("the subject left the load", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		lf.answers["thesis.0"] = rowsAnswer(0)
		require.Equal(t, Lost{model.StaleSubjectGone{}}, run(lf, 3, false, nil).Event)
	})
	t.Run("acted on: the gap stopped holding while it still fits and succeeded", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		lf.answers["passed_deal.0"] = rowsAnswer(0) // the deal is no longer passed
		require.Equal(t, Lost{model.StaleActed{}}, run(lf, 3, true, nil).Event)
	})
	t.Run("data changed: it no longer fits", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		lf.answers["thesis.0"] = rowsAnswer(0)
		lost := run(lf, 3, true, nil).Event.(Lost)
		require.Equal(t, model.StaleDataChanged{Claim: "match"}, lost.Reason)
	})
	t.Run("data changed: its success went", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		lf.answers["later_round.0"] = rowsAnswer(0)
		lost := run(lf, 3, true, nil).Event.(Lost)
		require.Equal(t, model.StaleDataChanged{Claim: "gap"}, lost.Reason)
	})
	t.Run("time passed: it held at the original day", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		lf.answers["later_round.0"] = rowsAnswer(0)
		orig := map[EvidenceID]Outcome{}
		for id, a := range vcAnswers("c1", "acme.io") {
			orig[id] = Answered{Answer: a}
		}
		require.Equal(t, Lost{model.StaleTimePassed{}}, run(lf, 3, true, orig).Event)
	})
	t.Run("an undecided read gives no event", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		in := lf.input()
		in.Outcomes["later_round.0"] = Failed{Code: "budget"}
		r, err := LeadCheck(LeadCheckIn{Criteria: lf.crit, Rev: 3, Stored: stored, In: in, SubjectExists: true})
		require.NoError(t, err)
		require.Nil(t, r.Event)
	})
}

func TestCheckLead(t *testing.T) {
	base := newLeadFixture(t, "c1", "acme.io")
	stored := Stored{Kind: model.FindingLead, Body: base.lead(t).Body, Status: model.FindingNew{}, Proof: base.lead(t).Proof, LastMeasured: today}
	asOf := today.Add(2)
	calls := 0
	held := func(Day) (map[EvidenceID]Outcome, error) {
		calls++
		orig := map[EvidenceID]Outcome{}
		for id, a := range vcAnswers("c1", "acme.io") {
			orig[id] = Answered{Answer: a}
		}
		return orig, nil
	}
	check := func(lf *leadFixture, rev uint32, day Day, original func(Day) (map[EvidenceID]Outcome, error)) (Recheck, error) {
		calls = 0
		return CheckLead(LeadCheckIn{Criteria: lf.crit, Rev: rev, Stored: stored, In: lf.input(), SubjectExists: true}, day, original)
	}
	t.Run("a lead that holds is not read again", func(t *testing.T) {
		r, err := check(newLeadFixture(t, "c1", "acme.io"), 3, asOf, held)
		require.NoError(t, err)
		require.IsType(t, Seen{}, r.Event)
		require.Zero(t, calls)
	})
	t.Run("data that moved is read again at the day it was proven: time passed", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		lf.answers["later_round.0"] = rowsAnswer(0)
		r, err := check(lf, 3, asOf, held)
		require.NoError(t, err)
		require.Equal(t, Lost{model.StaleTimePassed{}}, r.Event)
		require.Equal(t, 1, calls)
	})
	t.Run("data that moved when it did not hold then either is a change", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		lf.answers["later_round.0"] = rowsAnswer(0)
		r, err := check(lf, 3, asOf, func(Day) (map[EvidenceID]Outcome, error) {
			return map[EvidenceID]Outcome{"later_round.0": Answered{Answer: rowsAnswer(0)}}, nil
		})
		require.NoError(t, err)
		require.IsType(t, model.StaleDataChanged{}, r.Event.(Lost).Reason)
	})
	t.Run("another reason, or the day it was proven, asks for nothing", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		lf.answers["thesis.0"] = rowsAnswer(0)
		r, err := check(lf, 4, asOf, held) // the criteria moved on
		require.NoError(t, err)
		require.Equal(t, Lost{model.StaleGoalChanged{}}, r.Event)
		require.Zero(t, calls)
		lf = newLeadFixture(t, "c1", "acme.io")
		lf.answers["later_round.0"] = rowsAnswer(0)
		r, err = check(lf, 3, today, held)
		require.NoError(t, err)
		require.IsType(t, model.StaleDataChanged{}, r.Event.(Lost).Reason)
		require.Zero(t, calls, "the same day: nothing earlier to ask")
	})
	t.Run("a read that cannot be made ends the check", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		lf.answers["later_round.0"] = rowsAnswer(0)
		_, err := check(lf, 3, asOf, func(Day) (map[EvidenceID]Outcome, error) { return nil, errors.New("paused") })
		require.EqualError(t, err, "paused")
	})
}
