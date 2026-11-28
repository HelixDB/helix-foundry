package swarm

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func sig(family model.FindingFamily, identity string, magnitude float64) findings.Signal {
	return findings.Signal{Detector: findings.DetectorID(family), Family: family, Identities: []string{identity}, Magnitude: magnitude}
}

func scored(s ...findings.Signal) []Scored {
	out := make([]Scored, len(s))
	for i, x := range s {
		out[i] = Scored{Signal: x, Novelty: 1}
	}
	return out
}

func metricGoal(id string, query string) findings.Goal {
	return findings.Goal{ID: findings.GoalID(id), Status: findings.GoalActive, Kind: findings.Metric{Query: []byte(query), Pointer: "/count"}}
}

func lensNames(ls []Lens) []string {
	var out []string
	for _, l := range ls {
		out = append(out, l.Name)
	}
	return out
}

func TestRoute(t *testing.T) {
	invoiceGoal := metricGoal("g1", `{"start":{"type":"Invoice","where":[{"prop":"status","op":"=","value":"overdue"}]},"return":{"count":{}}}`)
	archived := invoiceGoal
	archived.Status = findings.GoalArchived
	tests := []struct {
		name  string
		in    []Scored
		goals []findings.Goal
		want  string
	}{
		{"nothing routes nothing", nil, []findings.Goal{invoiceGoal}, ""},
		{"a risk family goes to risk", scored(sig(model.FamilyBreaks, "breaks|Ticket|c", 1)), nil, "risk"},
		{"anomaly", scored(sig(model.FamilyOutlier, "spread|Plan|discount|x", 1)), nil, "anomaly"},
		{"opportunity", scored(sig(model.FamilyMix, "values|Account|segment", 1)), nil, "opportunity"},
		{"a family nobody routes reaches no lens", scored(sig(model.FamilyVolume, "count|Account", 1), sig(model.FamilyLongTrend, "series|Account", 1)), nil, ""},
		{"a goal lens takes the signals touching its metric", scored(sig(model.FamilyVolume, "count|Invoice", 1)), []findings.Goal{invoiceGoal}, "goal:g1"},
		{"by a prop as well as a type", scored(sig(model.FamilyVolume, "values|Other|status", 1)), []findings.Goal{invoiceGoal}, "goal:g1"},
		{"a signal reaches every lens it fits", scored(sig(model.FamilyBreaks, "breaks|Invoice|c", 1)), []findings.Goal{invoiceGoal}, "goal:g1 risk"},
		{"a goal nothing touches has no lens", scored(sig(model.FamilyBreaks, "breaks|Ticket|c", 1)), []findings.Goal{invoiceGoal}, "risk"},
		{"a segmented window names its type and prop, as written", scored(sig(model.FamilySegmentTrend, "segmented|window%7CInvoice%7Cissued_on|status|overdue", 1)), []findings.Goal{invoiceGoal}, "goal:g1 anomaly"},
		{"a link path names its type", scored(sig(model.FamilyConcentration, "share|Account|amount_usd|invoice_for:out:Invoice|entity", 1)), []findings.Goal{invoiceGoal}, "goal:g1 opportunity"},
		{"a segment's value is data, never a name", scored(sig(model.FamilySegmentTrend, "segmented|window%7COther%7Cissued_on|kind|Invoice", 1)), []findings.Goal{invoiceGoal}, "anomaly"},
		{"a malformed segmented key names nothing", scored(sig(model.FamilySegmentTrend, "segmented|window%7CInvoice%7Cissued_on|status", 1)), []findings.Goal{invoiceGoal}, "anomaly"},
		{"a type's name inside another name is not it", scored(sig(model.FamilyVolume, "count|InvoiceLine", 1)), []findings.Goal{invoiceGoal}, ""},
		{"an archived goal has none", scored(sig(model.FamilyVolume, "count|Invoice", 1)), []findings.Goal{archived}, ""},
		{"an unmeasured goal and a hunt have none", scored(sig(model.FamilyVolume, "count|Invoice", 1)), []findings.Goal{{ID: "u", Status: findings.GoalActive, Kind: findings.Unmeasured{}}, {ID: "h", Status: findings.GoalActive, Kind: findings.Hunt{}}}, ""},
		{"every lens at once", scored(sig(model.FamilyBreaks, "breaks|A|c", 1), sig(model.FamilyTrend, "window|B|d|0|30", 1), sig(model.FamilyHub, "degree|C|l|in|D", 1)), nil, "risk anomaly opportunity"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := strings.Join(lensNames(Route(tt.in, tt.goals)), " "); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// The sample company's at-risk renewals goal and the signals the live run found on Subscription: one a segmented
// window, one a link path.
func TestRouteTheRenewalsGoal(t *testing.T) {
	g := metricGoal("renewals", `{"start":{"type":"Subscription"},"filters":[{"at":0,"holds":"renewal_due"}],"return":{"count":{"distinct_at":0}}}`)
	in := scored(
		sig(model.FamilySegmentTrend, "segmented|window%7CSubscription%7Cended_on|status|canceled", 1),
		sig(model.FamilySegmentTrend, "segmented|window%7CSubscription%7Cended_on|cancel_reason|Switched to a competitor", 1),
		sig(model.FamilyConcentration, "share|Invoice|amount_usd|invoice_for:out:Subscription|entity", 1),
		sig(model.FamilyBreaks, "breaks|Ticket|ticket_closed_after_opened", 1))
	ls := Route(in, []findings.Goal{g})
	if got := strings.Join(lensNames(ls), " "); got != "goal:renewals risk anomaly opportunity" || len(ls[0].Signals) != 3 {
		t.Fatalf("lenses %q, %d signals in the goal lens", got, len(ls[0].Signals))
	}
}

func TestRouteBounds(t *testing.T) {
	var in []Scored
	for i := range 8 {
		in = append(in, Scored{Signal: sig(model.FamilyBreaks, fmt.Sprintf("breaks|T%d|c", i), float64(i)), Novelty: float64(i%2) * 0.5})
	}
	ls := Route(in, nil)
	if len(ls) != 1 || len(ls[0].Signals) != MaxSignals {
		t.Fatalf("lenses %v", lensNames(ls))
	}
	// the most novel first, then the largest, then by id
	want := []string{"breaks|T7|c", "breaks|T5|c", "breaks|T3|c"}
	for i, s := range ls[0].Signals {
		if s.Identities[0] != want[i] {
			t.Fatalf("signal %d is %s, want %s", i, s.Identities[0], want[i])
		}
	}
	// at most three goal lenses and six agents
	var goals []findings.Goal
	var sigs []Scored
	for i := range 5 {
		goals = append(goals, metricGoal(fmt.Sprintf("g%d", i), fmt.Sprintf(`{"start":{"type":"T%d"}}`, i)))
		sigs = append(sigs, Scored{Signal: sig(model.FamilyVolume, fmt.Sprintf("count|T%d", i), 1), Novelty: 1})
	}
	sigs = append(sigs, scored(sig(model.FamilyBreaks, "breaks|A|c", 1), sig(model.FamilyTrend, "window|B|d|0|30", 1), sig(model.FamilyHub, "degree|C|l|in|D", 1))...)
	ls = Route(sigs, goals)
	if len(ls) != MaxAgents || ls[0].Name != "goal:g0" || ls[2].Name != "goal:g2" || ls[3].Name != "risk" {
		t.Fatalf("%v", lensNames(ls))
	}
}

func TestTriggered(t *testing.T) {
	s := sig(model.FamilyBreaks, "breaks|T|c", 1)
	for name, c := range map[string]struct {
		in   []Scored
		want bool
	}{
		"none":             {nil, false},
		"stale news":       {[]Scored{{s, 0.2}, {s, 0.59}}, false},
		"one novel signal": {[]Scored{{s, 0.2}, {s, 0.6}}, true},
		"a resurfaced one": {[]Scored{{s, 1}}, true},
	} {
		if got := Triggered(c.in); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestAllowed(t *testing.T) {
	tests := []struct {
		name string
		r    ai.Resolved
		want Excluded
	}{
		{"claude", ai.Resolved{Settings: ai.Settings{Provider: ai.Anthropic{}}}, ""},
		{"an unchecked setting runs", ai.Resolved{Settings: ai.Settings{Provider: ai.OpenAI{}}, Report: ai.ProbeReport{Assistant: ai.AssistantUnchecked}}, ""},
		{"a passed check runs", ai.Resolved{Settings: ai.Settings{Provider: ai.OpenAI{}}, Report: ai.ProbeReport{Assistant: ai.AssistantPassed}}, ""},
		{"a failed tool check", ai.Resolved{Settings: ai.Settings{Provider: ai.Anthropic{}}, Report: ai.ProbeReport{Assistant: ai.AssistantNoToolCall}}, ExcludedAssistant},
		{"a refused key", ai.Resolved{Settings: ai.Settings{Provider: ai.Anthropic{}}, Report: ai.ProbeReport{Assistant: ai.AssistantAuth}}, ExcludedAssistant},
		{"ollama", ai.Resolved{Settings: ai.Settings{Provider: ai.Ollama{BaseURL: "http://x"}}}, ExcludedOllama},
		{"a server of one", ai.Resolved{Settings: ai.Settings{Provider: ai.Compatible{MaxCallsInFlight: 1}}}, ExcludedSlots},
		{"a server of two", ai.Resolved{Settings: ai.Settings{Provider: ai.Compatible{MaxCallsInFlight: 2}}}, ExcludedSlots},
		{"a server of three", ai.Resolved{Settings: ai.Settings{Provider: ai.Compatible{MaxCallsInFlight: 3}}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Allowed(tt.r)
			var ex Excluded
			switch {
			case tt.want == "" && err != nil:
				t.Fatalf("excluded: %v", err)
			case tt.want != "" && (!errors.As(err, &ex) || ex != tt.want):
				t.Fatalf("got %v, want %q", err, tt.want)
			}
		})
	}
}
