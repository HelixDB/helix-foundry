package score

import (
	"math"
	"slices"
	"strings"
	"testing"
)

// V3's round is only in a Press release: a path that reads no document is not expected to raise it, and nothing else.
func TestWithoutDocuments(t *testing.T) {
	p, err := LoadVCPlanted("../../../../tests/findings/vc/planted.json")
	if err != nil {
		t.Fatal(err)
	}
	want := p.Expected("vc.sql")
	got := p.WithoutDocuments(want)
	if !slices.Contains(want, "eskmintsampleworks.example") || slices.Contains(got, "eskmintsampleworks.example") {
		t.Errorf("V3 is expected with documents and not without: %v / %v", want, got)
	}
	if len(got) != len(want)-1 {
		t.Errorf("%d of %d leads left, want one fewer", len(got), len(want))
	}
}

func plantedFile(t *testing.T) VCPlanted {
	t.Helper()
	p, err := LoadVCPlanted("../../../../tests/findings/vc/planted.json")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The generator holds the coverage of every criteria state a recording can be in, and its base is the snapshot's own.
func TestEveryCriteriaStateHasItsCoverage(t *testing.T) {
	p := plantedFile(t)
	if len(p.CoverageStates) != 8 {
		t.Fatalf("%d states, want the confirmed hunt with each subset of V6, V7, X13", len(p.CoverageStates))
	}
	snap := p.Snapshots["vc.sql"]
	base := p.CoverageStates["base"]
	if base.SuccessCoverage != snap.SuccessCoverage || base.AnchorSubjects != snap.AnchorSubjects || base.Rev != 1 {
		t.Errorf("the base state is the snapshot's: %+v / %+v", base, snap)
	}
	for k, st := range p.CoverageStates {
		if st.Rev != 1+uint32(len(st.Applied)) {
			t.Errorf("%s: revision %d for %v", k, st.Rev, st.Applied)
		}
		if got := float64(st.SuccessSubjects) / float64(st.AnchorSubjects); math.Abs(got-st.SuccessCoverage) > 0.00006 {
			t.Errorf("%s: %d of %d is %.4f, not %.4f", k, st.SuccessSubjects, st.AnchorSubjects, got, st.SuccessCoverage)
		}
	}
	// a widening counts more anchor subjects, a narrowing fewer
	for k, more := range map[string]bool{"V7": true, "V6": true, "V6+V7": true, "X13": false} {
		if (p.CoverageStates[k].AnchorSubjects > base.AnchorSubjects) != more {
			t.Errorf("%s: %d anchors against the base's %d", k, p.CoverageStates[k].AnchorSubjects, base.AnchorSubjects)
		}
	}
	if both := p.CoverageStates["V6+V7"]; both.SuccessCoverage == base.SuccessCoverage {
		t.Errorf("confirming both variants must move the coverage the unconfirmed hunt's number cannot hold: %+v", both)
	}
}

func phaseOf(name string, rev uint32, sector []string, path bool, cov float64) HuntPhase {
	return HuntPhase{Phase: name, Rev: rev, Sector: sector, Path: path, Coverage: &HuntCoverage{SuccessCoverage: cov}}
}

// Every phase is held to the coverage of its own criteria, not the last phase to the unconfirmed hunt's.
func TestCoverageByPhase(t *testing.T) {
	p := plantedFile(t)
	baseSector := []string{"contains dev tools", "contains devtools"}
	v7Sector := []string{"contains Developer Tools", "contains dev tools", "contains devtools"}
	st := p.CoverageStates
	for _, c := range []struct {
		name   string
		phases []HuntPhase
		ok     bool
		state  string
		why    string
	}{
		{"the unconfirmed hunt", []HuntPhase{phaseOf("run1", 1, baseSector, false, st["base"].SuccessCoverage)}, true, "base", ""},
		{"both confirmed", []HuntPhase{phaseOf("c", 3, v7Sector, true, st["V6+V7"].SuccessCoverage)}, true, "V6+V7", ""},
		{"V7 only", []HuntPhase{phaseOf("c", 2, v7Sector, false, st["V7"].SuccessCoverage)}, true, "V7", ""},
		{"within the limit", []HuntPhase{phaseOf("c", 2, v7Sector, false, st["V7"].SuccessCoverage+0.0049)}, true, "V7", ""},
		{"at the limit", []HuntPhase{phaseOf("c", 2, v7Sector, false, st["V7"].SuccessCoverage+0.0051)}, false, "V7", ""},
		{"a confirmed hunt at the unconfirmed number", []HuntPhase{phaseOf("c", 3, v7Sector, true, st["base"].SuccessCoverage)}, false, "V6+V7", ""},
		{"the unconfirmed hunt at a confirmed number", []HuntPhase{phaseOf("run1", 1, baseSector, false, st["V6+V7"].SuccessCoverage)}, false, "base", ""},
		{"a value the fixture has no state for", []HuntPhase{phaseOf("c", 2, append([]string{"contains Devtools"}, v7Sector...), false, st["V7"].SuccessCoverage)}, false, "", "no state the fixture holds"},
		{"a revision no state has", []HuntPhase{phaseOf("c", 3, v7Sector, false, st["V7"].SuccessCoverage)}, false, "", "no state the fixture holds"},
		{"a path no state has", []HuntPhase{phaseOf("c", 1, baseSector, true, st["base"].SuccessCoverage)}, false, "", "no state the fixture holds"},
		{"criteria not recorded", []HuntPhase{{Phase: "c", Coverage: &HuntCoverage{SuccessCoverage: st["base"].SuccessCoverage}}}, false, "", "no state the fixture holds"},
		{"no coverage recorded", []HuntPhase{{Phase: "run1", Rev: 1, Sector: baseSector}}, false, "base", "no coverage recorded"},
		{"the first phase wrong, the last right", []HuntPhase{phaseOf("run1", 1, baseSector, false, 0.3), phaseOf("c", 1, baseSector, false, st["base"].SuccessCoverage)}, false, "base", ""},
	} {
		got := p.CoverageByPhase(c.phases)
		ok := len(got) == len(c.phases)
		for _, g := range got {
			ok = ok && g.OK()
		}
		if ok != c.ok {
			t.Errorf("%s: ok %t, want %t: %+v", c.name, ok, c.ok, got)
		}
		if got[0].State != c.state || !strings.Contains(got[0].Why, c.why) {
			t.Errorf("%s: state %q why %q, want %q / %q", c.name, got[0].State, got[0].Why, c.state, c.why)
		}
	}
	if len(p.CoverageByPhase(nil)) != 0 {
		t.Error("no phase, nothing to compare")
	}
}
