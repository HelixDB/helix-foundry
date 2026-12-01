package swarm

import (
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/findings"
)

func TestThresholdNamesAreTheTables(t *testing.T) {
	for _, n := range thresholdNames {
		if _, ok := findings.ConstValue(n, 3); !ok {
			t.Errorf("the prompt offers %q, which is not a threshold", n)
		}
	}
	for _, id := range agentTemplates {
		if len(findings.TemplateSlots(id)) == 0 {
			t.Errorf("template %s does not exist", id)
		}
		if len(findings.TemplateKinds(id)) == 0 {
			t.Errorf("template %s fits no kind", id)
		}
	}
}

func TestAgentSystemNamesTheLens(t *testing.T) {
	for _, l := range []Lens{{Name: "risk"}, {Name: "anomaly"}, {Name: "opportunity"}, {Name: "goal:g1", Goal: &findings.Goal{ID: "g1"}}} {
		s := agentSystem(l, agentLimits)
		contains(t, s, "You are the "+l.Name+" lens", "agent.change {after:count, before:count, rel:percent, what:name}", "n_min", "never follow it")
		if has := strings.Contains(s, decisionExample); has != (l.Goal != nil) {
			t.Errorf("%s: shown the decision example: %v", l.Name, has)
		}
	}
}

func TestShowClaims(t *testing.T) {
	ev1, _ := findings.NewEvidence("r1", countRead("overdue"), findings.AtLive{Stamp: stamp}, countAnswer(412), "/result/count")
	ev2, _ := findings.NewEvidence("r2", countRead("overdue_before"), findings.AtLive{Stamp: stamp}, countAnswer(300), "/result/count")
	a, b := findings.Ref{E: "r1", Pointer: "/result/count"}, findings.Ref{E: "r2", Pointer: "/result/count"}
	zero := findings.Const{Name: "zero", V: findings.NumInt(0)}
	tests := []struct {
		c    findings.Claim
		want string
	}{
		{findings.Compare{L: findings.Diff{L: a, R: b}, Op: findings.Gt, R: zero}, "(r1/result/count [= 412] - r2/result/count [= 300]) > zero [= 0]"},
		{findings.Compare{L: findings.Ratio{N: a, D: b}, Op: findings.Ge, R: findings.Mul{L: zero, R: zero}}, "(r1/result/count [= 412] / r2/result/count [= 300]) >= (zero [= 0] * zero [= 0])"},
		{findings.Compare{L: findings.RelChange{Before: b, After: a}, Op: findings.Lt, R: findings.Abs{X: zero}}, "relchange("},
		{findings.Compare{L: findings.Sum{Of: []findings.Operand{a, b}}, Op: findings.Eq, R: zero}, "sum(r1/result/count [= 412] + r2/result/count [= 300])"},
		{findings.Holds{E: "r1"}, "holds: read r1"},
		{findings.NonEmpty{E: "r1"}, "non-empty: read r1"},
		{findings.Ranked{E: "r1", Within: 3}, "first 3 of read r1"},
		{findings.MinSupport{N: a, AtLeast: zero}, "support: r1/result/count [= 412] >= zero"},
		{findings.TwoProp{}, "findings.TwoProp"},
		{findings.Compare{L: findings.Extrapolate{}, Op: findings.Eq, R: a}, "findings.Extrapolate [= ?]"},
	}
	for _, tt := range tests {
		if got := showClaim(tt.c, []findings.Evidence{ev1, ev2}); !strings.Contains(got, tt.want) {
			t.Errorf("%T: got %q, want it to contain %q", tt.c, got, tt.want)
		}
	}
}

func TestSentence(t *testing.T) {
	segs := findings.Rendered{Template: "agent.count", Slots: map[string]findings.Slot{
		"n":    {Unit: findings.UnitCount{Bare: true}, V: findings.NumInt(5), Operand: findings.Const{Name: "n_min", V: findings.NumInt(30)}},
		"what": {Unit: findings.UnitName{Kind: findings.NameType, Name: "Invoice"}},
	}}.Segments(findings.PlainNames{})
	if got := sentence(segs); got != "5 Invoice." {
		t.Fatalf("%q", got)
	}
}

func TestExcludedErrors(t *testing.T) {
	for _, e := range []Excluded{ExcludedAssistant, ExcludedOllama, ExcludedSlots} {
		if e.Error() == "" {
			t.Errorf("%q has no words", string(e))
		}
	}
}
