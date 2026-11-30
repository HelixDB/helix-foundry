package findings

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A lead whose match rests on a property that documents state alone is held to 0.7 like one whose success does,
// and the gate derives that again from the proof.

const matchCiteRead = `{"evidence":{"entity":{"id":"c1","type":"Company"},"prop":"sector"}}`

// matchCited makes the match cite's answer the run's and the derivation's, with the other outcomes as they are.
func (lf *leadFixture) matchCited(t *testing.T, answer string) Candidate {
	t.Helper()
	lf.run.Answers[keyOf(t, matchCiteRead)] = json.RawMessage(answer)
	in := lf.input()
	in.Outcomes["cite:thesis:sector"] = Answered{Answer: json.RawMessage(answer)}
	d, err := lf.crit.Derive(in)
	require.NoError(t, err)
	require.NotNil(t, d.Candidate)
	return *d.Candidate
}

func TestLeadMatchCite(t *testing.T) {
	t.Run("the derivation names the read that cites the property the match filters on", func(t *testing.T) {
		d := newLeadFixture(t, "c1", "acme.io").derive(t)
		require.Len(t, d.MatchCites, 1)
		require.Equal(t, EvidenceID("cite:thesis:sector"), d.MatchCites[0].ID)
		require.JSONEq(t, matchCiteRead, string(d.MatchCites[0].Read))
		require.False(t, d.Candidate.Facts.DocsOnly, "no answer yet")
	})

	t.Run("a prop no extraction states is not asked for, and the match is not documents only", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		for name, tc := range map[string]struct {
			stated Stated
			cites  int
		}{
			"nothing known":                  {nil, 1},
			"the prop is stated":             {Stated{"Company": {"sector": true}}, 1},
			"every prop of the type":         {Stated{"Company": {"*": true}}, 1},
			"another prop of the type":       {Stated{"Company": {"memo_summary": true}}, 0},
			"another type":                   {Stated{"Deal": {"*": true}}, 0},
			"an extraction that states none": {Stated{}, 0},
		} {
			in := lf.input()
			in.Stated = tc.stated
			d, err := lf.crit.Derive(in)
			require.NoError(t, err, name)
			require.Len(t, d.MatchCites, tc.cites, name)
			require.False(t, d.Candidate.Facts.DocsOnly, name)
		}
		// the same candidate, with or without the read: the gate derives it from the proof alone
		in := lf.input()
		in.Stated = Stated{}
		d, err := lf.crit.Derive(in)
		require.NoError(t, err)
		_, ok := Gate(*d.Candidate, lf.run).(Verified)
		require.True(t, ok)
	})

	t.Run("a match stated by documents alone holds the lead to 0.7", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		c := lf.matchCited(t, quoteOnly)
		require.True(t, slicesHaveID(c.Proof.Evidence, "cite:thesis:sector"))
		require.Contains(t, jsonStrings(c.Context), matchCiteRead)
		require.True(t, c.Facts.DocsOnly)
		require.InDelta(t, 0.7, Score(c, ScoreCtx{}).Confidence, 1e-9)
		v, ok := Gate(c, lf.run).(Verified)
		require.True(t, ok, "%+v", Gate(c, lf.run))
		require.Contains(t, v.ReadKeys, keyOf(t, matchCiteRead))
	})

	t.Run("a property a table states as well is cited, but not documents only", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		c := lf.matchCited(t, rowAndDoc)
		require.True(t, slicesHaveID(c.Proof.Evidence, "cite:thesis:sector"))
		require.False(t, c.Facts.DocsOnly)
		_, ok := Gate(c, lf.run).(Verified)
		require.True(t, ok)
	})

	t.Run("a table's answer is no cite", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		c := lf.matchCited(t, rowOnly)
		require.False(t, slicesHaveID(c.Proof.Evidence, "cite:thesis:sector"))
		require.False(t, c.Facts.DocsOnly)
	})

	t.Run("one match criterion on a table's step leaves the match not documents only", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(vcCriteriaJSON()), &m))
		var viaDeal any
		require.NoError(t, json.Unmarshal([]byte(rowsQuery(`{"type":"Company","where":[],"ids":null,"text":null}`,
			`[{"via":"deal_for","dir":"in","to":"Deal","where":[{"prop":"status","op":"=","value":"passed"}]}]`,
			`[{"at":0,"prop":null},{"at":1,"prop":"sourced_on"}]`, 1, "sourced_on")), &viaDeal))
		m["match"] = append(m["match"].([]any), map[string]any{"name": "dealt", "any": []any{viaDeal}})
		raw, err := json.Marshal(m)
		require.NoError(t, err)
		lf.crit, err = ParseCriteria(raw)
		require.NoError(t, err)
		lf.goal.Kind = Hunt{Criteria: lf.crit, Rev: 3}
		lf.run.Goals["g1"] = lf.goal
		lf.answers["dealt.0"] = rowsAnswer(1, row(entityCell("Company", "c1"), `"2024-01-01"`))
		lf.record()
		c := lf.matchCited(t, quoteOnly)
		require.False(t, c.Facts.DocsOnly)
	})

	t.Run("what the caller set is never cleared", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		in := lf.input()
		in.Facts.DocsOnly = true
		d, err := lf.crit.Derive(in)
		require.NoError(t, err)
		require.True(t, d.Candidate.Facts.DocsOnly)
	})
}

// A cite whose read came back unanswered leaves it unknown whether documents alone state the property: the derivation
// has no verdict on the lead (the caller reads again next run), where it used to score it as a table-stated one.
func TestLeadWithAnUnansweredCiteIsUndecided(t *testing.T) {
	for name, tc := range map[string]struct {
		fixture func(t *testing.T) *leadFixture
		id      EvidenceID
	}{
		"match cite":   {func(t *testing.T) *leadFixture { return newLeadFixture(t, "c1", "acme.io") }, "cite:thesis:sector"},
		"success cite": {pressFixture, CiteID},
	} {
		for out, o := range map[string]Outcome{
			"failed":   Failed{Code: "budget"},
			"unfilled": Answered{Answer: json.RawMessage(quoteOnly), Unfilled: true},
		} {
			t.Run(name+" "+out, func(t *testing.T) {
				lf := tc.fixture(t)
				in := lf.input()
				in.Outcomes[tc.id] = o
				d, err := lf.crit.Derive(in)
				require.NoError(t, err)
				require.Nil(t, d.Candidate)
				require.Equal(t, []EvidenceID{tc.id}, d.Undecided)
			})
		}
	}
	t.Run("a cite not asked yet is no verdict against the lead", func(t *testing.T) {
		d := newLeadFixture(t, "c1", "acme.io").derive(t)
		require.NotNil(t, d.Candidate)
		require.Empty(t, d.Undecided)
	})
}

func TestGateChecksDocsOnlyAgainstTheCites(t *testing.T) {
	gate := func(t *testing.T, edit func(lf *leadFixture, c *Candidate)) Verdict {
		lf := newLeadFixture(t, "c1", "acme.io")
		c := clone(t, lf.matchCited(t, quoteOnly))
		edit(lf, &c)
		return Gate(c, lf.run)
	}
	for name, tc := range map[string]struct {
		edit func(lf *leadFixture, c *Candidate)
		ok   bool
	}{
		"as the cites say": {func(*leadFixture, *Candidate) {}, true},
		"claimed for a lead whose cites say no": {func(lf *leadFixture, c *Candidate) {
			lf.run.Answers[keyOf(t, matchCiteRead)] = json.RawMessage(rowAndDoc)
			*c = clone(t, lf.matchCited(t, rowAndDoc))
			c.Facts.DocsOnly = true
		}, false},
		"denied for a lead whose cites say yes": {func(lf *leadFixture, c *Candidate) { c.Facts.DocsOnly = false }, false},
		"left out with the facts":               {func(lf *leadFixture, c *Candidate) { c.Facts = nil }, false},
		"claimed with no cite at all": {func(lf *leadFixture, c *Candidate) {
			delete(lf.run.Answers, keyOf(t, matchCiteRead))
			*c = clone(t, lf.lead(t))
			c.Facts.DocsOnly = true
		}, false},
		"a cite of a property the match does not filter on": {func(lf *leadFixture, c *Candidate) {
			read := `{"evidence":{"entity":{"id":"c1","type":"Company"},"prop":"stage"}}`
			i := len(c.Proof.Evidence) - 1
			ev, err := NewEvidence("cite:thesis:sector", json.RawMessage(read), c.Proof.Evidence[i].At, json.RawMessage(quoteOnly))
			require.NoError(t, err)
			c.Proof.Evidence[i] = ev
			c.Context[len(c.Context)-1] = json.RawMessage(read)
			lf.run.Answers[keyOf(t, read)] = json.RawMessage(quoteOnly)
		}, false},
		"a quote the engine did not give": {func(lf *leadFixture, c *Candidate) {
			i := len(c.Proof.Evidence) - 1
			setAnswer(t, &c.Proof.Evidence[i], json.RawMessage(strings.Replace(quoteOnly, "$22M", "$99M", 1)))
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			got := gate(t, tc.edit)
			if tc.ok {
				_, ok := got.(Verified)
				require.True(t, ok, "%+v", got)
				return
			}
			r, ok := got.(Rejected)
			require.True(t, ok, "%+v", got)
			require.Contains(t, []Reason{OffCriteria, NotReproducible}, r.Reason, r.Detail)
		})
	}
}
