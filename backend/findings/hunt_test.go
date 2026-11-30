package findings

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func TestHuntMarkAndShares(t *testing.T) {
	m := HuntMark{Load: newState, CriteriaRev: 2, DismissSeq: 5}
	require.True(t, m.Unchanged(m))
	for _, o := range []HuntMark{{Load: oldState, CriteriaRev: 2, DismissSeq: 5}, {Load: newState, CriteriaRev: 3, DismissSeq: 5}, {Load: newState, CriteriaRev: 2, DismissSeq: 6}} {
		require.False(t, m.Unchanged(o))
	}
	share, cover, ok := HuntShares(5, 50, 40)
	require.True(t, ok)
	require.InDelta(t, 0.1, share, 1e-9)
	require.InDelta(t, 0.8, cover, 1e-9)
	_, _, ok = HuntShares(0, 0, 0)
	require.False(t, ok, "no subject passed Match and an anchor")
}

func seedRows(n int, date func(i int) string, prefix string) json.RawMessage {
	var rows []string
	for i := 0; i < n; i++ {
		rows = append(rows, row(entityCell("Company", fmt.Sprintf("%s%d", prefix, i)), `"`+date(i)+`"`))
	}
	return rowsAnswer(n, rows...)
}

func TestSeedReadAndPages(t *testing.T) {
	c := vcCriteria(t)
	read, err := c.SeedRead(0, 0, SeedCursor{})
	require.NoError(t, err)
	require.Contains(t, string(read), `"limit":200`)
	require.NotContains(t, string(read), `"<="`)
	day := MustDay("2023-04-11")
	read, err = c.SeedRead(0, 0, SeedCursor{Date: &day, Offset: 200})
	require.NoError(t, err)
	require.Contains(t, string(read), `"op":"\u003c="`, "the next page reads where date <= the last")
	require.Contains(t, string(read), `"value":"2023-04-11"`)
	require.Contains(t, string(read), `"offset":200`)
	_, err = c.SeedRead(5, 0, SeedCursor{})
	require.Error(t, err)
	_, err = c.SeedRead(0, 9, SeedCursor{})
	require.Error(t, err)

	c0 := c
	t.Run("a short page ends the branch", func(t *testing.T) {
		next, subjects, err := ApplySeedPage(SeedCursor{}, Answered{Answer: seedRows(3, func(i int) string { return "2023-04-1" + fmt.Sprint(3-i) }, "c")}, 1)
		require.NoError(t, err)
		require.True(t, next.Done)
		require.Equal(t, []string{"c0", "c1", "c2"}, subjects)
	})
	t.Run("a full page keys on its last date", func(t *testing.T) {
		page := seedRows(SeedPage, func(i int) string { return MustDay("2023-04-30").Add(-i / 2).String() }, "p")
		next, subjects, err := ApplySeedPage(SeedCursor{}, Answered{Answer: page}, 1)
		require.NoError(t, err)
		require.False(t, next.Done)
		require.Len(t, subjects, SeedPage)
		require.Equal(t, MustDay("2023-04-30").Add(-99), *next.Date)
		require.Len(t, next.Seen, 2, "the ids already read at that date, so the next page does not repeat them")
		// the next page begins at that date again; a subject already seen is not new
		page2 := seedRows(3, func(i int) string { return next.Date.String() }, "p")
		_, subjects2, err := ApplySeedPage(next, Answered{Answer: page2}, 1)
		require.NoError(t, err)
		require.Equal(t, []string{"p0", "p1", "p2"}[2:], subjects2[len(subjects2)-1:], "only unseen ids are new")
	})
	t.Run("a page on one date is a bulk date and pages by offset", func(t *testing.T) {
		d := MustDay("2023-06-01")
		cur := SeedCursor{Date: &d}
		page := seedRows(SeedPage, func(int) string { return "2023-06-01" }, "b")
		next, subjects, err := ApplySeedPage(cur, Answered{Answer: page}, 1)
		require.NoError(t, err)
		require.Equal(t, 200, next.Offset)
		require.Equal(t, &d, next.Date)
		require.Len(t, subjects, 200)
	})
	t.Run("a year or a month keys on its first day, whatever follows it", func(t *testing.T) {
		for _, c := range []struct{ date, cursor string }{{"2022", "2022-01-01"}, {"2022-06", "2022-06-01"}, {"2022-06-15", "2022-06-15"}} {
			page := seedRows(SeedPage, func(i int) string {
				if i < SeedPage-2 {
					return "2023-04-30"
				}
				return c.date
			}, "y")
			next, _, err := ApplySeedPage(SeedCursor{}, Answered{Answer: page}, 1)
			require.NoError(t, err, c.date)
			require.Equal(t, MustDay(c.cursor), *next.Date, c.date)
			read, err := c0.SeedRead(0, 0, next)
			require.NoError(t, err)
			require.Contains(t, string(read), `"value":"`+c.cursor+`"`, "the next page reads where date <= its first day")
		}
	})
	t.Run("dates run out", func(t *testing.T) {
		rows := rowsAnswer(1, row(entityCell("Company", "x"), `null`))
		next, _, err := ApplySeedPage(SeedCursor{}, Answered{Answer: rows}, 1)
		require.NoError(t, err)
		require.True(t, next.Done)
	})
	t.Run("bad rows", func(t *testing.T) {
		_, _, err := ApplySeedPage(SeedCursor{}, Answered{Answer: rowsAnswer(1, row(`5`, `"2023-01-01"`))}, 1)
		require.Error(t, err)
		_, _, err = ApplySeedPage(SeedCursor{}, Answered{Answer: rowsAnswer(1, row(entityCell("Company", "x"), `"nope"`))}, 1)
		require.Error(t, err)
		_, _, err = ApplySeedPage(SeedCursor{}, Answered{Answer: countAnswer(1)}, 1)
		require.Error(t, err)
	})
}

// groupsOf is a screen's count by subject: a fold of `count`, a group for each subject with a match.
func groupsOf(ids ...string) string { return groupsOfTotal(len(ids), ids...) }

func groupsOfTotal(total int, ids ...string) string {
	var gs []string
	for _, id := range ids {
		gs = append(gs, fmt.Sprintf(`{"key":%s,"results":{"count":1},"values":1}`, entityValue("Company", id)))
	}
	return fmt.Sprintf(`{"kind":"fold","groups":[%s],"total_groups":%d,"total":{"results":{"count":%d},"values":%d}}`, strings.Join(gs, ","), total, len(ids), len(ids))
}

// dateGroups is a screen's latest date by subject: a fold of `max`, none (and skipped) where its date is not to the day.
func dateGroups(pairs ...string) string {
	var gs []string
	for i := 0; i < len(pairs); i += 2 {
		agg, extra := "null", `,"skipped":1`
		if pairs[i+1] != "" {
			agg, extra = `"`+pairs[i+1]+`"`, ""
		}
		gs = append(gs, fmt.Sprintf(`{"key":%s,"results":{"max":%s},"values":1%s}`, entityValue("Company", pairs[i]), agg, extra))
	}
	return fmt.Sprintf(`{"kind":"fold","groups":[%s],"total_groups":%d,"total":{"results":{"max":null},"values":%d}}`, strings.Join(gs, ","), len(pairs)/2, len(pairs)/2)
}

func screenOutcome(result string) Outcome { return Answered{Answer: query(result)} }

func TestScreen(t *testing.T) {
	c := vcCriteria(t)
	ids := []string{"c1", "c2", "c3", "c4", "c5"}
	reads, err := c.ScreenReads(ids)
	require.NoError(t, err)
	require.Len(t, reads, 10, "a count per criterion query, a latest date for the anchor and each success")
	for _, r := range reads {
		require.Contains(t, string(r.Read), `"c3"`, "start.ids is the page")
		if r.Dates {
			require.Contains(t, string(r.Read), `"fns":["max"]`)
		} else {
			require.Contains(t, string(r.Read), `"fns":["count"]`)
			require.Contains(t, string(r.Read), `"group_by":{"at":0}`, "a count for each subject")
		}
	}
	_, err = c.ScreenReads(nil)
	require.Error(t, err)
	_, err = c.ScreenReads(make([]string, 101))
	require.Error(t, err)

	out := map[string]Outcome{
		// thesis: everyone but c2
		"thesis.0.count": screenOutcome(groupsOf("c1", "c3", "c4", "c5")),
		// c1 passed 2023-04-11, c3 passed 2025-01-01, c4 and c5 passed 2023-01-01
		"passed_deal.0.count": screenOutcome(groupsOf("c1", "c2", "c3", "c4", "c5")),
		"passed_deal.0.date":  screenOutcome(dateGroups("c1", "2023-04-11", "c2", "2023-01-01", "c3", "2025-01-01", "c4", "2023-01-01", "c5", "2023-01-01")),
		// rounds: c1 2025-02-03, c3 2024-01-01 (before its pass), c4 (page past its groups, below), c5 month precision
		"later_round.0.count":       screenOutcome(groupsOf("c1", "c3", "c5")),
		"later_round.0.date":        screenOutcome(dateGroups("c1", "2025-02-03", "c3", "2024-01-01", "c5", "2025-02")),
		"crm_known.0.count":         screenOutcome(groupsOf()),
		"crm_known.0.date":          screenOutcome(dateGroups()),
		"no_deal.0.count":           screenOutcome(groupsOf()),
		"later_round_known.0.count": screenOutcome(groupsOf()),
		"later_round_known.0.date":  screenOutcome(dateGroups()),
	}
	// c4: the success page held 100 groups of 101: c4 is not known to have none
	out["later_round.0.count"] = screenOutcome(groupsOfTotal(101, "c1", "c3", "c5"))
	got, err := c.Screen(ids, out)
	require.NoError(t, err)
	verdicts := map[string]ScreenVerdict{}
	for _, s := range got {
		verdicts[s.ID] = s.Verdict
	}
	require.Equal(t, ScreenPass, verdicts["c1"])
	require.Equal(t, ScreenFail, verdicts["c2"], "c2 does not fit the thesis")
	require.Equal(t, ScreenFail, verdicts["c3"], "its round came before its pass")
	require.Equal(t, ScreenUndecided, verdicts["c4"], "a page past its groups is never read as none")
	require.Equal(t, ScreenUndecided, verdicts["c5"], "a month-precision date is decided by a proof")
	require.Equal(t, MustDay("2025-02-03"), got[0].Date)

	surv := Survivors(got, 10)
	require.Equal(t, []string{"c1", "c4", "c5"}, []string{surv[0].ID, surv[1].ID, surv[2].ID}[:3], "newest first, ids break ties")
	require.Len(t, Survivors(got, 1), 1)

	t.Run("an import day settles a subject that passed, and only that", func(t *testing.T) {
		c1 := got[0]
		require.Equal(t, ScreenPass, c1.Verdict)
		require.Equal(t, MustDay("2023-04-11"), c1.AnchorDay)
		require.Equal(t, MustDay("2025-02-03"), *c1.SuccessDay)
		anchorDay, successDay := []Day{MustDay("2023-04-11")}, []Day{MustDay("2025-02-03")}
		require.True(t, c.OnImportDay(c1, map[string][]Day{"passed_deal": anchorDay}), "the anchor is on an import day")
		require.True(t, c.OnImportDay(c1, map[string][]Day{"later_round": successDay}), "the success is on an import day")
		require.False(t, c.OnImportDay(c1, map[string][]Day{"passed_deal": successDay, "later_round": anchorDay}), "a day of another column")
		require.False(t, c.OnImportDay(c1, nil))
		for _, s := range got[1:] {
			require.False(t, c.OnImportDay(s, map[string][]Day{"passed_deal": {MustDay("2023-01-01"), MustDay("2025-01-01")}, "later_round": successDay}),
				"%s did not pass: the proof decides it, never the screen", s.ID)
		}
	})
	t.Run("a failed read leaves subjects unknown", func(t *testing.T) {
		out2 := map[string]Outcome{}
		for k, v := range out {
			out2[k] = v
		}
		out2["thesis.0.count"] = Failed{Code: "budget"}
		got, err := c.Screen([]string{"c1"}, out2)
		require.NoError(t, err)
		require.Equal(t, ScreenUndecided, got[0].Verdict)
	})
	t.Run("an alternative with an absence", func(t *testing.T) {
		out2 := map[string]Outcome{}
		for k, v := range out {
			out2[k] = v
		}
		out2["passed_deal.0.count"] = screenOutcome(groupsOf())
		out2["crm_known.0.count"] = screenOutcome(groupsOf("c1"))
		out2["crm_known.0.date"] = screenOutcome(dateGroups("c1", "2022-06-01"))
		out2["later_round_known.0.count"] = screenOutcome(groupsOf("c1"))
		out2["later_round_known.0.date"] = screenOutcome(dateGroups("c1", "2024-11-20"))
		got, _ := c.Screen([]string{"c1"}, out2)
		require.Equal(t, ScreenPass, got[0].Verdict)
		require.Equal(t, 1, got[0].Alt)
		out2["no_deal.0.count"] = screenOutcome(groupsOf("c1")) // it was met
		got, _ = c.Screen([]string{"c1"}, out2)
		require.Equal(t, ScreenFail, got[0].Verdict)
	})
}

func TestMissPattern(t *testing.T) {
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(vcCriteriaJSON()), &m))
	raw := strings.Replace(vcCriteriaJSON(), `[{"at":0,"prop":null},{"at":1,"prop":"status_since"}]`, `[{"at":0,"prop":null},{"at":1,"prop":"status_since"},{"at":1,"prop":"stage_at_decision"}]`, 1)
	c, err := ParseCriteria([]byte(raw))
	require.NoError(t, err)
	require.Equal(t, []string{"stage_at_decision"}, c.MissColumns(vcSchema()))
	read, err := c.MissRead(0, "stage_at_decision", []string{"c1", "c2"})
	require.NoError(t, err)
	require.Contains(t, string(read), `"group_count":{"at":1,"limit":100,"prop":"stage_at_decision"}`)
	_, err = c.MissRead(0, "stage_at_decision", nil)
	require.Error(t, err)
	_, err = c.MissRead(0, "stage_at_decision", make([]string, MaxMissIDs+1))
	require.Error(t, err)

	matched := measure("miss|matched|stage", model.FamilyHunt, []string{"Company"}, groupsAnswer(2, "Seed", 20, "Series A", 80), newState, today)
	leads := measure("miss|leads|stage", model.FamilyHunt, []string{"Company"}, groupsAnswer(2, "Seed", 10, "Series A", 8), newState, today)
	missRun := func(tests int) Run {
		return Run{LoadID: testLoad, VersionID: testVersion, State: newState, AskedOn: today, MissTests: tests}
	}
	sigs := MissPattern(MissIn{Run: missRun(2), Goal: "g1", Prop: "stage", Matched: matched, Leads: leads})
	require.Len(t, sigs, 1)
	require.Equal(t, "Passes with stage Seed became leads 2.8× as often as the fund's average (50% of 20).", textOf(sigs[0]))
	require.Equal(t, GoalID("g1"), sigs[0].Goal)
	f := newFixture()
	f.cur[matched.Key], f.cur[leads.Key] = matched, leads
	r := f.run()
	r.MissTests = 2
	cand := sigs[0].Candidate()
	require.Equal(t, GoalID("g1"), cand.Goal)
	require.IsType(t, Verified{}, Gate(cand, r))

	t.Run("the level is over the groups tested, in a hunt that made no other test", func(t *testing.T) {
		// a partner's 25 passes of which 19 became leads, against 36 passes of the rest with 4
		many := measure("miss|matched|owner", model.FamilyHunt, []string{"Company"}, groupsAnswer(2, "Flint", 25, "Rest", 36), newState, today)
		lead := measure("miss|leads|owner", model.FamilyHunt, []string{"Company"}, groupsAnswer(2, "Flint", 19, "Rest", 4), newState, today)
		sigs := MissPattern(MissIn{Run: missRun(6), Goal: "g1", Prop: "owner", Matched: many, Leads: lead})
		require.Len(t, sigs, 1)
		require.Equal(t, "Passes with owner Flint became leads 2× as often as the fund's average (76% of 25).", textOf(sigs[0]), "the sentence names the column the groups are of")
		f := newFixture()
		f.cur[many.Key], f.cur[lead.Key] = many, lead
		r := f.run()
		r.Tests = 0
		r.MissTests = 6
		require.IsType(t, Verified{}, Gate(sigs[0].Candidate(), r))
		for _, wrong := range []int{0, 1, 2, 217} {
			r.MissTests = wrong
			rej, ok := Gate(sigs[0].Candidate(), r).(Rejected)
			require.True(t, ok, "z_open of %d tests is not the level of 6 groups", wrong)
			require.Equal(t, BadConst, rej.Reason)
		}
		// a level of 1 is below the 2 groups the pattern's own read holds, whatever the run states: the claim is consistent
		// with the stated level and still refused
		for _, stated := range []int{0, 1} {
			forged := MissPattern(MissIn{Run: missRun(max(stated, 1)), Goal: "g1", Prop: "owner", Matched: many, Leads: lead})
			require.Len(t, forged, 1)
			r.MissTests = stated
			rej, ok := Gate(forged[0].Candidate(), r).(Rejected)
			require.True(t, ok, "stated level %d", stated)
			require.Equal(t, BadConst, rej.Reason)
		}
		require.Equal(t, 2, MissFloor(sigs[0].Candidate().Proof))
		for _, at := range []int{2, 6, 217} {
			level, ok := MissLevel(MissPattern(MissIn{Run: missRun(at), Goal: "g1", Prop: "owner", Matched: many, Leads: lead})[0].Candidate().Proof)
			require.True(t, ok)
			require.Equal(t, at, level, "the level is the one its claim states")
		}
		_, ok := MissLevel(MissPattern(MissIn{Run: missRun(1), Goal: "g1", Prop: "owner", Matched: many, Leads: lead})[0].Candidate().Proof)
		require.False(t, ok, "a claim of the level of one group, against a read of two")
		_, ok = MissLevel(Proof{Evidence: sigs[0].Candidate().Proof.Evidence})
		require.False(t, ok, "no claim states a level")
		r.MissTests = 6
		// a z of about 3 is a pattern among two groups, not among twenty
		near := measure("miss|leads|owner", model.FamilyHunt, []string{"Company"}, groupsAnswer(2, "Flint", 15, "Rest", 8), newState, today)
		require.Len(t, MissPattern(MissIn{Run: missRun(2), Goal: "g1", Prop: "owner", Matched: many, Leads: near}), 1)
		require.Empty(t, MissPattern(MissIn{Run: missRun(6), Goal: "g1", Prop: "owner", Matched: many, Leads: near}), "z 3.0 is under z_open of 6 groups")
		require.Empty(t, MissPattern(MissIn{Run: missRun(20), Goal: "g1", Prop: "owner", Matched: many, Leads: near}), "z 3.0 is under z_open of 20 groups")
		require.Empty(t, MissPattern(MissIn{Run: missRun(0), Goal: "g1", Prop: "owner", Matched: many, Leads: near}), "no groups tested is the level of one")
	})
	t.Run("the groups a pass tests", func(t *testing.T) {
		wide := measure("miss|matched|owner", model.FamilyHunt, []string{"Company"}, groupsAnswer(3, "Flint", 25, "Rest", 19, "Other", 40), newState, today)
		require.Equal(t, 4, MissTests(matched, wide), "groups of at least GroupMin rows, over every column")
		bad := matched
		bad.Outcome = Failed{Code: "budget"}
		require.Equal(t, 2, MissTests(bad, wide))
	})
	t.Run("re-derived from the two reads its proof holds", func(t *testing.T) {
		ids := func(n int) string {
			out := make([]string, n)
			for i := range out {
				out[i] = fmt.Sprintf("%q", fmt.Sprintf("d%d", i))
			}
			return "[" + strings.Join(out, ",") + "]"
		}
		read := func(n int) json.RawMessage {
			return json.RawMessage(fmt.Sprintf(`{"query":{"start":{"type":"Deal","where":[],"ids":%s,"text":null},"return":{"group_count":{"at":0,"prop":"owner","limit":100}}}}`, ids(n)))
		}
		many := measure("miss|matched|owner", model.FamilyHunt, []string{"Deal"}, groupsAnswer(2, "Flint", 25, "Rest", 36), newState, today)
		lead := measure("miss|leads|owner", model.FamilyHunt, []string{"Deal"}, groupsAnswer(2, "Flint", 19, "Rest", 4), newState, today)
		many.Read, lead.Read = read(61), read(23)
		sigs := MissPattern(MissIn{Run: missRun(6), Goal: "g1", Prop: "owner", Matched: many, Leads: lead})
		require.Len(t, sigs, 1)
		in, ok := MissReads("g1", sigs[0].Candidate().Proof)
		require.True(t, ok)
		require.Equal(t, "owner", in.Prop)
		require.Equal(t, []string{"Deal"}, in.Matched.Types)
		require.Equal(t, many.Read, in.Matched.Read, "the matched read names more subjects")
		require.Equal(t, lead.Read, in.Leads.Read)
		in.Run = missRun(6)
		again := MissPattern(in)
		require.Len(t, again, 1)
		require.Equal(t, textOf(sigs[0]), textOf(again[0]))
		f := newFixture()
		f.cur[in.Matched.Key], f.cur[in.Leads.Key] = in.Matched, in.Leads
		r := f.run()
		r.MissTests = 6
		require.IsType(t, Verified{}, Gate(again[0].Candidate(), r))

		proof := sigs[0].Candidate().Proof
		_, ok = MissReads("g1", Proof{Evidence: proof.Evidence[:1]})
		require.False(t, ok, "one read is no pair")
		same := Proof{Evidence: slices.Clone(proof.Evidence)}
		same.Evidence[1].Read = same.Evidence[0].Read
		_, ok = MissReads("g1", same)
		require.False(t, ok, "two reads of as many subjects tell no matched from leads")
		recorded := Proof{Evidence: slices.Clone(proof.Evidence)}
		recorded.Evidence[0].At = AtRecorded{}
		_, ok = MissReads("g1", recorded)
		require.False(t, ok, "a read from a stored measure is no live read")
	})
	t.Run("an average group", func(t *testing.T) {
		even := measure("miss|leads|stage", model.FamilyHunt, []string{"Company"}, groupsAnswer(2, "Seed", 2, "Series A", 8), newState, today)
		require.Empty(t, MissPattern(MissIn{Run: missRun(2), Matched: matched, Leads: even}))
	})
	t.Run("too few leads", func(t *testing.T) {
		few := measure("miss|leads|stage", model.FamilyHunt, []string{"Company"}, groupsAnswer(2, "Seed", 4, "Series A", 1), newState, today)
		require.Empty(t, MissPattern(MissIn{Run: missRun(2), Matched: matched, Leads: few}))
	})
	t.Run("not measured", func(t *testing.T) {
		bad := matched
		bad.Outcome = Failed{Code: "budget"}
		require.Nil(t, MissPattern(MissIn{Matched: bad, Leads: leads}))
	})
}
