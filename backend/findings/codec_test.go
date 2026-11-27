package findings

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func TestProofAndBodyRoundTrip(t *testing.T) {
	longC := func(t *testing.T) (Candidate, Run) {
		f, _ := longFixture(60, func(i int) float64 { return 40 * (1 + 0.25*float64(i)/12) * seasonal(i) })
		out := Detect(f.in())
		s := signalByFamily(t, out, model.FamilyLongTrend, model.FindingInsight)
		r := f.run()
		r.Tests = out.Tests
		return s.Candidate(), r
	}
	for name, build := range map[string]func(*testing.T) (Candidate, Run){
		"a detector change": volumeCase, "a decision": decisionCase, "an emerging pattern": emergingCase,
		"a lead": leadCase, "a watch": watchCase, "a long trend": longC,
	} {
		t.Run(name, func(t *testing.T) {
			c, r := build(t)
			raw, err := MarshalProof(c.Proof)
			require.NoError(t, err)
			back, err := ParseProof(raw)
			require.NoError(t, err)
			again, err := MarshalProof(back)
			require.NoError(t, err)
			require.JSONEq(t, string(raw), string(again))
			// a stored proof is as good as the one it was made from
			c2 := c
			c2.Proof = back
			require.IsType(t, Verified{}, Gate(c2, r), name)
			if _, isLead := c.Body.(Lead); isLead {
				return
			}
			body, err := MarshalBody(c.Body)
			require.NoError(t, err)
			b2, err := ParseBody(body)
			require.NoError(t, err)
			body2, err := MarshalBody(b2)
			require.NoError(t, err)
			require.JSONEq(t, string(body), string(body2))
		})
	}
	c, _ := leadCase(t)
	body, err := MarshalBody(c.Body)
	require.NoError(t, err)
	b2, err := ParseBody(body)
	require.NoError(t, err)
	require.Equal(t, c.Body, b2)
	d, _ := decisionCase(t)
	body, _ = MarshalBody(d.Body)
	b3, err := ParseBody(body)
	require.NoError(t, err)
	require.Len(t, b3.(Decision).Flips, 2)
	require.Equal(t, d.Body.(Decision).Action, b3.(Decision).Action)
	// every operand and claim variant survives
	ops := []Operand{
		Ref{"e", "/p"}, Const{"zero", NumInt(0)}, Const{"p", OnDay(MustDay("2024-01-01"))}, Const{"l", Label{"x"}},
		Ratio{Ref{"a", "/p"}, Ref{"b", "/p"}}, Diff{Ref{"a", "/p"}, Ref{"b", "/p"}}, RelChange{Ref{"a", "/p"}, Ref{"b", "/p"}},
		Abs{Ref{"a", "/p"}}, Max{Ref{"a", "/p"}, Ref{"b", "/p"}}, Sqrt{Ref{"a", "/p"}}, Mul{Ref{"a", "/p"}, Ref{"b", "/p"}},
		Extrapolate{[]Operand{Ref{"a", "/p"}}}, Dispersion{[]Operand{Ref{"a", "/p"}}}, Sum{[]Operand{Ref{"a", "/p"}}},
		DaysBetween{Ref{"a", "/p"}, Ref{"b", "/p"}}, Latest{[]Ref{{"a", "/p"}, {"b", "/q"}}},
		LongStat{Series: FromShare{FromAnswer{E: "a", Pointer: "/g", Bulk: &BulkSource{"v", "c"}}, FromHistory{"h"}}, Cadence: Quarterly, Stat: StatAnnual},
		Project{Series: FromHistory{"h"}, At: today}, PointCount{FromHistory{"h"}}, HistStat{E: "h", Since: &today, Stat: HSMean}, HistStat{E: "h", Stat: HSCount},
	}
	for _, o := range ops {
		raw, err := json.Marshal(encOperand(o))
		require.NoError(t, err)
		back, err := decOperand(raw)
		require.NoError(t, err)
		require.Equal(t, o, back)
	}
	k := Const{"n", NumInt(3)}
	claims := []Claim{
		Compare{k, Ge, k}, Holds{"e"}, NonEmpty{"e"}, Ranked{"e", EntityRef{"A", "a"}, 3}, MinSupport{k, k},
		ZScore{k, k, k, k, k, k, k}, CountZ{k, k, k, k}, TwoProp{k, k, k, k, k, k}, Outlier{"e", 2, k, k, k},
		Trend{Series: FromHistory{"h"}, Test: KendallTest{true}, Dir: model.DirUp, Alpha: k, Since: &today},
		Trend{Series: FromHistory{"h"}, Test: StepTest{}, Dir: model.DirDown, Alpha: k},
		Trend{Series: FromHistory{"h"}, Test: LongTest{Monthly, ExpectStepping}, Dir: model.DirDown, Alpha: k},
		Trend{Series: FromHistory{"h"}, Test: Shift{model.HypLevel{Median: 0.5, N: 12}}, Dir: model.DirDown, Alpha: k},
	}
	for _, cl := range claims {
		raw, err := json.Marshal(encClaim(cl))
		require.NoError(t, err)
		back, err := decClaim(raw)
		require.NoError(t, err)
		require.Equal(t, cl, back)
	}
	for _, u := range []Unit{UnitCount{"T", true}, UnitMoney{"T", "p"}, UnitPercent{}, UnitPoints{}, UnitDays{}, UnitDate{}, UnitTimes{}, UnitNumber{}, UnitEntity{"T", "i"}, UnitSource{"s"}, UnitLabel{}, UnitName{NameType, "T", "n"}} {
		raw, _ := json.Marshal(encUnit(u))
		back, err := decUnit(raw)
		require.NoError(t, err)
		require.Equal(t, u, back)
	}
	for _, r := range []Removal{RemoveFact{"l", EntityRef{"A", "a"}, EntityRef{"B", "b"}}, UnsetProp{EntityRef{"A", "a"}, "p"}} {
		raw, _ := json.Marshal(encRemoval(r))
		back, err := decRemoval(raw)
		require.NoError(t, err)
		require.Equal(t, r, back)
	}
	for _, b := range []Body{Insight{[]ClaimID{"c1"}}, Change{"e1", "e2", model.DirUp, []ClaimID{"c1"}}, Emerging{[]ClaimID{"c1"}, today, 9, model.DirDown}} {
		raw, err := MarshalBody(b)
		require.NoError(t, err)
		back, err := ParseBody(raw)
		require.NoError(t, err)
		require.Equal(t, b, back)
	}
}

func TestCodecRefusesWhatIsNotOurs(t *testing.T) {
	for name, raw := range map[string]string{
		"not json":              `{`,
		"no kind":               `{"x":1}`,
		"an unknown claim":      `{"evidence":[],"claims":[{"id":"c1","claim":{"k":"made_up"}}],"text":{"template":"","slots":{}}}`,
		"an unknown operand":    `{"evidence":[],"claims":[{"id":"c1","claim":{"k":"compare","l":{"k":"made_up"},"op":">","r":{"k":"const","name":"zero","v":{"k":"num","v":"0"}}}}],"text":{"template":"","slots":{}}}`,
		"an unknown comparison": `{"evidence":[],"claims":[{"id":"c1","claim":{"k":"compare","l":{"k":"const","name":"zero","v":{"k":"num","v":"0"}},"op":"~","r":{"k":"const","name":"zero","v":{"k":"num","v":"0"}}}}],"text":{"template":"","slots":{}}}`,
		"a dangling claim":      `{"evidence":[],"claims":[{"id":"c1","claim":{"k":"non_empty","e":"nowhere"}}],"text":{"template":"","slots":{}}}`,
		"a bad number":          `{"evidence":[],"claims":[{"id":"c1","claim":{"k":"min_support","n":{"k":"const","name":"n","v":{"k":"num","v":"abc"}},"at_least":{"k":"const","name":"n","v":{"k":"num","v":"1"}}}}],"text":{"template":"","slots":{}}}`,
		"a bad evidence":        `{"evidence":[{"id":"e1"}],"claims":[],"text":{"template":"","slots":{}}}`,
		"a forged hash":         `{"evidence":[{"id":"e1","read":{},"at":{"k":"history","series":"s","from":1,"to":2},"answer":{"kind":"history","points":[]},"resolved":{},"hash":"nope","unfilled":false}],"claims":[],"text":{"template":"","slots":{}}}`,
		"a bad unit":            `{"evidence":[],"claims":[],"text":{"template":"agent.count","slots":{"n":{"operand":null,"unit":{"k":"made_up"},"v":null}}}}`,
		"a bad direction":       `{"evidence":[],"claims":[{"id":"c1","claim":{"k":"trend","series":{"k":"history","e":"h"},"test":{"k":"step"},"dir":"sideways","alpha":null,"since":null}}],"text":{"template":"","slots":{}}}`,
		"a bad series":          `{"evidence":[],"claims":[{"id":"c1","claim":{"k":"trend","series":{"k":"made_up"},"test":{"k":"step"},"dir":"up","alpha":null,"since":null}}],"text":{"template":"","slots":{}}}`,
		"a bad test":            `{"evidence":[],"claims":[{"id":"c1","claim":{"k":"trend","series":{"k":"history","e":"h"},"test":{"k":"made_up"},"dir":"up","alpha":null,"since":null}}],"text":{"template":"","slots":{}}}`,
		"a short operand list":  `{"evidence":[],"claims":[{"id":"c1","claim":{"k":"z","ops":[]}}],"text":{"template":"","slots":{}}}`,
	} {
		_, err := ParseProof([]byte(raw))
		require.Error(t, err, name)
	}
	for name, raw := range map[string]string{
		"an unknown body": `{"k":"made_up"}`, "a bad decision": `{"k":"decision","action":5}`, "a bad flip": `{"k":"decision","action":{"kind":"fix","targets":[]},"options":[],"goal":"g","rests_on":[],"flips":[{"k":"made_up"}],"tradeoff":""}`,
		"a bad removal":   `{"k":"decision","action":{"kind":"fix","targets":[]},"options":[],"goal":"g","rests_on":[],"flips":[{"k":"removal","change":{"k":"made_up"},"impact":"i","pred":"p"}],"tradeoff":""}`,
		"a missing field": `{"k":"change","before":"e1"}`, "not json": `{`,
	} {
		_, err := ParseBody([]byte(raw))
		require.Error(t, err, name)
	}
	_, err := MarshalBody(nil)
	require.Error(t, err)
	require.Panics(t, func() { encOperand(badOperand{}) })
}

type badOperand struct{}

func (badOperand) operand() {}
