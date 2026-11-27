package findings

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func TestConcentrationLeavesOutSmallGroups(t *testing.T) {
	groups := func(counts ...int) []string {
		var gs []string
		for i, c := range counts {
			value := float64(c) * 100 // a1's five rows hold 500 of 10000
			if i == 0 {
				value = 4000
			}
			gs = append(gs, foldGroup(entityValue("Account", fmt.Sprintf("a%d", i+1)), c, value))
		}
		return gs
	}
	run := func(counts ...int) (*detectFixture, DetectOut) {
		f := newFixture()
		f.add("share|Invoice|amount_usd", model.FamilyConcentration, "Invoice",
			foldAnswer(`["sum"]`, 14, foldTotal(1000, 0, 10000), groups(counts...)...), nil)
		return f, Detect(f.in())
	}
	// a1 holds 40% of the sum from 5 rows: it does not count; a2, with 32 rows, is the top and holds 32%
	f, out := run(5, 32, 30, 28, 26, 24, 22, 20, 18, 16)
	s := findSignal(t, out, "share|Invoice|amount_usd")
	require.Equal(t, []Target{{Type: "Account", ID: "a2", Key: ByEntityKey}}, s.Targets)
	requireVerified(t, f, out, s)
	// the groups counted are claimed to have the rows
	var supports int
	for _, c := range s.Claims {
		if ms, ok := c.V.(MinSupport); ok && ms.AtLeast.(Const).Name == "group_min" {
			supports++
		}
	}
	require.Equal(t, 1, supports)

	// nothing but small groups
	_, out = run(5, 4, 3, 2, 1, 1, 1, 1, 1, 1)
	require.Empty(t, signalIDs(out))

	t.Run("a forged top that is a small group is rejected", func(t *testing.T) {
		f, out := run(5, 32, 30, 28, 26, 24, 22, 20, 18, 16)
		s := findSignal(t, out, "share|Invoice|amount_usd")
		c := s.Candidate()
		ev := c.Proof.Evidence[0]
		for i, cl := range c.Proof.Claims {
			if ms, ok := cl.V.(MinSupport); ok && ms.AtLeast.(Const).Name == "group_min" {
				ref := ms.N.(Ref)
				ref.Pointer = "/result/groups/0/count" // the 5-row group
				ms.N = ref
				c.Proof.Claims[i].V = ms
			}
		}
		_ = ev
		r := f.run()
		r.Tests = out.Tests
		require.IsType(t, Rejected{}, Gate(c, r))
	})
}

func TestTotalWhoseChangeIsOneSegments(t *testing.T) {
	total := func(f *detectFixture, now, p1, p2, p3 int) {
		for back, n := range map[int]int{0: now, 1: p1, 2: p2, 3: p3} {
			k := windowKey("Account", "created_on", back)
			f.cur[k] = measure(k, model.FamilyTrend, []string{"Account"}, countAnswer(n), newState, today)
		}
	}
	segment := func(f *detectFixture, now, p1, p2, p3 int) {
		f.add("values|Account|segment", model.FamilyMix, "Account", groupsAnswer(2, "Enterprise", 300, "SMB", 100), nil)
		for back, n := range map[int]int{0: now, 1: p1, 2: p2, 3: p3} {
			k := fmt.Sprintf("segmented|segment|Enterprise|window|Account|created_on|%d|30", back)
			f.cur[k] = measure(k, model.FamilySegmentTrend, []string{"Account"}, countAnswer(n), newState, today)
		}
	}
	t.Run("retargeted to the segment", func(t *testing.T) {
		f := newFixture()
		total(f, 60, 41, 42, 40) // +18 over its expected 42
		segment(f, 50, 30, 31, 30)
		out := Detect(f.in())
		for _, s := range out.Signals {
			require.NotEqual(t, model.FamilyTrend, s.Family, "the total adds nothing the segment's finding does not say")
		}
		s := signalByFamily(t, out, model.FamilySegmentTrend, model.FindingChange)
		requireVerified(t, f, out, s)
		var noted bool
		for _, n := range out.Notes {
			noted = noted || n.Why == "the change is one segment's: segment = Enterprise"
		}
		require.True(t, noted)
	})
	t.Run("a segment with a share of the change stays a total's", func(t *testing.T) {
		f := newFixture()
		total(f, 70, 41, 42, 40)   // +28
		segment(f, 40, 30, 31, 30) // +9.7
		out := Detect(f.in())
		signalByFamily(t, out, model.FamilyTrend, model.FindingChange)
	})
	t.Run("windows that are missing decide nothing", func(t *testing.T) {
		require.NotNil(t, windowSet{})
		_, ok := windowDelta(windowSet{})
		require.False(t, ok)
		m := measure("k", model.FamilyTrend, []string{"T"}, groupsAnswer(1, "a", 1), newState, today)
		_, ok = windowDelta(windowSet{by: [5]*Measure{&m, &m, &m, &m}})
		require.False(t, ok, "not a count")
		failed := m
		failed.Outcome = Failed{Code: "budget"}
		_, ok = windowDelta(windowSet{by: [5]*Measure{&failed, &m, &m, &m}})
		require.False(t, ok)
	})
}

func TestOneLeadKeepsTheBetterTwin(t *testing.T) {
	a := Verified{Fingerprint: "f1", Scores: Scores{Relevance: 1, Magnitude: 0.3, Confidence: 1, Novelty: 1}}
	b := Verified{Fingerprint: "f1", Scores: Scores{Relevance: 1, Magnitude: 0.6, Confidence: 1, Novelty: 0.2}}
	c := Verified{Fingerprint: "f2", Scores: Scores{Magnitude: 0.1}}
	tie := Verified{Fingerprint: "f2", Scores: Scores{Magnitude: 0.1}, ReadKeys: []string{"later"}}
	got := OneLead([]Verified{a, c, b, tie})
	require.Len(t, got, 2)
	require.Equal(t, b, got[0], "the higher ranked, novelty aside")
	require.Equal(t, c, got[1], "the first at a tie")
	require.Empty(t, OneLead(nil))

	// two twin leads from the gate
	x, y := newLeadFixture(t, "c1", "acme.io"), newLeadFixture(t, "crm9", "ACME.io")
	vx, vy := Gate(x.lead(t), x.run).(Verified), Gate(y.lead(t), y.run).(Verified)
	require.Len(t, OneLead([]Verified{vx, vy}), 1)
}

func TestFractionalExpectationPassesTheGate(t *testing.T) {
	// the three windows before extrapolate to 36.67, not a whole number: shown as a number, not a count
	f := newFixture()
	for back, n := range map[int]int{0: 70, 1: 38, 2: 40, 3: 41} {
		k := windowKey("Invoice", "issued_on", back)
		f.cur[k] = measure(k, model.FamilyTrend, []string{"Invoice"}, countAnswer(n), newState, today)
	}
	out := Detect(f.in())
	s := signalByFamily(t, out, model.FamilyTrend, model.FindingChange)
	requireVerified(t, f, out, s)
	require.Contains(t, textOf(s), "70 against 36.7 expected")
}
