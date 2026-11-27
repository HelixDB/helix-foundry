package swarm

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// leadLike is a candidate with a proof of its own reads: claim c1 says the count of overdue invoices is above
// zero, which a replay answering zero contradicts.
func leadLike(t testing.TB, status string, count int) findings.Candidate {
	t.Helper()
	ev, err := findings.NewEvidence("e1", countRead(status), findings.AtLive{Stamp: stamp}, countAnswer(count), "/result/count")
	if err != nil {
		t.Fatal(err)
	}
	return findings.Candidate{Proof: findings.Proof{Evidence: []findings.Evidence{ev}, Claims: []findings.Named[findings.Claim]{
		{ID: "c1", V: findings.Compare{L: findings.Ref{E: "e1", Pointer: "/result/count"}, Op: findings.Gt, R: findings.Const{Name: "zero", V: findings.NumInt(0)}}},
	}}}
}

// leadWorld answers the leads' reads as they were, except those it is told have changed.
func leadWorld(changed map[string]int) *world {
	w := newWorld()
	for s, n := range changed {
		w.put(countRead(s), countAnswer(n))
	}
	return w
}

func TestRefuteLeads(t *testing.T) {
	leads := func(t testing.TB) []findings.Candidate {
		return []findings.Candidate{leadLike(t, "overdue", 412), leadLike(t, "open", 1200)}
	}
	tests := []struct {
		name    string
		steps   []step
		changed map[string]int
		want    []string // per lead: refuted, conceded, none
		bluffs  int
	}{
		{"a contradiction code verifies marks that lead only", []step{
			turn(100, 10, use("replay", `{"lead":"l1","evidence":"e1"}`)),
			turn(100, 10, use("contradicts", `{"lead":"l1","claim":"c1","replay":"r1"}`)),
			turn(100, 10, use("concede", `{}`)),
		}, map[string]int{"overdue": 0}, []string{"refuted", "conceded"}, 0},
		{"a bluff changes nothing", []step{
			turn(100, 10, use("replay", `{"lead":"l1","evidence":"e1"}`)),
			turn(100, 10, use("contradicts", `{"lead":"l1","claim":"c1","replay":"r1"}`)),
			turn(100, 10, use("concede", `{}`)),
		}, nil, []string{"conceded", "conceded"}, 1},
		{"a contradiction naming another lead's replay is refused", []step{
			turn(100, 10, use("replay", `{"lead":"l2","evidence":"e1"}`)),
			turn(100, 10, use("contradicts", `{"lead":"l1","claim":"c1","replay":"r1"}`)),
			turn(100, 10, use("concede", `{}`)),
		}, map[string]int{"open": 0}, []string{"conceded", "conceded"}, 0},
		{"malformed calls are the model's to correct", []step{
			turn(100, 10, use("replay", `{"lead":"l9","evidence":"e1"}`)),
			turn(100, 10, use("replay", `{"lead":"l1","evidence":"e9"}`)),
			turn(100, 10, use("replay", `{"lead":"x","evidence":"e1"}`)),
			turn(100, 10, use("replay", `{"lead":"l1"}`)),
			turn(100, 10, use("contradicts", `{"lead":"l1","claim":"c1","replay":"r77"}`)),
			turn(100, 10, use("contradicts", `{"lead":"l1","claim":"c1"}`)),
			turn(100, 10, use("shout", `{}`)),
			turn(100, 10, use("concede", `{}`)),
		}, nil, []string{"conceded", "conceded"}, 0},
		{"a refuter that never answers leaves the leads as they were", []step{turn(100, 10)}, nil, []string{"none", "none"}, 0},
		{"two contradictions of one lead keep the first", []step{
			turn(100, 10, use("replay", `{"lead":"l1","evidence":"e1"}`)),
			turn(100, 10, use("contradicts", `{"lead":"l1","claim":"c1","replay":"r1"}`)),
			turn(100, 10, use("contradicts", `{"lead":"l1","claim":"c1","replay":"r1"}`)),
			turn(100, 10, use("concede", `{}`)),
		}, map[string]int{"overdue": 0}, []string{"refuted", "conceded"}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			verify := &scripted{steps: tt.steps}
			env, ledger, _ := testEnv(leadWorld(tt.changed), nil, verify)
			old := leadRefuterLimits
			leadRefuterLimits.Calls = 12
			defer func() { leadRefuterLimits = old }()
			res, err := RefuteLeads(context.Background(), env, LeadRefuteIn{Leads: leads(t)})
			if err != nil {
				t.Fatal(err)
			}
			for i, w := range tt.want {
				var got string
				switch res.Outcomes[i].(type) {
				case findings.Refuted:
					got = "refuted"
				case findings.Conceded:
					got = "conceded"
				default:
					got = "none"
				}
				if got != w {
					t.Errorf("lead %d: %s, want %s", i+1, got, w)
				}
			}
			if res.Bluffs != tt.bluffs || res.End != EndDone {
				t.Errorf("bluffs %d end %s", res.Bluffs, res.End)
			}
			if len(ledger.settled) != ledger.calls || res.Spent != ledger.month.Hunt || ledger.month.Swarm != 0 {
				t.Errorf("settled %d of %d, spent %d, hunt %d, swarm %d", len(ledger.settled), ledger.calls, res.Spent, ledger.month.Hunt, ledger.month.Swarm)
			}
		})
	}
}

func TestRefuteLeadsNeverDropsOrOrdersALead(t *testing.T) {
	// whatever the refuter says, the result is one outcome per lead in the order given: nothing is removed
	// or reordered, and an outcome carries no score.
	in := []findings.Candidate{leadLike(t, "overdue", 412), leadLike(t, "open", 1200), leadLike(t, "overdue_before", 300)}
	verify := &scripted{steps: []step{
		turn(100, 10, use("replay", `{"lead":"l3","evidence":"e1"}`)),
		turn(100, 10, use("contradicts", `{"lead":"l3","claim":"c1","replay":"r1"}`)),
		turn(100, 10, use("concede", `{"drop":["l1"],"rank":["l3","l2","l1"]}`)),
		turn(100, 10, use("concede", `{}`)),
	}}
	env, _, _ := testEnv(leadWorld(map[string]int{"overdue_before": 0}), nil, verify)
	res, err := RefuteLeads(context.Background(), env, LeadRefuteIn{Leads: in})
	if err != nil || len(res.Outcomes) != 3 {
		t.Fatalf("%v %d", err, len(res.Outcomes))
	}
	if _, ok := res.Outcomes[2].(findings.Refuted); !ok {
		t.Fatalf("%T", res.Outcomes[2])
	}
}

func TestRefuteLeadsEmptyAndNoProvider(t *testing.T) {
	env, ledger, _ := testEnv(newWorld(), nil, concede())
	res, err := RefuteLeads(context.Background(), env, LeadRefuteIn{})
	if err != nil || len(res.Outcomes) != 0 || ledger.calls != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	env, _, _ = testEnv(newWorld(), nil, nil)
	if _, err := RefuteLeads(context.Background(), env, LeadRefuteIn{Leads: []findings.Candidate{leadLike(t, "open", 1)}}); err == nil {
		t.Fatal("no provider, no refuter")
	}
}

// firstReservation is how much the first model call of a run reserves: caps are chosen relative to it, so the
// tests do not depend on the length of a prompt.
func firstReservation(t testing.TB, run func(Ledger)) int64 {
	t.Helper()
	rec := &recordingLedger{}
	run(rec)
	if rec.first == 0 {
		t.Fatal("nothing reserved")
	}
	return rec.first
}

type recordingLedger struct{ first int64 }

func (r *recordingLedger) Reserve(_ context.Context, _ Component, micros int64) (Reservation, error) {
	if r.first == 0 {
		r.first = micros
	}
	return noRes{}, nil
}

type noRes struct{}

func (noRes) Settle(context.Context, int64) error { return nil }

func TestLeadRefuterBudget(t *testing.T) {
	leads := []findings.Candidate{leadLike(t, "overdue", 412)}
	run := func(l Ledger, caps Caps) LeadRefuteResult {
		env, _, _ := testEnv(leadWorld(nil), nil, &scripted{steps: []step{turn(100, 10, use("concede", `{}`))}})
		env.Ledger, env.Caps = l, caps
		res, err := RefuteLeads(context.Background(), env, LeadRefuteIn{Leads: leads})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	r := firstReservation(t, func(l Ledger) { run(l, Caps{}) })
	for _, tt := range []struct {
		name  string
		ledg  *memLedger
		caps  Caps
		want  Cap
		calls int
	}{
		{"its own cap", openLedger(), Caps{LeadRefuter: r - 1}, CapLeadRefuter, 0},
		{"the month", &memLedger{month: Month{Cap: r - 1}}, Caps{}, CapMonth, 0},
		{"the hunts' 60% share of the month", &memLedger{month: Month{Cap: r * 5 / 4}}, Caps{}, CapHuntShare, 0},
		{"enough of all three", &memLedger{month: Month{Cap: r * 2}}, Caps{LeadRefuter: r}, "", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			res := run(tt.ledg, tt.caps)
			if tt.want == "" {
				if res.End != EndDone || res.Starve != nil || tt.ledg.calls != tt.calls {
					t.Fatalf("%+v", res)
				}
				return
			}
			if res.End != EndStarved || res.Starve == nil || *res.Starve != (Starve{PartLeadRefuter, tt.want}) || tt.ledg.calls != 0 {
				t.Fatalf("end %s starve %v", res.End, res.Starve)
			}
			// starved: the leads stand as they were
			if _, ok := res.Outcomes[0].(findings.NotRefuted); !ok {
				t.Fatalf("%T", res.Outcomes[0])
			}
		})
	}
}

var _ = json.Marshal
