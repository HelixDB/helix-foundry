package findings

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func TestParseCriteriaRoundTrip(t *testing.T) {
	c := vcCriteria(t)
	raw, err := c.JSON()
	require.NoError(t, err)
	again, err := ParseCriteria(raw)
	require.NoError(t, err)
	raw2, _ := again.JSON()
	require.JSONEq(t, string(raw), string(raw2))
	require.Equal(t, "Company", c.Subject)
	require.Equal(t, "domain", *c.Identity)
	require.Len(t, c.Alts, 2)
	_, decided := c.Alts[0].Anchor.(Decided)
	_, known := c.Alts[1].Anchor.(Known)
	require.True(t, decided && known)
}

func TestParseCriteriaRefuses(t *testing.T) {
	good := vcCriteriaJSON()
	mutate := func(f func(m map[string]any)) string {
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(good), &m))
		f(m)
		out, _ := json.Marshal(m)
		return string(out)
	}
	alts := func(m map[string]any) []any { return m["alternatives"].([]any) }
	cases := map[string]string{
		"an unknown field": mutate(func(m map[string]any) { m["extra"] = 1 }),
		"no match":         mutate(func(m map[string]any) { m["match"] = []any{} }),
		"no alternative":   mutate(func(m map[string]any) { m["alternatives"] = []any{} }),
		"four alternatives": mutate(func(m map[string]any) {
			a := alts(m)
			m["alternatives"] = []any{a[0], a[1], a[0], a[1]}
		}),
		"an alternative with two anchors": mutate(func(m map[string]any) {
			a := alts(m)[0].(map[string]any)
			a["anchor"] = map[string]any{"decided": a["anchor"].(map[string]any)["decided"], "known": a["anchor"].(map[string]any)["decided"]}
		}),
		"an anchor that is neither": mutate(func(m map[string]any) {
			a := alts(m)[0].(map[string]any)
			a["anchor"] = map[string]any{"after": a["anchor"].(map[string]any)["decided"]}
		}),
		"an anchor without a date": mutate(func(m map[string]any) {
			a := alts(m)[0].(map[string]any)
			delete(a["anchor"].(map[string]any)["decided"].(map[string]any), "date")
		}),
		"a success without a date": mutate(func(m map[string]any) {
			a := alts(m)[0].(map[string]any)
			delete(a["success"].(map[string]any), "date")
		}),
		"a match with a date": mutate(func(m map[string]any) {
			m["match"].([]any)[0].(map[string]any)["date"] = 1
		}),
		"a duplicate name": mutate(func(m map[string]any) {
			alts(m)[1].(map[string]any)["success"].(map[string]any)["name"] = "later_round"
		}),
		"a bad name": mutate(func(m map[string]any) {
			m["match"].([]any)[0].(map[string]any)["name"] = "Thesis!"
		}),
		"five branches": mutate(func(m map[string]any) {
			c := m["match"].([]any)[0].(map[string]any)
			q := c["any"].([]any)[0]
			c["any"] = []any{q, q, q, q, q}
		}),
		"no subject": mutate(func(m map[string]any) { m["subject"] = "" }),
		"a rank naming nothing": mutate(func(m map[string]any) {
			m["rank"] = map[string]any{"criterion": "nope", "col": 1, "scale": "2"}
		}),
		"a rank scale of zero": mutate(func(m map[string]any) {
			m["rank"] = map[string]any{"criterion": "later_round", "col": 1, "scale": "0"}
		}),
		"two values": good + good,
		"not JSON":   "{",
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseCriteria([]byte(raw))
			require.Error(t, err)
		})
	}
}

func TestCriteriaBoundOnQueries(t *testing.T) {
	// 17 queries is over the 16 the pass can afford
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(vcCriteriaJSON()), &m))
	q := m["match"].([]any)[0].(map[string]any)["any"].([]any)[0]
	var match []any
	for i := 0; i < 6; i++ {
		match = append(match, map[string]any{"name": "m" + string(rune('a'+i)), "any": []any{q, q, q}})
	}
	m["match"] = match // 18 match queries
	raw, _ := json.Marshal(m)
	_, err := ParseCriteria(raw)
	require.ErrorContains(t, err, "at most 16")
}

func TestCriteriaCheck(t *testing.T) {
	c := vcCriteria(t)
	warnings, err := c.Check(vcSchema())
	require.NoError(t, err)
	require.NotEmpty(t, warnings, "Company.sector is read as it is now; Deal has stage_at_decision")
	_ = warnings

	edit := func(f func(string) string) Criteria {
		out, err := ParseCriteria([]byte(f(vcCriteriaJSON())))
		require.NoError(t, err)
		return out
	}
	refused := map[string]Criteria{
		"a subject that is no type": edit(func(s string) string {
			return strings.Replace(s, `"subject":"Company"`, `"subject":"Firm"`, 1)
		}),
		"an identity that is no identifier": edit(func(s string) string {
			return strings.Replace(s, `"identity":"domain"`, `"identity":"sector"`, 1)
		}),
		"a query starting elsewhere": edit(func(s string) string {
			return strings.Replace(s, `"start":{"type":"Company","where":[{"prop":"sector"`, `"start":{"type":"Deal","where":[{"prop":"sector"`, 1)
		}),
		"start ids set": edit(func(s string) string {
			return strings.Replace(s, `"where":[{"prop":"sector","op":"=","value":"devtools"}],"ids":null`, `"where":[{"prop":"sector","op":"=","value":"devtools"}],"ids":["c1"]`, 1)
		}),
		"a query that is not rows": edit(func(s string) string {
			return strings.Replace(s, `"return":{"rows":{"columns":[{"at":0,"prop":null},{"at":0,"prop":"domain"},{"at":0,"prop":"first_seen_on"}],"limit":3,"order_by":{"at":0,"prop":"first_seen_on","desc":true}}}`, `"return":{"count":{"distinct_at":null}}`, 1)
		}),
		"column 0 that is not the subject": edit(func(s string) string {
			return strings.Replace(s, `"columns":[{"at":0,"prop":null},{"at":0,"prop":"domain"}`, `"columns":[{"at":0,"prop":"domain"},{"at":0,"prop":"domain"}`, 1)
		}),
		"more than three rows": edit(func(s string) string { return strings.Replace(s, `"limit":3`, `"limit":4`, 1) }),
		"an offset": edit(func(s string) string {
			return strings.Replace(s, `"limit":3,`, `"limit":3,"offset":5,`, 1)
		}),
		"an order that is not descending": edit(func(s string) string {
			return strings.Replace(s, `"order_by":{"at":0,"prop":"first_seen_on","desc":true}`, `"order_by":{"at":0,"prop":"first_seen_on","desc":false}`, 1)
		}),
		"no order": edit(func(s string) string {
			return strings.Replace(s, `,"order_by":{"at":0,"prop":"first_seen_on","desc":true}`, ``, 1)
		}),
		"a date column that is no date prop": edit(func(s string) string {
			return strings.Replace(s, `{"at":1,"prop":"status_since"}]`, `{"at":1,"prop":"status"}]`, 1)
		}),
		"an anchor not ordered by its date": edit(func(s string) string {
			return strings.Replace(s, `"order_by":{"at":1,"prop":"status_since","desc":true}`, `"order_by":{"at":0,"prop":"domain","desc":true}`, 1)
		}),
		"an unknown column prop": edit(func(s string) string {
			return strings.Replace(s, `{"at":0,"prop":"domain"},{"at":0,"prop":"first_seen_on"}`, `{"at":0,"prop":"nope"},{"at":0,"prop":"first_seen_on"}`, 1)
		}),
		"a decision dated by a creation column": edit(func(s string) string {
			s = strings.Replace(s, `{"at":1,"prop":"status_since"}]`, `{"at":0,"prop":"created_at"}]`, 1)
			return strings.Replace(s, `"order_by":{"at":1,"prop":"status_since","desc":true}`, `"order_by":{"at":0,"prop":"created_at","desc":true}`, 1)
		}),
		"a floor without its currency": edit(func(s string) string {
			return strings.Replace(s, `,{"prop":"amount_usd_currency","op":"=","value":"USD"}`, ``, 1)
		}),
		"an absence no source fills": edit(func(s string) string {
			return strings.Replace(s, `"to":"Deal","where":[]}]`, `"to":"Meeting","where":[]}]`, 1)
		}),
		"queries of one criterion with other columns": edit(func(s string) string {
			var m map[string]any
			_ = json.Unmarshal([]byte(s), &m)
			mc := m["match"].([]any)[0].(map[string]any)
			other := rowsQuery(`{"type":"Company","where":[],"ids":null,"text":null}`, `[]`, `[{"at":0,"prop":null},{"at":0,"prop":"domain"}]`, 0, "domain")
			var q any
			_ = json.Unmarshal([]byte(other), &q)
			mc["any"] = append(mc["any"].([]any), q)
			out, _ := json.Marshal(m)
			return string(out)
		}),
		"an identity not returned by the first match": edit(func(s string) string {
			return strings.Replace(s, `{"at":0,"prop":"domain"},{"at":0,"prop":"first_seen_on"}`, `{"at":0,"prop":"sector"},{"at":0,"prop":"first_seen_on"}`, 1)
		}),
	}
	for name, cr := range refused {
		t.Run(name, func(t *testing.T) {
			_, err := cr.Check(vcSchema())
			require.Error(t, err)
		})
	}
	t.Run("a creation column may anchor known-since", func(t *testing.T) {
		_, err := c.Check(vcSchema()) // alternative "cold" anchors on Company.created_at
		require.NoError(t, err)
	})
	t.Run("a rank must name a number column", func(t *testing.T) {
		cr := edit(func(s string) string {
			return strings.Replace(s, `]}`, `],"rank":{"criterion":"later_round","col":1,"scale":"2"}}`, -1)[:0] + vcCriteriaJSON()
		})
		cr.Rank = &Rank{Criterion: "later_round", Col: 1, Scale: NumInt(2).D}
		_, err := cr.Check(vcSchema())
		require.ErrorContains(t, err, "not a number")
	})
}

func TestCriteriaWords(t *testing.T) {
	lines := vcCriteria(t).Words(PlainNames{})
	require.Len(t, lines, 6)
	require.Equal(t, RoleMatch, lines[0].Role)
	require.Equal(t, "Company whose sector is devtools", plainText(lines[0].Segments))
	require.Equal(t, "Company, deal_for Deal whose status is passed", plainText(lines[1].Segments))
	require.Equal(t, "Company, raised FundingRound whose amount_usd is at least 5000000 and amount_usd_currency is USD", plainText(lines[2].Segments))
	require.Equal(t, RoleAbsent, lines[4].Role)
	for _, s := range lines[0].Segments {
		if v, ok := s.(SegmentValue); ok {
			require.Empty(t, v.E, "words of criteria are values without evidence")
		}
	}
	t.Run("a comparison with a day from today says which side", func(t *testing.T) {
		var q tQuery
		require.NoError(t, json.Unmarshal([]byte(`{"start":{"type":"Company","where":[{"prop":"created_at","op":">=","value":"today-180d"},{"prop":"closed_at","op":"<","value":"today"},{"prop":"size","op":">=","value":5}]},"steps":[]}`), &q))
		require.Equal(t, "Company whose created_at is on or after 180 days ago and closed_at is before today and size is at least 5", plainText(queryWords(q, PlainNames{})))
	})
	t.Run("relative dates", func(t *testing.T) {
		require.Equal(t, "30 days ago", valueWords(json.RawMessage(`"today-30d"`)))
		require.Equal(t, "in 7 days", valueWords(json.RawMessage(`"today+7d"`)))
		require.Equal(t, "today", valueWords(json.RawMessage(`"today"`)))
		require.Equal(t, "5", valueWords(json.RawMessage(`5`)))
	})
}

func TestSubjectReads(t *testing.T) {
	c := vcCriteria(t)
	reads, err := c.SubjectReads("c1")
	require.NoError(t, err)
	require.Len(t, reads, 6)
	require.Equal(t, EvidenceID("thesis.0"), reads[0].ID)
	for _, r := range reads {
		var item map[string]map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(r.Read, &item))
		var start map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(item["query"]["start"], &start))
		require.JSONEq(t, `["c1"]`, string(start["ids"]))
		require.NotEmpty(t, item["query"]["return"], "the rest is verbatim from the revision")
	}
	_, err = WithIDs(json.RawMessage(`{"nope":1}`), []string{"x"})
	require.Error(t, err)
}

func TestDeriveALead(t *testing.T) {
	lf := newLeadFixture(t, "c1", "acme.io")
	c := lf.lead(t)
	lead := c.Body.(Lead)
	require.Equal(t, uint8(0), lead.Alt)
	require.Equal(t, "acme.io", lead.Identity)
	require.Equal(t, []ClaimID{"match.thesis"}, lead.Match)
	require.Equal(t, []ClaimID{"anchor.passed"}, lead.Gap)
	require.Equal(t, ClaimID("success.passed"), *lead.Success)
	require.Equal(t, "c1 fits: Company whose sector is devtools. Missed: passed on 2023-04-11 (Deal); FundingRound 2025-02-03, after it.", plainText(c.Proof.Text.Segments(PlainNames{})))
	require.Equal(t, model.TabLeads, c.Tab)
	require.Len(t, c.Context, 6, "every read that shaped it, taken or not")
	require.Len(t, c.Proof.Evidence, 3, "the evidence is what the claims read")
	fp, err := Fingerprint(c)
	require.NoError(t, err)
	require.Len(t, fp, 64)
}

func TestLeadIdentityTwins(t *testing.T) {
	a := newLeadFixture(t, "c1", "acme.io").lead(t)
	b := newLeadFixture(t, "crm9", "https://www.ACME.io/").lead(t)
	fa, _ := Fingerprint(a)
	fb, _ := Fingerprint(b)
	require.Equal(t, fa, fb, "twins that share a domain are one lead")
	require.Equal(t, "acme.io", b.Body.(Lead).Identity)
	other, _ := Fingerprint(newLeadFixture(t, "c2", "beta.io").lead(t))
	require.NotEqual(t, fa, other)
}

func TestLeadFingerprintWithoutIdentity(t *testing.T) {
	lf := newLeadFixture(t, "c1", "acme.io")
	lf.crit.Identity = nil
	d, err := lf.crit.Derive(lf.input())
	require.NoError(t, err)
	require.NotNil(t, d.Candidate)
	require.Equal(t, "c1", d.Candidate.Body.(Lead).Identity, "else the subject's id")
}

func TestDeriveAlternatives(t *testing.T) {
	t.Run("a row with no date is no anchor and no success", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		lf.answers["passed_deal.0"] = rowsAnswer(1, row(entityCell("Company", "c1"), `null`))
		d, err := lf.crit.Derive(lf.input())
		require.NoError(t, err, "a record holding no date is not an error")
		require.Nil(t, d.Candidate)
		require.False(t, d.Alts[0].Anchor)
		lf = newLeadFixture(t, "c1", "acme.io")
		lf.answers["later_round.0"] = rowsAnswer(1, row(entityCell("Company", "c1"), `null`))
		d = lf.derive(t)
		require.Nil(t, d.Candidate)
		require.True(t, d.Alts[0].Anchor && !d.Alts[0].Success)
	})
	t.Run("a success before the anchor is no lead", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		lf.answers["later_round.0"] = rowsAnswer(1, row(entityCell("Company", "c1"), `"2023-01-01"`))
		d := lf.derive(t)
		require.Nil(t, d.Candidate)
		require.True(t, d.Match)
		require.True(t, d.Alts[0].Anchor && d.Alts[0].Success && !d.Alts[0].After)
	})
	t.Run("a month-precision round overlapping the pass is not after it", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		lf.answers["passed_deal.0"] = rowsAnswer(1, row(entityCell("Company", "c1"), `"2023-04-18"`))
		lf.answers["later_round.0"] = rowsAnswer(1, row(entityCell("Company", "c1"), `"2023-04"`))
		require.Nil(t, lf.derive(t).Candidate)
		lf.answers["later_round.0"] = rowsAnswer(1, row(entityCell("Company", "c1"), `"2023-05"`))
		c := lf.lead(t)
		f := c.Facts
		require.True(t, f.Imprecise, "a month is less certain than a day")
	})
	t.Run("the latest date across branches, not the first branch that hits", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(vcCriteriaJSON()), &m))
		alt := m["alternatives"].([]any)[0].(map[string]any)["success"].(map[string]any)
		alt["any"] = []any{alt["any"].([]any)[0], alt["any"].([]any)[0]}
		raw, _ := json.Marshal(m)
		var err error
		lf.crit, err = ParseCriteria(raw)
		require.NoError(t, err)
		lf.answers["later_round.0"] = rowsAnswer(1, row(entityCell("Company", "c1"), `"2022-01-01"`))
		lf.answers["later_round.1"] = rowsAnswer(1, row(entityCell("Company", "c1"), `"2025-02-03"`))
		c := lf.lead(t)
		require.Contains(t, plainText(c.Proof.Text.Segments(PlainNames{})), "FundingRound 2025-02-03, after it")
	})
	t.Run("the second alternative: known and never met", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		lf.answers["passed_deal.0"] = rowsAnswer(0)
		lf.answers["crm_known.0"] = rowsAnswer(1, row(entityCell("Company", "c1"), `"2022-06-01"`))
		lf.answers["later_round_known.0"] = rowsAnswer(1, row(entityCell("Company", "c1"), `"2024-11-20"`))
		c := lf.lead(t)
		require.Equal(t, uint8(1), c.Body.(Lead).Alt)
		text := plainText(c.Proof.Text.Segments(PlainNames{}))
		require.Contains(t, text, "known since 2022-06-01 (Company), no Deal recorded in attio")
		// and met: the absence fails
		lf.answers["no_deal.0"] = rowsAnswer(1, row(entityCell("Company", "c1"), `"2022-07-01"`))
		d := lf.derive(t)
		require.Nil(t, d.Candidate)
		require.False(t, d.Alts[1].Absent)
	})
	t.Run("not pursued without a success", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(vcCriteriaJSON()), &m))
		m["alternatives"].([]any)[0].(map[string]any)["success"] = nil
		raw, _ := json.Marshal(m)
		var err error
		lf.crit, err = ParseCriteria(raw)
		require.NoError(t, err)
		c := lf.lead(t)
		require.Nil(t, c.Body.(Lead).Success)
		require.Contains(t, plainText(c.Proof.Text.Segments(PlainNames{})), "Not pursued: passed on 2023-04-11 (Deal)")
	})
	t.Run("not fitting the thesis", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		lf.answers["thesis.0"] = rowsAnswer(0)
		d := lf.derive(t)
		require.Nil(t, d.Candidate)
		require.False(t, d.Match)
	})
	t.Run("a failed read is undecided, never a verdict", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		in := lf.input()
		in.Outcomes["later_round.0"] = Failed{Code: "budget"}
		d, err := lf.crit.Derive(in)
		require.NoError(t, err)
		require.Nil(t, d.Candidate)
		require.Equal(t, []EvidenceID{"later_round.0"}, d.Undecided)
	})
	t.Run("a rank orders by its own reads", func(t *testing.T) {
		lf := newLeadFixture(t, "c1", "acme.io")
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(vcCriteriaJSON()), &m))
		raw, _ := json.Marshal(m)
		c, err := ParseCriteria(raw)
		require.NoError(t, err)
		// rank by the round's date column read as a number is refused by Check; derive with a numeric cell
		c.Rank = &Rank{Criterion: "later_round", Col: 1, Scale: NumInt(10).D}
		lf.crit = c
		lf.answers["later_round.0"] = rowsAnswer(1, row(entityCell("Company", "c1"), `"2025-02-03"`))
		got := lf.lead(t)
		days := float64(today.Sub(MustDay("2025-02-03")))
		require.InDelta(t, expNeg(days/365), got.Magnitude, 1e-9, "a cell that is no number ranks nothing: recency applies")
	})
}

func TestDeriveMagnitudeByRecency(t *testing.T) {
	lf := newLeadFixture(t, "c1", "acme.io")
	c := lf.lead(t)
	days := float64(today.Sub(MustDay("2025-02-03")))
	require.InDelta(t, expNeg(days/365), c.Magnitude, 1e-9)
}

func expNeg(x float64) float64 { return mathExp(-x) }
