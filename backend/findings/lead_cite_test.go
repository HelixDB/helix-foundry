package findings

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A lead whose success is dated by a property documents state (a press round) cites the words of the document
// that states it, by a read the criteria and the success reads' own answers make.

const (
	citeRead = `{"evidence":{"entity":{"id":"c1","type":"Company"},"prop":"press_round_on"}}`

	quoteOnly = `{"kind":"evidence","items":[{"kind":"quote","doc_id":"d1","section":0,"start":4,"end":30,"quote":"closed a $22M Series B","confidence":0.9}]}`
	rowAndDoc = `{"kind":"evidence","items":[{"kind":"row","source":"s1","mapping":"m","row_key":"r1","confidence":1},` +
		`{"kind":"quote","doc_id":"d1","section":0,"start":4,"end":30,"quote":"closed a $22M Series B","confidence":0.9}]}`
	rowOnly = `{"kind":"evidence","items":[{"kind":"row","source":"s1","mapping":"m","row_key":"r1","confidence":1}]}`
)

// pressFixture is the VC lead whose success has a table branch (no round) and a press branch (a round on 2025-01-15).
func pressFixture(t *testing.T) *leadFixture {
	t.Helper()
	lf := newLeadFixture(t, "c1", "acme.io")
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(vcCriteriaJSON()), &m))
	success := m["alternatives"].([]any)[0].(map[string]any)["success"].(map[string]any)
	var press any
	require.NoError(t, json.Unmarshal([]byte(rowsQuery(`{"type":"Company","where":[{"prop":"press_round_usd","op":">=","value":5000000}],"ids":null,"text":null}`,
		`[]`, `[{"at":0,"prop":null},{"at":0,"prop":"press_round_on"}]`, 0, "press_round_on")), &press))
	success["any"] = append(success["any"].([]any), press)
	raw, err := json.Marshal(m)
	require.NoError(t, err)
	lf.crit, err = ParseCriteria(raw)
	require.NoError(t, err)
	lf.goal.Kind = Hunt{Criteria: lf.crit, Rev: 3}
	lf.run.Goals["g1"] = lf.goal
	schema := vcSchema()
	schema.Types["Company"].Props["press_round_on"], schema.Types["Company"].Props["press_round_usd"] = PropDate, PropNumber
	lf.run.Schema = schema
	lf.answers["later_round.0"] = rowsAnswer(0)
	lf.answers["later_round.1"] = rowsAnswer(1, row(entityCell("Company", "c1"), `"2025-01-15"`))
	lf.record()
	return lf
}

// cited makes the cite's answer the run's and the derivation's.
func (lf *leadFixture) cited(t *testing.T, answer string) Candidate {
	t.Helper()
	key, err := ReadKey(json.RawMessage(citeRead))
	require.NoError(t, err)
	lf.run.Answers[key] = json.RawMessage(answer)
	in := lf.input()
	in.Outcomes[CiteID] = Answered{Answer: json.RawMessage(answer)}
	d, err := lf.crit.Derive(in)
	require.NoError(t, err)
	require.NotNil(t, d.Candidate)
	return *d.Candidate
}

func TestLeadCite(t *testing.T) {
	t.Run("the derivation names the read that cites the latest success date", func(t *testing.T) {
		d := pressFixture(t).derive(t)
		require.JSONEq(t, citeRead, string(d.Cite))
		require.False(t, slicesHaveID(d.Candidate.Proof.Evidence, CiteID), "no answer yet, so no cite")
		require.False(t, d.Candidate.Facts.DocsOnly)
	})

	t.Run("a document's quote is the lead's cite, and a lead resting on documents alone is held to 0.7", func(t *testing.T) {
		lf := pressFixture(t)
		c := lf.cited(t, quoteOnly)
		require.True(t, slicesHaveID(c.Proof.Evidence, CiteID))
		require.JSONEq(t, citeRead, string(c.Proof.Evidence[len(c.Proof.Evidence)-1].Read))
		require.Contains(t, jsonStrings(c.Context), citeRead, "admit checks the cite as it checks every read")
		require.True(t, c.Facts.DocsOnly)
		require.InDelta(t, 0.7, Score(c, ScoreCtx{}).Confidence, 1e-9)
		v, ok := Gate(c, lf.run).(Verified)
		require.True(t, ok, "%+v", Gate(c, lf.run))
		require.Contains(t, v.ReadKeys, keyOf(t, citeRead))
	})

	t.Run("a property a table states as well is cited, but not documents only", func(t *testing.T) {
		lf := pressFixture(t)
		c := lf.cited(t, rowAndDoc)
		require.True(t, slicesHaveID(c.Proof.Evidence, CiteID))
		require.False(t, c.Facts.DocsOnly)
		require.InDelta(t, 1, Score(c, ScoreCtx{}).Confidence, 1e-9)
		_, ok := Gate(c, lf.run).(Verified)
		require.True(t, ok)
	})

	t.Run("an answer with no quote is no cite", func(t *testing.T) {
		lf := pressFixture(t)
		c := lf.cited(t, rowOnly)
		require.False(t, slicesHaveID(c.Proof.Evidence, CiteID))
		require.False(t, c.Facts.DocsOnly)
		_, ok := Gate(c, lf.run).(Verified)
		require.True(t, ok)
	})

	t.Run("a success dated by a row of another entity has no cite", func(t *testing.T) {
		d := newLeadFixture(t, "c1", "acme.io").derive(t)
		require.Nil(t, d.Cite)
	})

	t.Run("the latest branch decides: a later table round is not cited", func(t *testing.T) {
		lf := pressFixture(t)
		lf.answers["later_round.0"] = rowsAnswer(1, row(entityCell("Company", "c1"), `"2025-03-01"`))
		require.Nil(t, lf.derive(t).Cite)
	})

	t.Run("a lead with no success has no cite", func(t *testing.T) {
		lf := pressFixture(t)
		b := lf.derive(t).Candidate.Body.(Lead)
		b.Success = nil
		_, ok := lf.crit.CiteRead(b, nil)
		require.False(t, ok)
		b.Success, b.Alt = new(ClaimID), 9
		_, ok = lf.crit.CiteRead(b, nil)
		require.False(t, ok, "an alternative the criteria lack")
	})

	t.Run("a success date no answer resolved has no cite", func(t *testing.T) {
		lf := pressFixture(t)
		b := lf.derive(t).Candidate.Body.(Lead)
		ev := lf.derive(t).Candidate.Proof.Evidence
		for i := range ev {
			if ev[i].ID == "later_round.1" {
				ev[i].Resolved = map[string]Value{"/result/rows/0/cells/9": Period{}}
			}
		}
		_, ok := lf.crit.CiteRead(b, ev)
		require.False(t, ok)
	})
}

func TestGateRefusesAForgedCite(t *testing.T) {
	forged := func(t *testing.T, edit func(lf *leadFixture, c *Candidate)) Verdict {
		lf := pressFixture(t)
		c := clone(t, lf.cited(t, quoteOnly))
		edit(lf, &c)
		return Gate(c, lf.run)
	}
	reads := func(read string) func(lf *leadFixture, c *Candidate) {
		return func(lf *leadFixture, c *Candidate) {
			i := len(c.Proof.Evidence) - 1
			ev, err := NewEvidence(CiteID, json.RawMessage(read), c.Proof.Evidence[i].At, json.RawMessage(quoteOnly))
			require.NoError(t, err)
			c.Proof.Evidence[i] = ev
			lf.run.Answers[keyOf(t, read)] = json.RawMessage(quoteOnly)
		}
	}
	for name, tc := range map[string]struct {
		edit func(lf *leadFixture, c *Candidate)
		want Reason
	}{
		"another property of the subject": {reads(`{"evidence":{"entity":{"id":"c1","type":"Company"},"prop":"press_round_usd"}}`), OffCriteria},
		"the subject's whole evidence":    {reads(`{"evidence":{"entity":{"id":"c1","type":"Company"}}}`), OffCriteria},
		"another entity":                  {reads(`{"evidence":{"entity":{"id":"c2","type":"Company"},"prop":"press_round_on"}}`), OffCriteria},
		"a quote the engine did not give": {func(lf *leadFixture, c *Candidate) {
			i := len(c.Proof.Evidence) - 1
			setAnswer(t, &c.Proof.Evidence[i], json.RawMessage(strings.Replace(quoteOnly, "$22M", "$99M", 1)))
		}, NotReproducible},
		"a cite the run never read": {func(lf *leadFixture, c *Candidate) { delete(lf.run.Answers, keyOf(t, citeRead)) }, NotReproducible},
		"a second cite": {func(lf *leadFixture, c *Candidate) {
			c.Proof.Evidence = append(c.Proof.Evidence, c.Proof.Evidence[len(c.Proof.Evidence)-1])
			c.Proof.Evidence[len(c.Proof.Evidence)-1].ID = "cite2"
		}, OffCriteria},
		"a cite left out where the run read one": {func(lf *leadFixture, c *Candidate) {
			c.Proof.Evidence = c.Proof.Evidence[:len(c.Proof.Evidence)-1]
			c.Context = c.Context[:len(c.Context)-1]
		}, OffCriteria},
	} {
		t.Run(name, func(t *testing.T) {
			got := forged(t, tc.edit)
			r, ok := got.(Rejected)
			require.True(t, ok, "%+v", got)
			require.Equal(t, tc.want, r.Reason, r.Detail)
		})
	}
}

func slicesHaveID(evidence []Evidence, id EvidenceID) bool {
	for _, ev := range evidence {
		if ev.ID == id {
			return true
		}
	}
	return false
}

func jsonStrings(reads []json.RawMessage) []string {
	out := make([]string, len(reads))
	for i, r := range reads {
		out[i] = string(r)
	}
	return out
}

func keyOf(t *testing.T, read string) string {
	t.Helper()
	k, err := ReadKey(json.RawMessage(read))
	require.NoError(t, err)
	return k
}
